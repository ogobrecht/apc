package certs

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	readControl   = 0x00020000
	writeDAC      = 0x00040000
	fileObject    = 1
	daclInfo      = 0x00000004
	protectDACL   = 0x80000000
	daclProtected = 0x1000
)

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	advapi32        = syscall.NewLazyDLL("advapi32.dll")
	reopenFile      = kernel32.NewProc("ReOpenFile")
	convertSDDL     = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	getAce          = advapi32.NewProc("GetAce")
	getDACL         = advapi32.NewProc("GetSecurityDescriptorDacl")
	getSDControl    = advapi32.NewProc("GetSecurityDescriptorControl")
	setSecurityInfo = advapi32.NewProc("SetSecurityInfo")
	getSecurityInfo = advapi32.NewProc("GetSecurityInfo")
)

func reopenSecurity(file *os.File, access uintptr) (syscall.Handle, error) {
	handle, _, err := reopenFile.Call(file.Fd(), access,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, 0)
	runtime.KeepAlive(file)
	if syscall.Handle(handle) == syscall.InvalidHandle {
		return 0, fmt.Errorf("open file security: %w", err)
	}
	return syscall.Handle(handle), nil
}

func userDACL(use func(unsafe.Pointer) error) error {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	sid, err := user.User.Sid.String()
	if err != nil {
		return err
	}
	sddl, err := syscall.UTF16PtrFromString("D:P(A;;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	var sd syscall.Handle
	ok, _, err := convertSDDL.Call(uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&sd)), 0)
	if ok == 0 {
		return fmt.Errorf("build private key ACL: %w", err)
	}
	defer syscall.LocalFree(sd)
	var present, defaulted uint32
	var acl unsafe.Pointer
	ok, _, err = getDACL.Call(uintptr(sd), uintptr(unsafe.Pointer(&present)), uintptr(unsafe.Pointer(&acl)),
		uintptr(unsafe.Pointer(&defaulted)))
	if ok == 0 {
		return fmt.Errorf("read private key ACL: %w", err)
	}
	return use(acl)
}

func protectKey(file *os.File) error {
	handle, err := reopenSecurity(file, writeDAC)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)
	return userDACL(func(acl unsafe.Pointer) error {
		status, _, _ := setSecurityInfo.Call(uintptr(handle), fileObject, daclInfo|protectDACL, 0, 0, uintptr(acl), 0)
		if status != 0 {
			return fmt.Errorf("protect private key ACL: %w", syscall.Errno(status))
		}
		return nil
	})
}

func keyIsPrivate(file *os.File, _ os.FileInfo) (bool, error) {
	handle, err := reopenSecurity(file, readControl)
	if err != nil {
		return false, err
	}
	defer syscall.CloseHandle(handle)
	var sd syscall.Handle
	var acl unsafe.Pointer
	status, _, _ := getSecurityInfo.Call(uintptr(handle), fileObject, daclInfo, 0, 0,
		uintptr(unsafe.Pointer(&acl)), 0, uintptr(unsafe.Pointer(&sd)))
	if status != 0 {
		return false, fmt.Errorf("read key ACL: %w", syscall.Errno(status))
	}
	defer syscall.LocalFree(sd)
	var flags uint16
	var revision uint32
	ok, _, err := getSDControl.Call(uintptr(sd), uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Pointer(&revision)))
	if ok == 0 {
		return false, fmt.Errorf("read key ACL controls: %w", err)
	}
	if acl == nil || flags&daclProtected == 0 {
		return false, nil
	}
	var same bool
	err = userDACL(func(expected unsafe.Pointer) error {
		want, err := singleACE(expected)
		if err != nil {
			return err
		}
		got, err := singleACE(acl)
		same = got != nil && bytes.Equal(want, got)
		return err
	})
	return same, err
}

func singleACE(acl unsafe.Pointer) ([]byte, error) {
	// AceCount begins at byte 4 in the ACL header.
	if *(*uint16)(unsafe.Add(acl, 4)) != 1 {
		return nil, nil
	}
	var ace unsafe.Pointer
	ok, _, err := getAce.Call(uintptr(acl), 0, uintptr(unsafe.Pointer(&ace)))
	if ok == 0 {
		return nil, fmt.Errorf("read key ACL entry: %w", err)
	}
	size := *(*uint16)(unsafe.Add(ace, 2)) // AceSize in ACE_HEADER
	return unsafe.Slice((*byte)(ace), int(size)), nil
}
