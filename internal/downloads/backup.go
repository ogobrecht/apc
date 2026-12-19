package downloads

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// appendDirectoryInfos uses the live file info retained by snapshotBackup.
func (tree *backupTree) appendDirectoryInfos(dirs []os.FileInfo) []os.FileInfo {
	dirs = append(dirs, tree.Stamp.info)
	for _, entry := range tree.Children {
		if entry.Directory != nil {
			dirs = entry.Directory.appendDirectoryInfos(dirs)
		}
	}
	return dirs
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
		Stamp: directoryStamp{ID: id, Modified: info.ModTime(), info: info},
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
	return entry.Mode == other.Mode && entry.Modified.Equal(other.Modified) &&
		entry.Link == other.Link && entry.File.matches(other.File)
}

func (tree *backupTree) verify(current *backupTree, path string, allowPartial bool) error {
	if tree == nil || current.Stamp.ID != tree.Stamp.ID || current.Mode != tree.Mode {
		return fmt.Errorf("extraction tree %q changed", path)
	}
	// Deletions during cleanup can change directory mtimes and child counts.
	if !allowPartial && (!current.Stamp.Modified.Equal(tree.Stamp.Modified) || len(current.Children) != len(tree.Children)) {
		return fmt.Errorf("extraction tree %q changed", path)
	}
	for name, child := range current.Children {
		expected, ok := tree.Children[name]
		childPath := filepath.Join(path, name)
		if !ok || (child.Directory == nil) != (expected.Directory == nil) {
			return fmt.Errorf("unexpected extraction entry %q", childPath)
		}
		if child.Directory != nil {
			if err := expected.Directory.verify(child.Directory, childPath, allowPartial); err != nil {
				return err
			}
		} else if !expected.matchesLeaf(child) {
			return fmt.Errorf("extraction entry %q changed", childPath)
		}
	}
	return nil
}

// verifyBackup returns the current manifest, or nil for a verified legacy empty backup.
func verifyBackup(ctx context.Context, parent *os.Root, name string, intent extractionIntent, allowPartial bool) (*backupTree, error) {
	if intent.PreviousTree == nil {
		return nil, verifyLegacyEmptyBackup(ctx, parent, name, intent)
	}
	current, err := snapshotBackup(ctx, parent, name)
	if err != nil {
		return nil, err
	}
	if err := intent.PreviousTree.verify(current, name, allowPartial); err != nil {
		return nil, err
	}
	return current, nil
}

func cleanBackup(ctx context.Context, parent *os.Root, name string, intent extractionIntent, allowPartial bool) error {
	current, err := verifyBackup(ctx, parent, name, intent, allowPartial)
	if err != nil {
		return err
	}
	if current == nil {
		return parent.Remove(name)
	}
	return removeBackupEntries(ctx, parent, name, current)
}

// Earlier journals recorded the root identity and whether it was empty.
func verifyLegacyEmptyBackup(ctx context.Context, parent *os.Root, name string, intent extractionIntent) error {
	if !intent.PreviousEmpty {
		return fmt.Errorf("backup %q has no recorded descendant information", name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	volume, err := volumeAt(parent, ".")
	if err != nil {
		return err
	}
	root, err := safepath.OpenChild(parent, name, false)
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	mount, err := directoryVolume(file, info)
	if err != nil {
		return err
	}
	if mount != volume {
		return fmt.Errorf("backup %q crosses a filesystem mount", name)
	}
	children, err := file.ReadDir(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(children) != 0 {
		return fmt.Errorf("recorded empty backup %q contains unexpected entries", name)
	}
	current, err := inspectDirectory(parent, name)
	if err != nil {
		return err
	}
	if current == nil || current.ID != intent.Previous.ID || !os.SameFile(info, current.info) {
		return fmt.Errorf("backup directory %q changed during verification", name)
	}
	return nil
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
