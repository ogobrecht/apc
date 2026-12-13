package safepath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// RenameExclusive moves an entry without replacing any destination.
func RenameExclusive(from *os.Root, oldName string, to *os.Root, newName string) error {
	fromGuard, err := guardRenameParent(from)
	if err != nil {
		return err
	}
	defer fromGuard.Close()
	if from != to {
		toGuard, err := guardRenameParent(to)
		if err != nil {
			return err
		}
		defer toGuard.Close()
	}
	oldPath := filepath.Join(from.Name(), oldName)
	newPath := filepath.Join(to.Name(), newName)
	oldUTF16, err := syscall.UTF16PtrFromString(extendedPath(oldPath))
	if err != nil {
		return err
	}
	newUTF16, err := syscall.UTF16PtrFromString(extendedPath(newPath))
	if err != nil {
		return err
	}
	// MoveFileW fails if the destination exists, including an empty directory.
	if err := syscall.MoveFile(oldUTF16, newUTF16); err != nil {
		return &os.LinkError{Op: "rename without replacement", Old: oldPath, New: newPath, Err: err}
	}
	return nil
}

// MoveFileW takes paths. Keep each verified parent open without delete sharing
// so another process cannot rename the parent while those paths are in use.
func guardRenameParent(root *os.Root) (*os.File, error) {
	const readAttributes = 0x80 // FILE_READ_ATTRIBUTES
	path, err := syscall.UTF16PtrFromString(extendedPath(root.Name()))
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(path, readAttributes,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "guard rename parent", Path: root.Name(), Err: err}
	}
	file := os.NewFile(uintptr(handle), root.Name())
	current, err := file.Stat()
	if err == nil {
		var expected os.FileInfo
		expected, err = root.Stat(".")
		if err == nil && current.IsDir() && os.SameFile(current, expected) {
			return file, nil
		}
	}
	file.Close()
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("rename parent %q changed", root.Name())
}

func extendedPath(path string) string {
	if strings.HasPrefix(path, `\\`) {
		return `\\?\UNC\` + path[2:]
	}
	return `\\?\` + path
}
