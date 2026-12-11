//go:build linux || darwin

package downloads

import (
	"os"
	"syscall"
	"unsafe"
)

// renameDirectory moves one checked entry without replacing any destination.
// Both names are relative to the supplied directory handles.
func renameDirectory(from *os.Root, oldName string, to *os.Root, newName string) error {
	oldPath, err := syscall.BytePtrFromString(oldName)
	if err != nil {
		return err
	}
	newPath, err := syscall.BytePtrFromString(newName)
	if err != nil {
		return err
	}
	oldDir, err := from.Open(".")
	if err != nil {
		return err
	}
	defer oldDir.Close()
	newDir, err := to.Open(".")
	if err != nil {
		return err
	}
	defer newDir.Close()
	_, _, errno := syscall.Syscall6(exclusiveRenameTrap(), oldDir.Fd(), uintptr(unsafe.Pointer(oldPath)),
		newDir.Fd(), uintptr(unsafe.Pointer(newPath)), exclusiveRenameFlag, 0)
	if errno != 0 {
		return &os.LinkError{Op: "rename without replacement", Old: oldName, New: newName, Err: errno}
	}
	return nil
}
