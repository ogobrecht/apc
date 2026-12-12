package podman

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestPrivateExecBackendHasOwnProcessGroup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires local rootless Linux adapter")
	}
	var process *exec.Cmd
	cli := CLI{command: func(ctx context.Context, args ...string) *exec.Cmd {
		if args[0] == "info" {
			return startProcess(ctx, privateExecInfo)
		}
		process = execBackendProcess(t, ctx, "service", strings.TrimPrefix(args[4], "unix://"))
		return process
	}}
	_, closeAPI, err := cli.openExecAPI(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer closeAPI()
	group, err := syscall.Getpgid(process.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if group != process.Process.Pid {
		t.Errorf("private API service process group = %d, want its PID %d", group, process.Process.Pid)
	}
}
