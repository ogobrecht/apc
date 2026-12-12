//go:build !linux

package podman

import "os/exec"

func isolatePrivateExecProcess(*exec.Cmd) {}

func isOwnedExecSocket(string) bool { return false }
