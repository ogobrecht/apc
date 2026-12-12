package podman

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"text/template"
)

func TestGuestServiceTemplateUsesPodmanInspectFields(t *testing.T) {
	target := serviceMutationTarget()
	// Podman's inspect template exposes the Go field ID, whose JSON key is Id.
	observation := struct {
		ID, Name, Pod string
		Config        struct{ Labels map[string]string }
	}{ID: target.ID, Name: target.Name, Pod: target.PodID}
	observation.Config.Labels = target.Config.Labels
	format, err := template.New("inspect").Parse(serviceFormat)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := format.Execute(&output, observation); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`"%s" "project-db" "%s" "apc" "project-id" "service" "db"`, target.ID, target.PodID)
	if output.String() != want {
		t.Fatalf("inspect output = %q, want %q", output.String(), want)
	}
}

const (
	machineURI         = "ssh://core@127.0.0.1:53298/run/user/501/podman/podman.sock"
	machineConnection  = `{"Name":"alias","Default":true,"URI":"` + machineURI + `"}`
	runningMachineJSON = `{"Name":"vm","Running":true,"Port":53298,"RemoteUsername":"core"}`
	remoteBackend      = `{"host":{"serviceIsRemote":true,"hostname":"guest","security":{"rootless":true},
		"remoteSocket":{"path":"unix:///run/user/501/podman/podman.sock"}},
		"store":{"graphRoot":"/graph's root","runRoot":"/run root"}}`
)

func TestStartContainerMachineRouting(t *testing.T) {
	for _, test := range []struct {
		name, connection, host, connections, machines, backend, want string
	}{
		{name: "ambiguous defaults", connections: machineConnection + "," + machineConnection, want: "one selected Podman connection"},
		{name: "ambiguous named connection", connection: "alias", connections: machineConnection + "," + machineConnection, want: "one selected Podman connection"},
		{name: "missing named connection", connection: "missing", want: "one selected Podman connection"},
		{name: "arbitrary remote", host: strings.Replace(machineURI, "127.0.0.1", "example.com", 1), want: "local machine SSH endpoint"},
		{name: "wrong socket", host: strings.Replace(machineURI, "/501/", "/502/", 1), want: "machine account and socket"},
		{name: "unverified backend mode", backend: `{"host":{}}`, want: "whether the selected Podman backend is remote"},
		{name: "missing store", backend: strings.Replace(remoteBackend, "/run root", "", 1), want: "selected Podman store"},
		{name: "wrong SSH port", host: strings.Replace(machineURI, ":53298", ":53299", 1), want: "one running machine"},
		{name: "wrong SSH user", host: strings.Replace(machineURI, "core@", "other@", 1), want: "one running machine"},
		{name: "machine stopped", machines: strings.Replace(runningMachineJSON, "true", "false", 1), want: "one running machine"},
		{name: "ambiguous machines", machines: runningMachineJSON + "," + strings.Replace(runningMachineJSON, `"vm"`, `"second"`, 1), want: "one running machine"},
		{name: "stopped machine shares selected name", machines: runningMachineJSON + "," + strings.Replace(runningMachineJSON, "true", "false", 1), want: "one running machine"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CONTAINER_CONNECTION", test.connection)
			t.Setenv("CONTAINER_HOST", test.host)
			cli := mutationTestCLI(t, test.backend, test.connections, test.machines, func(context.Context, ...string) *exec.Cmd {
				t.Fatal("mutation reached machine SSH")
				return nil
			})
			if err := cli.StartContainer(t.Context(), serviceMutationTarget()); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("StartContainer = %v, want %q", err, test.want)
			}
		})
	}
}

