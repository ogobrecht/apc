package downloads

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/ogobrecht/apc/internal/safepath"
)

// A backup manifest records each entry so cleanup can verify the remaining
// subset after an interruption. Directory mtimes can change during cleanup.
type backupTree struct {
	Stamp    directoryStamp         `json:"stamp"`
	Mode     fs.FileMode            `json:"mode"`
	Children map[string]backupEntry `json:"children,omitempty"`
}

type backupEntry struct {
	Directory *backupTree  `json:"directory,omitempty"`
	File      *fingerprint `json:"file,omitempty"`
	Link      string       `json:"link,omitempty"`
	Mode      fs.FileMode  `json:"mode,omitempty"`
	Modified  time.Time    `json:"modified,omitzero"`
}

func snapshotBackup(ctx context.Context, parent *os.Root, name string) (*backupTree, error) {
	volume, err := volumeAt(parent, ".")
	if err != nil {
		return nil, err
	}
	tree, err := readBackupTree(ctx, parent, name, volume)
	if err != nil {
		return nil, fmt.Errorf("inspect extraction tree %q: %w", name, err)
	}
	return tree, nil
}

func readBackupTree(ctx context.Context, parent *os.Root, name, volume string) (*backupTree, error) {
	root, err := safepath.OpenChild(parent, name, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	id, _, err := safepath.Identify(file, info)
	if err != nil {
		return nil, err
	}
	mount, err := directoryVolume(file, info)
	if err != nil {
		return nil, err
	}
	if mount != volume {
		return nil, fmt.Errorf("extraction directory %q crosses a filesystem mount", name)
	}
	tree := &backupTree{
		Stamp: directoryStamp{ID: id, Modified: info.ModTime()},
		Mode:  info.Mode(),
	}
	children, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		tree.Children = make(map[string]backupEntry, len(children))
	}
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		childName := child.Name()
		if !utf8.ValidString(childName) {
			return nil, fmt.Errorf("cannot record extraction entry %q with an invalid UTF-8 name", childName)
		}
		var entry backupEntry
		if child.IsDir() {
			entry.Directory, err = readBackupTree(ctx, root, childName, volume)
		} else {
			entry, err = readBackupLeaf(ctx, root, childName)
		}
		if err != nil {
			return nil, fmt.Errorf("inspect entry %q: %w", childName, err)
		}
		tree.Children[childName] = entry
	}
	current, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !current.IsDir() || !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) {
		return nil, fmt.Errorf("directory %q changed while inspecting", name)
	}
	return tree, nil
}

func readBackupLeaf(ctx context.Context, parent *os.Root, name string) (backupEntry, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return backupEntry{}, err
	}
	entry := backupEntry{Mode: info.Mode(), Modified: info.ModTime()}
	switch {
	case info.Mode().IsRegular():
		// The caller enumerated actual names in the directory.
		current, err := inspectFile(ctx, parent, name, true, (*os.Root).Lstat)
		if err != nil {
			return backupEntry{}, err
		}
		if current == nil || !sameEntry(info, current.info) {
			return backupEntry{}, fmt.Errorf("file %q changed while inspecting", name)
		}
		entry.File = &current.fingerprint
	case info.Mode()&os.ModeSymlink != 0:
		entry.Link, err = parent.Readlink(name)
		if err != nil {
			return backupEntry{}, err
		}
		if !utf8.ValidString(entry.Link) {
			return backupEntry{}, fmt.Errorf("cannot record symlink %q with an invalid UTF-8 target", name)
		}
	default:
		return backupEntry{}, fmt.Errorf("cannot verify extraction entry %q with mode %s", name, info.Mode())
	}
	return entry, nil
}

func (entry backupEntry) matchesLeaf(other backupEntry) bool {
	if entry.Mode != other.Mode || !entry.Modified.Equal(other.Modified) || entry.Link != other.Link {
		return false
	}
	if entry.File == nil || other.File == nil {
		return entry.File == other.File
	}
	a, b := entry.File, other.File
	return a.ID == b.ID && a.Size == b.Size && a.Modified.Equal(b.Modified) && a.SHA256 == b.SHA256
}

func (tree *backupTree) verify(current *backupTree, path string, partial bool) error {
	if tree == nil || current.Stamp.ID != tree.Stamp.ID || current.Mode != tree.Mode ||
		(!partial && (!current.Stamp.matches(&tree.Stamp) || len(current.Children) != len(tree.Children))) {
		return fmt.Errorf("extraction tree %q changed", path)
	}
	for name, child := range current.Children {
		expected, ok := tree.Children[name]
		childPath := filepath.Join(path, name)
		if !ok || (child.Directory == nil) != (expected.Directory == nil) {
			return fmt.Errorf("unexpected extraction entry %q", childPath)
		}
		if child.Directory != nil {
			if err := expected.Directory.verify(child.Directory, childPath, partial); err != nil {
				return err
			}
		} else if !expected.matchesLeaf(child) {
			return fmt.Errorf("extraction entry %q changed", childPath)
		}
	}
	return nil
}

func verifyBackup(ctx context.Context, parent *os.Root, name string, expected *backupTree, partial bool) error {
	current, err := snapshotBackup(ctx, parent, name)
	if err != nil {
		return err
	}
	return expected.verify(current, name, partial)
}

func cleanBackup(ctx context.Context, parent *os.Root, name string, intent extractionIntent, partial bool) error {
	if intent.PreviousTree == nil {
		// Earlier versions recorded only the directory root. An originally
		// empty backup can be removed with a single, nonrecursive operation.
		if !intent.PreviousEmpty {
			return fmt.Errorf("backup %q has no recorded descendant information", name)
		}
		if err := verifyTreeVolume(ctx, parent, name); err != nil {
			return err
		}
		return parent.Remove(name)
	}
	current, err := snapshotBackup(ctx, parent, name)
	if err != nil {
		return err
	}
	if err := intent.PreviousTree.verify(current, name, partial); err != nil {
		return err
	}
	return removeBackupEntries(ctx, parent, name, current)
}

// Remove only entries that passed verification. A new entry left behind in
// any directory makes its final nonrecursive removal fail.
func removeBackupEntries(ctx context.Context, parent *os.Root, name string, tree *backupTree) error {
	root, err := safepath.OpenChild(parent, name, false)
	if err != nil {
		return err
	}
	defer root.Close()
	id, err := safepath.ParentIdentity(root)
	if err != nil {
		return err
	}
	if id != tree.Stamp.ID {
		return fmt.Errorf("backup directory %q changed before cleanup", name)
	}
	for childName, expected := range tree.Children {
		if err := ctx.Err(); err != nil {
			return err
		}
		if expected.Directory != nil {
			if err := removeBackupEntries(ctx, root, childName, expected.Directory); err != nil {
				return err
			}
			continue
		}
		current, err := readBackupLeaf(ctx, root, childName)
		if err != nil {
			return err
		}
		if !expected.matchesLeaf(current) {
			return fmt.Errorf("backup entry %q changed before cleanup", childName)
		}
		if err := root.Remove(childName); err != nil {
			return err
		}
	}
	current, err := inspectDirectory(parent, name)
	if err != nil {
		return err
	}
	if current == nil || current.ID != tree.Stamp.ID {
		return fmt.Errorf("backup directory %q changed before cleanup", name)
	}
	root.Close()
	return parent.Remove(name)
}
