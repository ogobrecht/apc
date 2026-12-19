package cli_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ogobrecht/apc/internal/cli"
	"github.com/ogobrecht/apc/internal/projectstate"
)

func TestClientCustomCommand(t *testing.T) {
	for _, tt := range []struct {
		scenario, diagnostic string
		code                 int
		creates, starts, rms int
		pending              bool
	}{
		{scenario: "missing pod", diagnostic: "is missing", code: 1},
		{scenario: "stopped", diagnostic: "project pod is not running", code: 1},
		{scenario: "unowned", diagnostic: "ownership conflict", code: 1},
		{scenario: "bind missing", diagnostic: "host bind source", code: 1},
		{scenario: "pod stopped before create", diagnostic: "project pod is not running", code: 1},
		{scenario: "pod replaced before create", diagnostic: "project pod changed", code: 1},
		{scenario: "success", code: 37, creates: 1, starts: 1, rms: 1},
		{scenario: "workload exits 125", code: 125, creates: 1, starts: 1, rms: 1},
		{scenario: "startup fails", diagnostic: "did not report a verified workload exit", code: 1, creates: 1, starts: 1, rms: 1},
		{scenario: "conflict", code: 37, creates: 2, starts: 1, rms: 1},
		{scenario: "unrelated create failure", diagnostic: "image is missing", code: 1, creates: 1},
		{scenario: "lost response", code: 37, creates: 1, starts: 1, rms: 1},
		{scenario: "mismatched pod", diagnostic: "different pod", code: 1, creates: 1, rms: 1},
		{scenario: "no exact match", diagnostic: "verified Client disappeared", code: 1, creates: 1, starts: 1},
		{scenario: "cleanup fails", diagnostic: "clean up Client", code: 37, creates: 1, starts: 1, rms: 1, pending: true},
		{scenario: "cleanup fails after zero", diagnostic: "clean up Client", code: 1, creates: 1, starts: 1, rms: 1, pending: true},
		{scenario: "cancel attached start", diagnostic: "context canceled", code: 1, creates: 1, starts: 1, rms: 1},
	} {
		t.Run(tt.scenario, func(t *testing.T) {
			dir := setupClientProject(t, tt.scenario)
			ctx := t.Context()
			if tt.scenario == "cancel attached start" {
				ctx = cancelClientAtMarker(t, dir)
			}
			code, stdout, stderr := runFixtureClient(t, ctx, dir)
			if code != tt.code || !strings.Contains(stderr, tt.diagnostic) {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
			}
			if (tt.code == 37 || tt.code == 125) && (stdout != "out:piped input\n" || !strings.HasPrefix(stderr, "err:child\n")) {
				t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
			}
			calls := readClientFixture(t, dir, "calls")
			for route, want := range map[string]int{"create\n": tt.creates, "start\n": tt.starts, "rm\n": tt.rms} {
				if got := strings.Count(calls, route); got != want {
					t.Errorf("%q calls = %d, want %d\n%s", route, got, want, calls)
				}
			}
			if tt.creates == 0 && tt.scenario != "bind missing" && !strings.Contains(tt.scenario, "before create") && strings.Contains(calls, "image\n") {
				t.Errorf("backend checked image before verifying the pod:\n%s", calls)
			}
			if pending := clientLaunchRecords(t, dir); (pending != "") != tt.pending {
				t.Errorf("pending records = %s, expected pending = %t", pending, tt.pending)
			}
		})
	}
}

func TestClientPullAnnouncement(t *testing.T) {
	for _, tt := range []struct {
		scenario     string
		announcement string
		pulls        int
	}{
		{scenario: "success"},
		{scenario: "missing image", announcement: "Pulling example/tool…\n", pulls: 1},
	} {
		t.Run(tt.scenario, func(t *testing.T) {
			dir := setupClientProject(t, tt.scenario)
			code, _, stderr := runFixtureClient(t, t.Context(), dir)
			if code != 37 || !strings.HasPrefix(stderr, tt.announcement+"err:child\n") || strings.Count(stderr, "Pulling ") != tt.pulls {
				t.Fatalf("exit = %d, stderr = %q, want exit 37 and %q before child stderr", code, stderr, tt.announcement)
			}
			if got := strings.Count(readClientFixture(t, dir, "calls"), "pull\n"); got != tt.pulls {
				t.Errorf("pull calls = %d, want %d", got, tt.pulls)
			}
		})
	}
}

