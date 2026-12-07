#!/usr/bin/env bash
# Run only against a fresh local rootless Podman store.
set -Eeuo pipefail

if (( $# < 2 )) || [[ ! -x $1 ]]; then
    echo "Usage: $0 /path/to/static-busybox PODMAN [GLOBAL_OPTIONS ...]" >&2
    exit 2
fi
busybox=$1
shift
backend=$(mktemp -d)
backend=$(cd -- "$backend" && pwd -P)
printf 'Disposable backend: %s\n' "$backend"

on_exit() {
    local status=$?
    if (( status != 0 )); then
        printf 'Probe exited with status %s. Backend and logs retained at %s\n' "$status" "$backend" >&2
    fi
}
trap on_exit EXIT
trap 'printf "Failed on line %s\n" "$LINENO" >&2' ERR

podman_cmd=("$@" --remote=false --root "$backend/store" --runroot "$backend/run"
    --tmpdir "$backend/tmp" --storage-driver=vfs --events-backend=file)
cli_timeout=(timeout --foreground --kill-after=2s 12s)
pod_flags=(--network=none --share-parent=false)
container_flags=(--pull=never)
if [[ ${APC_PROBE_SANDBOX:-0} == 1 ]]; then
    mkdir "$backend/empty"
    pod_flags+=(--share=ipc,net --uts=host
        -v "$backend/empty:/proc:ro" -v /dev/pts:/dev/pts
        -v "$backend/empty:/sys/fs/cgroup:ro")
    container_flags+=(--uts=host)
fi

podman() {
    "${cli_timeout[@]}" "${podman_cmd[@]}" "$@"
}

expect() {
    local expected_status=$1 status=0
    shift
    printf '+'
    printf ' %q' "$@"
    printf '\n'
    "$@" >"$backend/stdout" 2>"$backend/stderr" || status=$?
    cat "$backend/stdout"
    cat "$backend/stderr" >&2
    printf 'Exit %s\n' "$status"
    [[ $status == "$expected_status" ]]
}

info=$(podman info --format json)
jq -e --arg backend "$backend" '
    .host.serviceIsRemote == false and .host.security.rootless == true and
    .store.graphRoot == ($backend + "/store") and .store.runRoot == ($backend + "/run")
' <<< "$info" >/dev/null
podman version
jq '{rootless: .host.security.rootless, kernel: .host.kernel,
    distribution: .host.distribution, runtime: .host.ociRuntime.version,
    conmon: .host.conmon.version, network: .host.networkBackend,
    events: .host.eventLogger, store: .store.graphDriverName}' <<< "$info"

mkdir "$backend/rootfs"
cp "$busybox" "$backend/rootfs/busybox"
tar --owner=0 --group=0 -cf "$backend/rootfs.tar" -C "$backend/rootfs" busybox
image=localhost/apc-client-probe
podman import --quiet "$backend/rootfs.tar" "$image"
pod=$(podman pod create --name apc-client-probe "${pod_flags[@]}")
podman pod start "$pod"
[[ $(podman pod inspect --format '{{.State}}' "$pod") == Running ]]

project=0123456789abcdef0123456789abcdef
client_flags=("${container_flags[@]}" --pod "$pod" --interactive
    --label managed_by=apc --label "apc.project_id=$project"
    --label apc.role=client --label apc.name=probe)

inspect_client() {
    local id=$1 name=$2
    [[ $id =~ ^[0-9a-f]{64}$ ]]
    podman container inspect "$id" | jq -e --arg id "$id" --arg name "$name" \
        --arg pod "$pod" --arg project "$project" '
        .[0] | select(.Id == $id and .Name == $name and .Pod == $pod and
        .Config.Labels.managed_by == "apc" and .Config.Labels["apc.project_id"] == $project and
        .Config.Labels["apc.role"] == "client" and .Config.Labels["apc.name"] == "probe") |
        {Id, State: (.State | {Status, Running, StartedAt, FinishedAt, ExitCode, Error})}'
}

check_container_absent() {
    local id=$1
    expect 0 podman container ls --all --quiet --no-trunc --filter "id=^${id}$"
    [[ ! -s $backend/stdout ]]
}

cleanup_client() {
    local id=$1 name=$2
    inspect_client "$id" "$name" >/dev/null
    # Podman bounds the stop grace period. The independent CLI deadline also bounds the call.
    expect 0 podman container rm --force --time 1 --filter "id=^${id}$"
    [[ $(cat "$backend/stdout") == "$id" ]]
    check_container_absent "$id"
}

check_failed_launch_state() {
    local before=$1 after=$2
    jq -e --slurpfile before "$before" '
        .State | .Running == false and .StartedAt == $before[0].State.StartedAt
    ' "$after" >/dev/null
}

echo '=== Occupied candidate outside the project pod ==='
occupied=apc-client-occupied
expect 1 podman container exists "$occupied"
incumbent=$(podman create "${container_flags[@]}" --network=none --name "$occupied" "$image" /busybox true)
for operation in create run; do
    expect 125 podman "$operation" "${client_flags[@]}" --name "$occupied" \
        --cidfile "$backend/conflict.cid" "$image" /busybox true
    [[ ! -s $backend/stdout && ! -e $backend/conflict.cid ]]
    [[ $(cat "$backend/stderr") == *"container name \"$occupied\" is already in use"*"$incumbent"* ]]
done
expect 0 podman container exists "$occupied"
[[ $(podman container inspect --format '{{.Id}}' "$occupied") == "$incumbent" ]]

echo '=== Missing image, distinct from a name conflict ==='
expect 125 podman create "${client_flags[@]}" --name apc-client-missing \
    --cidfile "$backend/missing.cid" localhost/apc-absent /busybox true
[[ ! -s $backend/stdout && ! -e $backend/missing.cid ]]
expect 1 podman container exists apc-client-missing
expect 125 podman create "${client_flags[@]}" --name "$occupied" localhost/apc-absent /busybox true
[[ $(cat "$backend/stderr") == *'image not known'* ]]
expect 0 podman container exists "$occupied"

echo '=== Create result without a usable ID from stdout or the CID file ==='
# An existing CID file causes a late failure in local 4.3.1 create.
printf 'sentinel\n' >"$backend/existing.cid"
name=apc-client-late-failure
expect 125 podman create "${client_flags[@]}" --name "$name" \
    --cidfile "$backend/existing.cid" "$image" /busybox true
[[ ! -s $backend/stdout && $(cat "$backend/existing.cid") == sentinel ]]
expect 0 podman container exists "$name"
# The private probe store and controlled writer let the experiment observe the hidden result.
# A name lookup would not establish invocation ownership in a shared store.
late_id=$(podman container inspect --format '{{.Id}}' "$name")
inspect_client "$late_id" "$name" | tee "$backend/late-failure.json"
jq -e '.State | .Status == "created" and .Running == false' "$backend/late-failure.json" >/dev/null

echo '=== Split create and attached start with piped input ==='
name=apc-client-pipe
id=$(podman create "${client_flags[@]}" --name "$name" --cidfile "$backend/pipe.cid" "$image" \
    /busybox sh -c 'test ! -t 0 && test ! -t 1 && test ! -t 2 || exit 99
    IFS= read -r line && printf "stdout:%s\n" "$line" && printf "stderr:%s\n" "$line" >&2
    exit 37')
[[ $(cat "$backend/pipe.cid") == "$id" ]]
inspect_client "$id" "$name" | tee "$backend/created.json"
jq -e '.State | .Status == "created" and .Running == false' "$backend/created.json" >/dev/null
expect 37 podman start --attach --interactive --filter "id=^${id}$" < <(printf 'piped input\n')
[[ $(cat "$backend/stdout") == 'stdout:piped input' ]]
[[ $(cat "$backend/stderr") == 'stderr:piped input' ]]
inspect_client "$id" "$name" | tee "$backend/exited.json"
jq -e --slurpfile created "$backend/created.json" '
    .State | .Status == "exited" and .Running == false and .ExitCode == 37 and
    .StartedAt != $created[0].State.StartedAt and .FinishedAt != $created[0].State.FinishedAt
' "$backend/exited.json" >/dev/null
podman events --stream=false --filter "container=$id" --format '{{.Status}}' | tee "$backend/events"
grep -qx start "$backend/events"
grep -qx died "$backend/events"
cleanup_client "$id" "$name"

echo '=== Attached start fails before the workload executes ==='
name=apc-client-invalid-command
id=$(podman create "${client_flags[@]}" --name "$name" "$image" /busybox-does-not-exist)
unstarted_state=$backend/invalid-before.json
inspect_client "$id" "$name" >"$unstarted_state"
expect 125 podman start --attach --interactive "$id" </dev/null
inspect_client "$id" "$name" | tee "$backend/invalid-after.json"
check_failed_launch_state "$unstarted_state" "$backend/invalid-after.json"
cleanup_client "$id" "$name"

echo '=== Attached run fails after publishing the CID ==='
name=apc-client-run-invalid
expect 127 podman run "${client_flags[@]}" --name "$name" --cidfile "$backend/invalid.cid" \
    "$image" /busybox-does-not-exist </dev/null
[[ ! -s $backend/stdout ]]
id=$(cat "$backend/invalid.cid")
inspect_client "$id" "$name" | tee "$backend/run-invalid.json"
check_failed_launch_state "$unstarted_state" "$backend/run-invalid.json"
cleanup_client "$id" "$name"

echo '=== Attached run with automatic removal ==='
name=apc-client-auto-rm
expect 19 podman run "${client_flags[@]}" --rm --name "$name" --cidfile "$backend/auto.cid" \
    "$image" /busybox sh -c 'printf "auto removal\n"; exit 19' </dev/null
[[ $(cat "$backend/stdout") == 'auto removal' ]]
auto_id=$(cat "$backend/auto.cid")
[[ $auto_id =~ ^[0-9a-f]{64}$ ]]
check_container_absent "$auto_id"

echo '=== Attached terminal, immediate exit, and merged streams ==='
name=apc-client-terminal
id=$(podman create "${client_flags[@]}" --tty --name "$name" "$image" \
    /busybox sh -c 'test -t 0 && test -t 1 && test -t 2 || exit 99
    IFS= read -r line || exit 98
    printf "terminal stdout:%s\n" "$line"
    printf "terminal stderr\n" >&2
    exit 23')
printf -v terminal_command '%q ' "${podman_cmd[@]}" start --attach --interactive "$id"
expect 23 env SHELL=/bin/bash "${cli_timeout[@]}" \
    script --quiet --flush --return --command "$terminal_command" /dev/null < <(printf 'tty input\n')
grep -aq 'terminal stdout:tty input' "$backend/stdout"
grep -aq 'terminal stderr' "$backend/stdout"
[[ ! -s $backend/stderr ]]
inspect_client "$id" "$name"
cleanup_client "$id" "$name"

for signal in TERM KILL; do
    printf '=== Attached run, %s to the Podman process ===\n' "$signal"
    name=apc-client-${signal,,}
    cidfile=$backend/${signal,,}.cid
    # Give the workload time to publish running state, and a finite lifetime if the probe fails.
    "${podman_cmd[@]}" run "${client_flags[@]}" --name "$name" --cidfile "$cidfile" "$image" \
        /busybox sh -c 'trap "exit 42" TERM; printf "ready\n"
        for i in $(/busybox seq 1 30); do /busybox sleep 1; done' \
        </dev/null >"$backend/run.stdout" 2>"$backend/run.stderr" &
    attach_pid=$!
    for ((attempt=0; attempt<100; attempt++)); do
        if [[ -s $cidfile ]] && grep -qx ready "$backend/run.stdout"; then
            id=$(cat "$cidfile")
            break
        fi
        sleep 0.05
    done
    [[ $attempt -lt 100 ]]
    inspect_client "$id" "$name" | tee "$backend/running.json"
    jq -e '.State | .Status == "running" and .Running == true' "$backend/running.json" >/dev/null
    # Signal the process APC would spawn, not its rootless re-exec child.
    kill "-$signal" "$attach_pid"
    for ((attempt=0; attempt<100; attempt++)); do
        kill -0 "$attach_pid" 2>/dev/null || break
        sleep 0.05
    done
    [[ $attempt -lt 100 ]]
    status=0
    wait "$attach_pid" || status=$?
    printf 'Attach exit %s\n' "$status"
    cat "$backend/run.stdout" "$backend/run.stderr"
    [[ $(cat "$cidfile") == "$id" ]]
    inspect_client "$id" "$name" | tee "$backend/after-signal.json"
    case $signal in
        TERM) [[ $status == 0 ]] ;;
        KILL) [[ $status == 137 ]] ;;
    esac
    jq -e '.State | .Running == true' "$backend/after-signal.json" >/dev/null
    cleanup_client "$id" "$name"
    # A missing ID and a new container using that ID as its literal name.
    replacement=$(podman create "${client_flags[@]}" --name "$id" "$image" /busybox true)
    replacement_before=$(inspect_client "$replacement" "$id")
    expect 0 podman container rm --force --time 1 --filter "id=^${id}$"
    [[ ! -s $backend/stdout ]]
    expect 0 podman start --attach --interactive --filter "id=^${id}$" </dev/null
    [[ ! -s $backend/stdout ]]
    [[ $(inspect_client "$replacement" "$id") == "$replacement_before" ]]
done

# Delete only resources from the checked private store. The known untouched
# incumbent lives outside the pod, and the controlled late failure lives inside it.
podman container rm --filter "id=^${incumbent}$"
podman pod rm --force --time 1 "$pod"
remaining_images=$(podman image ls --quiet --no-trunc | sort -u)
while IFS= read -r id; do
    [[ -z $id ]] || podman image rm "$id" >/dev/null
done <<< "$remaining_images"
rm -rf -- "$backend"
echo 'Podman Client probe passed.'