func TestServiceMutationVerifiesAndMutatesInGuest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest command fixture requires a POSIX shell")
	}
	for _, test := range []struct {
		name, change, want string
		operation          string
		mutates            bool
	}{
		{name: "default connection", mutates: true},
		{name: "named connection", change: "named", mutates: true},
		{name: "explicit host", change: "host", mutates: true},
		{name: "root account", change: "root", mutates: true},
		{name: "wrong guest account", change: "user", want: "verify guest account"},
		{name: "wrong guest UID", change: "uid", want: "verify guest account"},
		{name: "wrong guest store", change: "store", want: "verify guest store"},
		{name: "wrong pod membership", change: "pod", want: "verify the owned Service container"},
		{name: "wrong ownership", change: "labels", want: "verify the owned Service container"},
		{name: "full ID is a replacement name", change: "replacement", want: "verify the owned Service container"},
		{name: "vanished before inspect", change: "absent", want: "verify the owned Service container"},
		{name: "vanished after inspect", change: "vanished", mutates: true, want: "did not report starting the verified container ID"},
		{name: "unexpected mutation output", change: "output", mutates: true, want: "did not report starting the verified container ID"},
		{name: "stop through guest", operation: "stop", mutates: true},
		{name: "stop refuses guest replacement", operation: "stop", change: "replacement", want: "verify the owned Service container"},
		{name: "stop target vanishes after guest inspection", operation: "stop", change: "vanished", mutates: true, want: "did not report stopping the verified container ID"},
		{name: "stop reports a different ID", operation: "stop", change: "output", mutates: true, want: "did not report stopping the verified container ID"},
		{name: "restart through guest", operation: "restart", mutates: true},
		{name: "restart target vanishes after guest inspection", operation: "restart", change: "vanished", mutates: true, want: "did not report restarting the verified container ID"},
		{name: "remove through guest", operation: "rm", mutates: true},
		{name: "remove refuses guest replacement", operation: "rm", change: "replacement", want: "verify the owned Service container"},
		{name: "remove target vanishes after guest inspection", operation: "rm", change: "vanished", mutates: true, want: "did not report removing the verified container ID"},
		{name: "remove reports a different ID", operation: "rm", change: "output", mutates: true, want: "did not report removing the verified container ID"},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation := test.operation
			if operation == "" {
				operation = "start"
			}
			mutationArgs := "container " + operation + " --filter id=^" + serviceMutationTarget().ID + "$"
			if operation == "rm" {
				mutationArgs += " --force"
			}
			t.Setenv("CONTAINER_CONNECTION", "")
			t.Setenv("CONTAINER_HOST", "")
			backend := remoteBackend
			user, uid, rootless := "core", "501", true
			switch test.change {
			case "named":
				t.Setenv("CONTAINER_CONNECTION", "alias")
				t.Setenv("CONTAINER_HOST", "unix:///ignored.sock")
			case "host":
				t.Setenv("CONTAINER_HOST", machineURI)
			case "root":
				rootURI := strings.ReplaceAll(strings.ReplaceAll(machineURI, "core@", "root@"), "/run/user/501/", "/run/")
				t.Setenv("CONTAINER_HOST", rootURI)
				backend = strings.ReplaceAll(strings.ReplaceAll(backend, "/run/user/501/", "/run/"), `"rootless":true`, `"rootless":false`)
				user, uid, rootless = "root", "0", false
			}

			target := serviceMutationTarget()
			calls := filepath.Join(t.TempDir(), "calls")
			dir := t.TempDir()
			writeGuestFixture(t, dir, "id", `
case "$1" in
-un) if [ "$CHANGE" = user ]; then echo other; else echo "$GUEST_USER"; fi ;;
-u) if [ "$CHANGE" = uid ]; then echo 502; else echo "$GUEST_UID"; fi ;;
*) exit 99 ;;
esac
`)
			writeGuestFixture(t, dir, "podman", `
[ "$1" = --remote=false ] || exit 99
shift
case "$*" in
"info --format "*)
	if [ "$CHANGE" = store ]; then echo wrong-store; else printf '%s\n' "$STORE"; fi ;;
"container inspect --format "*" -- $ID")
	case "$CHANGE" in
	pod) printf '%s\n' "$IDENTITY" | sed "s/$POD_ID/$OTHER_ID/" ;;
	labels) printf '%s\n' "$IDENTITY" | sed 's/"project-id"/"other-project"/' ;;
	replacement) printf '"%s" "%s" "%s" "apc" "project-id" "service" "db"\n' "$OTHER_ID" "$ID" "$POD_ID" ;;
	absent) exit 125 ;;
	*) printf '%s\n' "$IDENTITY" ;;
	esac ;;
"$MUTATION_ARGS")
	printf '%s\n' "$*" >> "$CALLS"
	case "$CHANGE" in
	vanished) ;;
	output) echo "$OTHER_ID" ;;
	*) echo "$ID" ;;
	esac ;;
*) exit 99 ;;
esac
`)
			sshCalls := 0
			cli := mutationTestCLI(t, backend, "", "", func(ctx context.Context, args ...string) *exec.Cmd {
				sshCalls++
				want := []string{"machine", "ssh", "--username", user, "--", "vm"}
				if len(args) != len(want)+1 || !slices.Equal(args[:len(want)], want) {
					t.Fatalf("Podman SSH args = %q, want prefix %q and a command", args, want)
				}
				cmd := exec.CommandContext(ctx, "sh", "-c", args[len(want)])
				cmd.Env = append(os.Environ(),
					"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "CHANGE="+test.change, "MUTATION_ARGS="+mutationArgs,
					"GUEST_USER="+user, "GUEST_UID="+uid, "ID="+target.ID, "POD_ID="+target.PodID,
					"OTHER_ID="+strings.Repeat("c", 64), "CALLS="+calls,
					"STORE="+fmt.Sprintf(`"guest" "/graph's root" "/run root" %t`, rootless),
					"IDENTITY="+fmt.Sprintf(`"%s" "project-db" "%s" "apc" "project-id" "service" "db"`, target.ID, target.PodID),
				)
				return cmd
			})
			mutate := cli.StartContainer
			switch operation {
			case "stop":
				mutate = cli.StopContainer
			case "restart":
				mutate = cli.RestartContainer
			case "rm":
				mutate = cli.RemoveContainer
			}
			err := mutate(t.Context(), target)
			switch {
			case test.want == "" && err != nil:
				t.Fatalf("%s container = %v, want success", operation, err)
			case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
				t.Fatalf("%s container = %v, want %q", operation, err, test.want)
			}
			if sshCalls != 1 {
				t.Fatalf("used %d SSH sessions, want one", sshCalls)
			}
			data, err := os.ReadFile(calls)
			if test.mutates {
				if want := mutationArgs + "\n"; err != nil || string(data) != want {
					t.Fatalf("guest mutation = %q, %v, want %q", data, err, want)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("guest mutation ran or log was unreadable: %q, %v", data, err)
			}
		})
	}
}

