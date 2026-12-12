//go:build podmanintegration

package experiments

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/podman"
)

func TestTwoServiceLocalhostWorkflow(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skipf("Podman is unavailable: %v", err)
	}

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "project with spaces")
	caller := filepath.Join(root, "elsewhere")
	for _, dir := range []string{project, caller} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	podName := "apc-localhost-" + strings.ToLower(rand.Text())
	fixture := filepath.Join("testdata", "two-service")
	conf, err := os.ReadFile(filepath.Join(fixture, "apc.toml"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(filepath.Join(fixture, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{
		"apc.toml":  bytes.ReplaceAll(conf, []byte("apc-localhost-demo"), []byte(podName)),
		"hello.txt": payload,
	} {
		if err := os.WriteFile(filepath.Join(project, name), contents, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	executable := filepath.Join(root, "apc")
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	workflowCommand(t, t.Context(), 2*time.Minute, "../..", "go", "build", "-o", executable, "./cmd/apc")
	t.Logf("Host: %s/%s\n%s", runtime.GOOS, runtime.GOARCH,
		workflowCommand(t, t.Context(), 20*time.Second, caller, "podman", "version"))
	t.Log(workflowCommand(t, t.Context(), 20*time.Second, caller, "podman", "info", "--format",
		"Backend host={{.Host.OS}}/{{.Host.Arch}} rootless={{.Host.Security.Rootless}} network={{.Host.NetworkBackend}} runtime={{.Host.OCIRuntime.Name}} storage={{.Store.GraphDriverName}}"))

	configPath, err := filepath.Rel(caller, filepath.Join(project, "apc.toml"))
	if err != nil {
		t.Fatal(err)
	}
	apc := func(ctx context.Context, timeout time.Duration, args ...string) string {
		return workflowCommand(t, ctx, timeout, caller, executable, append([]string{"--config", configPath}, args...)...)
	}

	pull := apc(t.Context(), 5*time.Minute, "pull")
	t.Log(pull)
	requireWorkflowLine(t, pull, `Image "docker.io/library/busybox:1.37.0" (services: reader, web): pulled`)
	downloaded, err := os.ReadFile(filepath.Join(project, "downloaded content", "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(downloaded, payload) {
		t.Fatalf("downloaded file = %q, want %q", downloaded, payload)
	}

	// Register cleanup before start so that it also covers partial creation.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pod, err := (podman.CLI{}).InspectPod(ctx, podName)
		if errors.Is(err, podman.ErrPodMissing) {
			return
		}
		if err != nil {
			t.Errorf("look up disposable pod %s for cleanup: %v", podName, err)
			return
		}
		id, err := hex.DecodeString(pod.ID)
		if err != nil || len(id) != 32 || pod.Name != podName || pod.Labels["apc.demo"] != podName || pod.Labels["managed_by"] != "apc" {
			t.Errorf("could not verify disposable pod %s for cleanup", podName)
			return
		}
		workflowCommand(t, ctx, 20*time.Second, caller, "podman", "pod", "rm", "--force", "--time", "1", "--", pod.ID)
		t.Logf("Removed disposable pod %s", podName)
	})

	start := apc(t.Context(), 3*time.Minute, "start")
	t.Log(start)
	requireWorkflowLine(t, start, `Service "web": created and started`)
	requireWorkflowLine(t, start, `Service "reader": created and started`)

	// The reader retries while the web Service is starting. Snapshot logs
	// until the HTTP response appears or the readiness deadline expires.
	marker := strings.TrimSpace(string(payload))
	webLine := "web: download: " + marker
	readerLine := "reader: localhost response: " + marker
	ready, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var logs string
	for ready.Err() == nil {
		logs = apc(ready, 15*time.Second, "logs")
		if hasWorkflowLine(logs, webLine) && hasWorkflowLine(logs, readerLine) {
			break
		}
		select {
		case <-ready.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.Log(logs)
	requireWorkflowLine(t, logs, webLine)
	requireWorkflowLine(t, logs, readerLine)

	inspect := func() (string, map[string]runningService) {
		var pod podman.PodInspection
		if err := json.Unmarshal([]byte(apc(t.Context(), 20*time.Second, "inspect", "--pod")), &pod); err != nil {
			t.Fatalf("decode APC pod inspection: %v", err)
		}
		if pod.Name != podName || pod.ID == "" || pod.InfraContainerID == "" || len(pod.Containers) != 3 {
			t.Fatalf("unexpected pod inspection: %+v", pod)
		}

		var services []runningService
		if err := json.Unmarshal([]byte(apc(t.Context(), 20*time.Second, "inspect")), &services); err != nil {
			t.Fatalf("decode APC Service inspection: %v", err)
		}
		byName := make(map[string]runningService, 2)
		for _, service := range services {
			if service.ID == "" || service.Pod != pod.ID || !service.State.Running || service.State.StartedAt.IsZero() {
				t.Fatalf("unexpected running Service inspection: %+v", service)
			}
			service.State.StartedAt = service.State.StartedAt.UTC()
			byName[service.Name] = service
		}
		if len(services) != 2 || byName[podName+"-web"].ID == "" || byName[podName+"-reader"].ID == "" {
			t.Fatalf("unexpected Services: %+v", services)
		}
		t.Logf("Inspected pod %s and running Services %s and %s", pod.ID, byName[podName+"-web"].ID, byName[podName+"-reader"].ID)
		return pod.ID, byName
	}

	podID, services := inspect()
	repeat := apc(t.Context(), 3*time.Minute, "start")
	t.Log(repeat)
	requireWorkflowLine(t, repeat, `Service "web": already running`)
	requireWorkflowLine(t, repeat, `Service "reader": already running`)
	if afterPodID, afterServices := inspect(); afterPodID != podID || !maps.Equal(services, afterServices) {
		t.Fatalf("repeat start changed the pod or running Services: before %s %+v, after %s %+v", podID, services, afterPodID, afterServices)
	}
}

type runningService struct {
	ID    string `json:"Id"`
	Name  string
	Pod   string
	State struct {
		Running   bool
		StartedAt time.Time
	}
}

func workflowCommand(t *testing.T, parent context.Context, timeout time.Duration, dir, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %q: %v (context: %v)\nstdout:\n%s\nstderr:\n%s", name, args, err, ctx.Err(), stdout, &stderr)
	}
	if stderr.Len() > 0 {
		t.Logf("%s %q stderr:\n%s", name, args, &stderr)
	}
	return string(stdout)
}

func requireWorkflowLine(t *testing.T, output, line string) {
	t.Helper()
	if !hasWorkflowLine(output, line) {
		t.Fatalf("missing line %q in:\n%s", line, output)
	}
}

func hasWorkflowLine(output, want string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if strings.TrimSuffix(line, "\r") == want {
			return true
		}
	}
	return false
}
