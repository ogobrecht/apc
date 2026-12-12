//go:build !linux

package podman

func isOwnedExecSocket(string) bool { return false }