func TestAttachClientVerifiesInvocationInGuest(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("guest command fixture requires a POSIX shell")
	}
	t.Setenv("CONTAINER_CONNECTION", "")
	t.Setenv("CONTAINER_HOST", "")
	target := serviceMutationTarget()
	target.Config.Labels["apc.role"] = "client"
	target.Config.Labels[ClientInvocationLabel] = strings.Repeat("c", 32)
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("token changed %t", changed), func(t *testing.T) {
			dir := t.TempDir()
			writeGuestFixture(t, dir, "id", `
case "$1" in
	-un) echo core ;;
	-u) echo 501 ;;
	*) exit 99 ;;
esac
`)
			writeGuestFixture(t, dir, "podman", `
[ "$1" = --remote=false ] || exit 99
case "$2:$3" in
	info:--format) printf '%s\n' "$STORE" ;;
	container:inspect)
		[ "$4" = --format ] && [ "$5" = "$FORMAT" ] && [ "$6:$7" = "--:$ID" ] || exit 99
		printf '%s\n' "$IDENTITY" ;;
	container:start)
		[ "$4:$5:$6:$7:$8" = "--filter:id=^${ID}\$:--attach:--interactive:--sig-proxy=true" ] || exit 99
		cat
		exit 42 ;;
	*) exit 99 ;;
esac
`)
			cli := mutationTestCLI(t, "", "", "", func(ctx context.Context, args ...string) *exec.Cmd {
				want := []string{"machine", "ssh", "--username", "core", "--", "vm"}
				if len(args) != len(want)+1 || !slices.Equal(args[:len(want)], want) {
					t.Fatalf("Podman SSH args = %q, want prefix %q and a command", args, want)
				}
				cmd := exec.CommandContext(ctx, "sh", "-c", args[len(want)])
				token := target.Config.Labels[ClientInvocationLabel]
				if changed {
					token = strings.Repeat("d", 32)
				}
				cmd.Env = append(os.Environ(),
					"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "ID="+target.ID,
					`STORE="guest" "/graph's root" "/run root" true`, "FORMAT="+clientMutationFormat,
					"IDENTITY="+fmt.Sprintf(`"%s" "project-db" "%s" "apc" "project-id" "client" "db" "%s"`, target.ID, target.PodID, token),
				)
				return cmd
			})
			var stdout, stderr bytes.Buffer
			done, err := cli.AttachClient(t.Context(), target, strings.NewReader("input"), &stdout, &stderr)
			if err != nil {
				t.Fatal(err)
			}
			exit, ok := (<-done).(*exec.ExitError)
			if !ok {
				t.Fatal("expected a subprocess exit status")
			}
			if changed {
				if exit.ExitCode() != 125 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "verify guest container") {
					t.Fatalf("guest accepted changed token: %v, stdout = %q, stderr = %q", exit, &stdout, &stderr)
				}
			} else if exit.ExitCode() != 42 || stdout.String() != "input" || stderr.Len() != 0 {
				t.Fatalf("guest attachment = %v, stdout = %q, stderr = %q", exit, &stdout, &stderr)
			}
		})
	}
}

func serviceMutationTarget() ContainerInspection {
	target := ContainerInspection{ID: strings.Repeat("a", 64), PodID: strings.Repeat("b", 64), Name: "project-db"}
	target.Config.Labels = map[string]string{
		"managed_by": "apc", "apc.project_id": "project-id", "apc.role": "service", "apc.name": "db",
	}
	return target
}

func mutationTestCLI(t *testing.T, backend, connections, machines string, ssh func(context.Context, ...string) *exec.Cmd) CLI {
	t.Helper()
	if backend == "" {
		backend = remoteBackend
	}
	if connections == "" {
		connections = machineConnection
	}
	if machines == "" {
		machines = runningMachineJSON
	}
	return CLI{command: func(ctx context.Context, args ...string) *exec.Cmd {
		switch {
		case slices.Equal(args, []string{"info", "--format", "json"}):
			return startProcess(ctx, backend)
		case slices.Equal(args, []string{"system", "connection", "list", "--format", "json"}):
			return startProcess(ctx, "["+connections+"]")
		case slices.Equal(args, []string{"machine", "list", "--format", "json"}):
			return startProcess(ctx, "["+machines+"]")
		case len(args) >= 2 && args[0] == "machine" && args[1] == "ssh":
			return ssh(ctx, args...)
		}
		t.Fatalf("unexpected Podman command %q", args)
		return nil
	}}
}

func writeGuestFixture(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
}
