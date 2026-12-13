package podman

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestImageExists(t *testing.T) {
	const reference = "example.org/web:latest"
	for _, tc := range []struct {
		name       string
		exitCode   int
		wantExists bool
		wantError  bool
	}{
		{name: "present", wantExists: true},
		{name: "missing", exitCode: 1},
		{name: "storage failure", exitCode: 125, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := fixtureCLI(t, tc.exitCode, "image", "exists", "--", reference)
			exists, err := cli.ImageExists(t.Context(), reference)
			if tc.wantError {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != tc.exitCode {
					t.Fatalf("ImageExists error = %v, want exit %d", err, tc.exitCode)
				}
				if !strings.Contains(err.Error(), "fixture diagnostic") || !strings.Contains(err.Error(), reference) {
					t.Errorf("ImageExists error = %v, want reference and stderr", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if exists != tc.wantExists {
				t.Errorf("exists = %v, want %v", exists, tc.wantExists)
			}
		})
	}
}

func TestPullImage(t *testing.T) {
	const reference = "example.org/web:latest"
	t.Run("always", func(t *testing.T) {
		cli := fixtureCLI(t, 0, "pull", "--policy=always", "--", reference)
		if err := cli.PullImage(t.Context(), reference, PullAlways); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing policy failure", func(t *testing.T) {
		cli := fixtureCLI(t, 125, "pull", "--policy=missing", "--", reference)
		err := cli.PullImage(t.Context(), reference, PullMissing)
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 125 || !strings.Contains(err.Error(), "fixture diagnostic") {
			t.Fatalf("PullImage error = %v, want exit 125 with stderr", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		cli := fixtureCLI(t, 0, "pull", "--policy=always", "--", reference)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := cli.PullImage(ctx, reference, PullAlways); !errors.Is(err, context.Canceled) {
			t.Fatalf("PullImage error = %v, want context cancellation", err)
		}
	})
}

func TestImageExistsWithoutPodman(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var cli CLI
	exists, err := cli.ImageExists(t.Context(), "example.org/web:latest")
	if exists || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("ImageExists = %v, %v, want false and an executable lookup error", exists, err)
	}
}

func TestImageExistsCanceled(t *testing.T) {
	const reference = "example.org/web:latest"
	cli := fixtureCLI(t, 1, "image", "exists", "--", reference)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	exists, err := cli.ImageExists(ctx, reference)
	if exists || !errors.Is(err, context.Canceled) {
		t.Fatalf("ImageExists = %v, %v, want false and context cancellation", exists, err)
	}
}

func fixtureCLI(t *testing.T, exitCode int, wantArgs ...string) CLI {
	t.Helper()
	return CLI{command: func(ctx context.Context, args ...string) *exec.Cmd {
		t.Helper()
		if !slices.Equal(args, wantArgs) {
			t.Fatalf("Podman args = %q, want %q", args, wantArgs)
		}
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPodmanProcessFixture$", "--", strconv.Itoa(exitCode))
	}}
}

func TestPodmanProcessFixture(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "--" {
		return
	}
	code, err := strconv.Atoi(args[len(args)-1])
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stderr, "fixture diagnostic")
	os.Exit(code)
}
