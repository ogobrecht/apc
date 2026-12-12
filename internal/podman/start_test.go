package podman

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestStartContainerRequiresExactIDFromPodman(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, test := range []struct {
		name, output string
		wantError    bool
	}{
		{"verified ID", id, false},
		{"vanished ID", "", true},
		{"unexpected ID", strings.Repeat("b", 64), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cli := CLI{command: func(ctx context.Context, args ...string) *exec.Cmd {
				if slices.Equal(args, []string{"info", "--format", "json"}) {
					return startProcess(ctx, `{"host":{"serviceIsRemote":false}}`)
				}
				want := []string{"--remote=false", "container", "start", "--filter", "id=^" + id + "$"}
				if !slices.Equal(args, want) {
					t.Fatalf("Podman args = %q, want %q", args, want)
				}
				return startProcess(ctx, test.output)
			}}
			if err := cli.StartContainer(t.Context(), ContainerInspection{ID: id}); (err != nil) != test.wantError {
				t.Fatalf("StartContainer = %v, want error %v", err, test.wantError)
			}
		})
	}
}

func startProcess(ctx context.Context, output string) *exec.Cmd {
	return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartProcessFixture$", "--", output)
}

func TestCreateServiceRedactsBackendBindError(t *testing.T) {
	id := strings.Repeat("a", 64)
	cli := CLI{command: func(ctx context.Context, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartProcessFixture$", "--", "bind-error")
	}}
	_, err := cli.CreateService(t.Context(), id, "project-db", nil, "image", []string{"command-secret"},
		[]string{"PASSWORD=env-secret"}, []string{"/mount-secret:/data"})
	if err == nil || !strings.Contains(err.Error(), "backend rejected a mount") || strings.Contains(err.Error(), "-secret") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}

func TestStartProcessFixture(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "--" {
		return
	}
	output := args[len(args)-1]
	if output == "bind-error" {
		fmt.Fprintln(os.Stderr, "Error: statfs /mount-secret: no such file or directory (command-secret, env-secret)")
		os.Exit(125)
	}
	fmt.Println(output)
	os.Exit(0)
}
