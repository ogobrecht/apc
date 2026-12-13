//go:build linux || darwin

package certs

import "os"

func protectKey(file *os.File) error {
	return file.Chmod(0o600)
}

func keyIsPrivate(_ *os.File, info os.FileInfo) (bool, error) {
	return info.Mode().Perm()&0o077 == 0, nil
}
