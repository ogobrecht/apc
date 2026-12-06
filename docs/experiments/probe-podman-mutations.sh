#!/usr/bin/env bash
# Runs Podman mutations only in storage allocated for this probe.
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
trap 'printf "Probe failed on line %s. Backend retained at %s\n" "$LINENO" "$backend" >&2' ERR
podman_cmd=("$@" --remote=false --root "$backend/store" --runroot "$backend/run"
    --tmpdir "$backend/tmp" --storage-driver=vfs)
pod_flags=(--network=none --share-parent=false)
container_flags=(--pull=never --stop-timeout=1 --stop-signal=KILL)
if [[ ${APC_PROBE_SANDBOX:-0} == 1 ]]; then
    mkdir "$backend/empty"
    pod_flags+=(--share=ipc,net --uts=host
        -v "$backend/empty:/proc:ro" -v "$backend/empty:/dev/pts:ro"
        -v "$backend/empty:/sys/fs/cgroup:ro")
    container_flags+=(--uts=host)
fi

p() {
    "${podman_cmd[@]}" "$@"
}

expect() {
    local expected=$1 status=0
    shift
    printf '+ podman'
    printf ' %q' "$@"
    printf '\n'
    p "$@" >"$backend/stdout" 2>"$backend/stderr" || status=$?
    cat "$backend/stdout" "$backend/stderr"
    printf 'Exit %s\n' "$status"
    if [[ $expected == failure ]]; then
        [[ $status != 0 ]]
    else
        [[ $status == "$expected" ]]
    fi
}

info=$(p info --format json)
jq -e --arg backend "$backend" '
    .host.serviceIsRemote == false and .host.security.rootless == true and
    .store.graphRoot == ($backend + "/store") and .store.runRoot == ($backend + "/run")
' <<< "$info" >/dev/null
p version
jq '{rootless: .host.security.rootless, kernel: .host.kernel,
    distribution: .host.distribution, runtime: .host.ociRuntime.version,
    network: .host.networkBackend, store: .store.graphDriverName}' <<< "$info"
mkdir "$backend/rootfs"
cp "$busybox" "$backend/rootfs/busybox"
tar --owner=0 --group=0 -cf "$backend/rootfs.tar" -C "$backend/rootfs" busybox
image=localhost/apc-mutation-probe
p import --quiet --change 'CMD ["/busybox", "sleep", "300"]' "$backend/rootfs.tar" "$image"

project_id=0123456789abcdef0123456789abcdef
ownership=(--label managed_by=apc --label "apc.project_id=$project_id")
create_pod() {
    local name=$1
    p pod create --name "$name" "${pod_flags[@]}" "${ownership[@]}"
}
create_container() {
    local name=$1
    shift
    p create "${container_flags[@]}" --name "$name" "$@" "$image"
}
create_service() {
    create_container "$1" --pod "$2" "${ownership[@]}" --label apc.role=service --label apc.name=service
}
container_field() {
    p container inspect --format "{{.$2}}" "$1"
}
verify_service() {
    p container inspect "$1" | jq -er --arg name "$1" --arg pod "$2" --arg project "$project_id" '
        .[0] | select(.Name == $name and .Pod == $pod and
        .Config.Labels.managed_by == "apc" and .Config.Labels["apc.project_id"] == $project and
        .Config.Labels["apc.role"] == "service" and .Config.Labels["apc.name"] == "service") |
        .Id | select(test("^[0-9a-f]{64}$"))'
}
preflight_pod() {
    # Verify the original pod ID, infra membership, and exactly the expected member IDs.
    local id=$1
    shift
    p pod inspect "$id" | jq -e --arg id "$id" --arg project "$project_id" --args '
        .Id == $id and (.Id | test("^[0-9a-f]{64}$")) and
        .Labels.managed_by == "apc" and .Labels["apc.project_id"] == $project and
        (([.InfraContainerID] + $ARGS.positional | sort) == ([.Containers[].Id] | sort))
    ' "$@" >/dev/null
}

echo '=== Verified service ID ==='
pod=$(create_pod apc-services)
create_service apc-service "$pod" >/dev/null
service=$(verify_service apc-service "$pod")
preflight_pod "$pod" "$service"
expect 0 container start "$service"
[[ $(container_field "$service" State.Status) == running ]]
expect 0 container stop --time 1 "$service"
[[ $(container_field "$service" State.Status) == exited ]]
expect 0 container restart --time 1 "$service"
before=$(container_field "$service" State.StartedAt)
expect 0 container restart --time 1 "$service"
[[ $(container_field "$service" State.Status) == running ]]
[[ $(container_field "$service" State.StartedAt) != "$before" ]]
expect failure container rm "$service"
[[ $(container_field "$service" State.Status) == running ]]
expect 0 container rm --force --time 1 "$service"
expect 1 container exists "$service"
create_service apc-service "$pod" >/dev/null
stopped_service=$(verify_service apc-service "$pod")
expect 0 container rm "$stopped_service"
expect 1 container exists "$stopped_service"

echo '=== Exact ID filters for an existing service ==='
create_service apc-service "$pod" >/dev/null
filtered_service=$(verify_service apc-service "$pod")
filter="id=^${filtered_service}$"
expect 0 container start --filter "$filter"
[[ $(container_field "$filtered_service" State.Status) == running ]]
before=$(container_field "$filtered_service" State.StartedAt)
expect 0 container restart --time 1 --filter "$filter"
[[ $(container_field "$filtered_service" State.Status) == running ]]
[[ $(container_field "$filtered_service" State.StartedAt) != "$before" ]]
expect 0 container stop --time 1 --filter "$filter"
[[ $(container_field "$filtered_service" State.Status) == exited ]]
expect 0 container start --filter "$filter"
expect 0 container rm --force --time 1 --filter "$filter"
expect 1 container exists "$filtered_service"