func TestClientCustomCommandRecoversDelayedCreate(t *testing.T) {
	dir := setupClientProject(t, "delayed create")
	code, _, stderr := runFixtureClient(t, cancelClientAtMarker(t, dir), dir)
	if code != 1 || !strings.Contains(stderr, "context canceled") || !strings.Contains(stderr, "remains unresolved") {
		t.Fatalf("canceled create exit = %d, stderr = %q", code, stderr)
	}
	first := clientLaunchRecords(t, dir)
	if first == "" {
		t.Fatal("canceled create lost the pending launch")
	}
	t.Setenv("APC_CLIENT_SCENARIO", "success")
	code, _, stderr = runFixtureClient(t, t.Context(), dir)
	if code != 37 || !strings.Contains(stderr, "create may still commit") {
		t.Fatalf("next invocation exit = %d, stderr = %q", code, stderr)
	}
	if got := clientLaunchRecords(t, dir); got != first {
		t.Fatalf("original launch record changed from %s to %s", first, got)
	}
	if err := os.Rename(filepath.Join(dir, "late"), filepath.Join(dir, "container")); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runFixtureClient(t, t.Context(), dir)
	if code != 37 || clientLaunchRecords(t, dir) != "" {
		t.Fatalf("recovered invocation exit = %d, stderr = %q", code, stderr)
	}
	if got := strings.Count(readClientFixture(t, dir, "calls"), "rm\n"); got != 3 {
		t.Fatalf("cleanup calls = %d, want 3", got)
	}
}