echo '=== Vanished service ID and ordinary name reuse ==='
for action in start stop restart; do
    expect 125 container "$action" "$service"
done
expect 1 container rm "$service"
expect 0 container rm --force "$service"
[[ ! -s $backend/stdout ]]
replacement=$(create_container apc-service --pod "$pod")
[[ $replacement != "$service" ]]
replacement_state=$(container_field "$replacement" State.Status)
for action in start stop restart; do
    expect 125 container "$action" "$service"
done
expect 1 container rm "$service"
expect 0 container rm --force "$service"
[[ ! -s $backend/stdout ]]
[[ $(container_field apc-service ID) == "$replacement" ]]
[[ $(container_field "$replacement" State.Status) == "$replacement_state" ]]

echo '=== Service ID reused as a literal container name ==='
alias=$(create_container "$service" --pod "$pod")
[[ $alias != "$service" ]]
filter="id=^${service}$"
alias_state=$(container_field "$alias" State.Status)
for action in start restart rm; do
    expect 0 container "$action" --filter "$filter"
    [[ ! -s $backend/stdout ]]
    [[ $(container_field "$alias" State.Status) == "$alias_state" ]]
done
expect 0 container start "$service"
[[ $(container_field "$alias" State.Status) == running ]]
expect 0 container stop --filter "$filter"
[[ ! -s $backend/stdout ]]
[[ $(container_field "$alias" State.Status) == running ]]
expect 0 container rm --force --filter "$filter"
[[ ! -s $backend/stdout ]]
[[ $(container_field "$alias" State.Status) == running ]]
expect 0 container stop --time 1 "$service"
[[ $(container_field "$alias" State.Status) == exited ]]
expect 0 container restart --time 1 "$service"
[[ $(container_field "$alias" State.Status) == running ]]
expect 0 container rm --force --time 1 "$service"
expect 1 container exists "$alias"

echo '=== Verified pod ID, disappearance, and name reuse ==='
pod=$(create_pod apc-whole)
service=$(create_service apc-whole-service "$pod")
preflight_pod "$pod" "$service"
expect 0 pod restart "$pod"
[[ $(container_field "$service" State.Status) == running ]]
expect 0 pod rm --force --time 1 "$pod"
expect 1 pod exists "$pod"
expect 1 container exists "$service"
expect failure pod restart "$pod"
expect 1 pod rm "$pod"
expect 0 pod rm --force "$pod"
[[ ! -s $backend/stdout ]]
replacement=$(create_pod apc-whole)
[[ $replacement != "$pod" ]]
expect failure pod restart "$pod"
expect 1 pod rm "$pod"
expect 0 pod rm --force "$pod"
[[ ! -s $backend/stdout ]]
[[ $(p pod inspect --format '{{.Id}}' apc-whole) == "$replacement" ]]
[[ $(p pod inspect --format '{{.State}}' "$replacement") == Created ]]

echo '=== Pod ID reused as a literal pod name ==='
alias=$(create_pod "$pod")
service=$(create_service apc-alias-service "$alias")
[[ $alias != "$pod" ]]
expect 0 pod restart "$pod"
[[ $(container_field "$service" State.Status) == running ]]
expect 0 pod rm --force --time 1 "$pod"
expect 1 pod exists "$alias"
expect 1 container exists "$service"

echo '=== Unrecognized member added after final preflight ==='
for action in restart rm; do
    pod=$(create_pod "apc-late-member-$action")
    service=$(create_service "apc-late-member-$action-service" "$pod")
    preflight_pod "$pod" "$service"
    late=$(create_container "apc-late-member-$action-direct" --pod "$pod")
    if [[ $action == restart ]]; then
        expect 0 pod restart "$pod"
        [[ $(container_field "$late" State.Status) == running ]]
    else
        expect 0 pod rm "$pod"
        expect 1 pod exists "$pod"
        expect 1 container exists "$late"
    fi
done

echo '=== Existing Client starts after final preflight ==='
for action in restart rm; do
    pod=$(create_pod "apc-late-client-$action")
    service=$(create_service "apc-late-client-$action-service" "$pod")
    client=$(create_container "apc-late-client-$action-client" --pod "$pod" "${ownership[@]}"         --label apc.role=client --label apc.name=client)
    preflight_pod "$pod" "$service" "$client"
    [[ $(container_field "$client" State.Running) == false ]]
    expect 0 container start "$client"
    [[ $(container_field "$client" State.Status) == running ]]
    before=$(container_field "$client" State.StartedAt)
    if [[ $action == restart ]]; then
        expect 0 pod restart "$pod"
        [[ $(container_field "$client" State.Status) == running ]]
        [[ $(container_field "$client" State.StartedAt) != "$before" ]]
    else
        expect 125 pod rm "$pod"
        [[ $(container_field "$client" State.Status) == running ]]
        [[ $(container_field "$client" State.StartedAt) == "$before" ]]
        preflight_pod "$pod" "$client"
        expect 1 container exists "$service"
        expect 0 pod rm --force --time 1 "$pod"
        expect 1 pod exists "$pod"
        expect 1 container exists "$client"
    fi
done

# Remove only resources in the probe's private store.
remaining=$(p pod ls --quiet --no-trunc)
while IFS= read -r id; do
    [[ -z $id ]] || p pod rm --force --time 1 "$id" >/dev/null
done <<< "$remaining"
remaining=$(p image ls --quiet --no-trunc | sort -u)
while IFS= read -r id; do
    [[ -z $id ]] || p image rm "$id" >/dev/null
done <<< "$remaining"
rm -rf -- "$backend"
echo 'Podman mutation probe passed.'