func TestClientCustomCommandPreservesEarlierRunningInvocation(t *testing.T) {
	dir := setupClientProject(t, "uncertain start")
	code, _, stderr := runFixtureClient(t, cancelClientAtMarker(t, dir), dir)
	if code != 1 || clientLaunchRecords(t, dir) == "" || !strings.Contains(stderr, "clean up Client") {
		t.Fatalf("uncertain startup exit = %d, stderr = %q", code, stderr)
	}
	// The outstanding start commits after APC has canceled attachment.
	if err := os.WriteFile(filepath.Join(dir, "container", "state"), []byte("running"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APC_CLIENT_SCENARIO", "success")
	code, _, stderr = runFixtureClient(t, t.Context(), dir)
	if code != 37 || !strings.Contains(stderr, "leaving it running") || clientLaunchRecords(t, dir) != "" {
		t.Fatalf("next invocation exit = %d, stderr = %q", code, stderr)
	}
	if state := readClientFixture(t, dir, "container/state"); state != "running" {
		t.Fatalf("earlier container state = %q, want running", state)
	}
}

func setupClientProject(t *testing.T, scenario string) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("exercises the Linux Podman subprocess path")
	}
	dir := setupLogsProject(t, nil, "")
	var identity [16]byte
	rand.Read(identity[:])
	owner := fmt.Sprintf("%x", identity)
	writeLifecycleFixture(t, dir, ".apc/state.json", fmt.Sprintf(`{"version":1,"project_id":%q}`, owner))
	launchFile := clientLaunchFile(t, owner)
	t.Setenv("APC_CLIENT_OWNER", owner)
	t.Setenv("APC_CLIENT_LAUNCH_FILE", launchFile)
	for _, path := range []string{launchFile, filepath.Join(filepath.Dir(launchFile), owner+".lock")} {
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		})
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", path+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("APC_CLIENT_SCENARIO", scenario)
	t.Setenv("APC_CLIENT_POD", strings.Repeat("a", 64))
	t.Setenv("APC_CLIENT_INFRA", strings.Repeat("b", 64))
	t.Setenv("APC_CLIENT_ID", strings.Repeat("c", 64))
	t.Setenv("APC_CLIENT_SECOND", strings.Repeat("d", 64))
	const project = `version = 1
[pod]
name = 'log-fixture'
[services.web]
image = 'example/web'
[clients.tool]
image = 'example/tool'
%s
[commands.run-tool]
client = 'tool'
command = ['fixed value']
`
	volume := ""
	if scenario == "bind missing" {
		volume = "volumes = ['./missing:/mount']"
	}
	if err := os.WriteFile(filepath.Join(dir, "project.toml"), []byte(fmt.Sprintf(project, volume)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(clientPodmanFixture), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runFixtureClient(t *testing.T, ctx context.Context, dir string) (int, string, string) {
	t.Helper()
	var stdout bytes.Buffer
	stderr, err := os.Create(filepath.Join(dir, "command-stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	cmd := cli.NewRootCommand("dev")
	cmd.SetArgs([]string{"--config", filepath.Join(dir, "project.toml"), "run-tool", "$HOME; *", "--help", "--", ""})
	cmd.SetIn(strings.NewReader("piped input\n"))
	cmd.SetOut(&stdout)
	cmd.SetErr(stderr)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = cmd.ExecuteContext(ctx)
	return cli.ExitCode(err), stdout.String(), readClientFixture(t, dir, "command-stderr")
}

func cancelClientAtMarker(t *testing.T, dir string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	return ctx
}

func clientLaunchRecords(t *testing.T, dir string) string {
	t.Helper()
	snapshot, err := projectstate.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Recovery["client_launches"]) != 0 {
		t.Fatal("Client command left legacy launch records in the local snapshot")
	}
	data, err := os.ReadFile(clientLaunchFile(t, snapshot.ID))
	if os.IsNotExist(err) || strings.TrimSpace(string(data)) == "{}" {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func clientLaunchFile(t *testing.T, owner string) string {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(account.HomeDir, ".apc-lifecycle", owner+"-client-launches.json")
}

func readClientFixture(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const clientPodmanFixture = `#!/bin/sh
set -eu
cd "$APC_FIXTURE"
scenario=$APC_CLIENT_SCENARIO
pod=$APC_CLIENT_POD
infra=$APC_CLIENT_INFRA
cid=$APC_CLIENT_ID
second=$APC_CLIENT_SECOND
owner=$APC_CLIENT_OWNER
service_id=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
base=log-fixture-tool
note() { printf '%s\n' "$1" >> calls; }
bad() { printf 'unexpected fixture invocation: %s\n' "$*" >&2; exit 92; }
inspect() {
    d=$1
    state=$(cat "$d/state")
    started=0001-01-01T00:00:00Z finished=0001-01-01T00:00:00Z
    status=37
    [ "$state" != running ] && [ "$state" != exited ] || started=2026-01-01T00:00:01Z
    [ "$state" != exited ] || finished=2026-01-01T00:00:02Z
    case "$scenario" in
        'cleanup fails after zero') status=0 ;;
        'workload exits 125') status=125 ;;
    esac
    printf '{"Id":"%s","Name":"%s","Pod":"%s","Config":{"Labels":{"managed_by":"apc","apc.project_id":"%s","apc.role":"client","apc.name":"tool","apc.invocation":"%s"}},"State":{"Status":"%s","StartedAt":"%s","FinishedAt":"%s","ExitCode":%s}}\n' \
        "$(cat "$d/id")" "$(cat "$d/name")" "$(cat "$d/pod")" "$owner" "$(cat "$d/token")" "$state" "$started" "$finished" "$status"
}
find_by() {
    field=$1
    value=$2
    for d in container next incumbent infra service; do
        if [ -f "$d/$field" ] && [ "$(cat "$d/$field")" = "$value" ]; then
            printf '%s\n' "$d"
            return
        fi
    done
    return 1
}
write_container() {
    mkdir "$1"
    printf %s "$2" > "$1/id"
    printf %s "$3" > "$1/name"
    printf %s "$4" > "$1/token"
    printf %s "$5" > "$1/pod"
    printf created > "$1/state"
}
case "$*" in
    'pod inspect -- log-fixture'|"pod inspect -- $pod")
        [ "$scenario" != 'missing pod' ] && [ ! -e removed-pod ] || exit 125
        if [ "$4" = "$pod" ]; then
            note exact-pod
            if [ "$scenario" = late-client ]; then printf running > container/state; fi
            if [ "$scenario" = late-launch-record ]; then
                printf '{"11111111111111111111111111111111":{"backend":"%s","pod_id":"%s","name":"log-fixture-tool","client":"tool"}}' "$cid" "$pod" > "$APC_CLIENT_LAUNCH_FILE"
            fi
            if [ "$scenario" = replaced-final ]; then pod=$second; fi
        fi
        state=running
        if [ "$scenario" = stopped ] || { [ "$scenario" = 'pod stopped before create' ] && [ -e checked-image ]; }; then
            state=exited
        fi
        if [ "$scenario" = 'pod replaced before create' ] && [ -e checked-image ]; then pod=$second; fi
        [ "$scenario" != unowned ] || owner=invalid
        [ ! -f infra/state ] || state=$(cat infra/state)
        if [ "$scenario" = missing-infra ]; then infra=$second; fi
        printf '{"Id":"%s","Name":"log-fixture","InfraContainerID":"%s","Labels":{"managed_by":"apc","apc.project_id":"%s"},"Containers":[{"Id":"%s","State":"%s"}' "$pod" "$infra" "$owner" "$infra" "$state"
        for d in container next service; do
            [ ! -f "$d/id" ] || printf ',{"Id":"%s"}' "$(cat "$d/id")"
        done
        printf ']}\n'
        exit 0 ;;
    'pod exists -- log-fixture'|"pod exists -- $pod") exit 1 ;;
    "pod restart -- $pod")
        note pod-restart
        [ -f infra/state ] && [ -f service/state ] || bad "$@"
        printf running > infra/state
        if [ "$scenario" = partial-restart ]; then exit 125; fi
        printf running > service/state
        printf '%s\n' "$pod"
        exit 0 ;;
    "pod rm --force -- $pod")
        note pod-rm
        rm -rf service
        if [ "$scenario" = partial-remove ]; then exit 125; fi
        rm -rf container infra
        touch removed-pod
        printf '%s\n' "$pod"
        exit 0 ;;
    'info --format json')
        printf '%s\n' '{"host":{"hostname":"fixture","serviceIsRemote":false,"security":{"rootless":true}},"store":{"graphRoot":"/graph","runRoot":"/run"}}'
        exit 0 ;;
    'image exists -- example/tool')
        note image
        touch checked-image
        if [ "$scenario" = 'missing image' ]; then exit 1; fi
        exit 0 ;;
    'pull --policy=missing -- example/tool')
        note pull
        [ "$scenario" = 'missing image' ] || bad "$@"
        grep -Fqx 'Pulling example/tool…' command-stderr || bad 'missing announcement at pull start'
        exit 0 ;;
esac
case "$1:$2" in
    container:inspect|container:exists)
        d=$(find_by id "$4" || find_by name "$4") || {
            [ "$2" != exists ] || exit 1
            exit 125
        }
        if [ "$2" = inspect ]; then
            case "$d" in
                infra) printf '{"Id":"%s","Name":"log-fixture-infra","Pod":"%s","State":{"Status":"%s"}}\n' "$infra" "$pod" "$(cat infra/state)" ;;
                service)
                    role=service
                    if [ "$scenario" = unknown-member ]; then role=alien; fi
                    printf '{"Id":"%s","Name":"log-fixture-legacy","Pod":"%s","Config":{"Labels":{"managed_by":"apc","apc.project_id":"%s","apc.role":"%s","apc.name":"legacy"}},"State":{"Status":"%s"}}\n' "$service_id" "$pod" "$owner" "$role" "$(cat service/state)" ;;
                *) inspect "$d" ;;
            esac
        fi
        exit 0 ;;
    container:ls)
        case "$7" in
            label=apc.invocation=*) d=$(find_by token "${7#label=apc.invocation=}") || exit 0 ;;
            id=^*\$) id=${7#id=^}; d=$(find_by id "${id%\$}") || exit 0 ;;
            *) bad "$@" ;;
        esac
        cat "$d/id"; printf '\n'
        exit 0 ;;
esac
if [ "$1" = create ]; then
    note create
    shift
    name= token= interactive=
    while [ "$1" != -- ]; do
        case "$1" in
            --pull=never) ;;
            --name) name=$2; shift ;;
            --pod) [ "$2" = "$pod" ] || bad pod "$2"; shift ;;
            --interactive) interactive=yes ;;
            --label) case "$2" in apc.invocation=*) token=${2#apc.invocation=} ;; esac; shift ;;
            *) bad "$@" ;;
        esac
        shift
    done
    [ "$interactive" = yes ] && [ "$#" = 7 ] && [ "$2:$3:$4:$5:$6:$7" = 'example/tool:fixed value:$HOME; *:--help:--:' ] || bad "$@"
    [ "${#token}" = 32 ] && grep -q "$token" "$APC_CLIENT_LAUNCH_FILE" || bad 'launch was not persisted'
    [ ! -f late/token ] || [ "$token" != "$(cat late/token)" ] || bad 'launch token was reused'
    [ "$name" = "$base" ] || [ "$name" = "$base-2" ] || bad name "$name"
    if { [ "$scenario" = conflict ] || [ "$scenario" = 'unrelated create failure' ]; } && [ ! -d incumbent ]; then
        write_container incumbent "$second" "$base" none "$pod"
        if [ "$scenario" = conflict ]; then
            printf 'Error: creating container storage: the container name "%s" is already in use by %s.\n' "$base" "$second" >&2
        else
            printf 'Error: example/tool: image not known\n' >&2
        fi
        exit 125
    fi
    d=container
    if [ -d "$d" ]; then d=next; cid=$second; fi
    if [ "$scenario" = 'mismatched pod' ]; then pod=$second; fi
    if [ "$scenario" = 'delayed create' ]; then
        write_container late "$cid" "$name" "$token" "$pod"
        touch ready
        exec sleep 30
    fi
    write_container "$d" "$cid" "$name" "$token" "$pod"
    [ "$scenario" != 'lost response' ] || exit 125
    printf '%s\n' "$cid"
    exit 0
fi
if [ "$1:$2" = --remote=false:container ]; then
    op=$3 id=${5#id=^}
    id=${id%\$}
    [ "$4:$5" = "--filter:id=^$id\$" ] || bad "$@"
    d=$(find_by id "$id") || bad expected "$id"
    [ "$d" != incumbent ] || bad "incumbent mutation"
    note "$op"
    case "$op" in
        start)
            [ "$6:$7:$8" = '--attach:--interactive:--sig-proxy=true' ] || bad "$@"
            grep -q "$id" "$APC_CLIENT_LAUNCH_FILE" || bad 'start was not persisted'
            if [ "$scenario" = 'no exact match' ]; then
                rm -r -- "$d"
                write_container incumbent "$second" "$id" none "$pod"
                exit 0
            fi
            if [ "$scenario" = 'cancel attached start' ] || [ "$scenario" = 'uncertain start' ]; then
                touch ready
                exec sleep 30
            fi
            [ "$scenario" != 'startup fails' ] || exit 125
            IFS= read -r line
            printf 'out:%s\n' "$line"
            printf 'err:child\n' >&2
            printf exited > "$d/state"
            [ "$scenario" != 'cleanup fails after zero' ] || exit 0
            [ "$scenario" != 'workload exits 125' ] || exit 125
            exit 37 ;;
        rm)
            [ "$6:$7:$8" = '--force:--time:1' ] || bad "$@"
            case "$scenario" in 'cleanup fails'*|'uncertain start') exit 125 ;; esac
            rm -r -- "$d"
            printf '%s\n' "$id"
            exit 0 ;;
    esac
fi
bad "$@"
`
