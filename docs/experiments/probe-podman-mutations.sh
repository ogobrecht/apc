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

run_podman() {
    "${podman_cmd[@]}" "$@"
}

expect() {
    local expected=$1 status=0
    shift
    printf '+ podman'
    printf ' %q' "$@"
    printf '\n'
    run_podman "$@" >"$backend/stdout" 2>"$backend/stderr" || status=$?
    cat "$backend/stdout" "$backend/stderr"
    printf 'Exit %s\n' "$status"
    if [[ $expected == failure ]]; then
        [[ $status != 0 ]]
    else
        [[ $status == "$expected" ]]
    fi
}

info=$(run_podman info --format json)
jq -e --arg backend "$backend" '
    .host.serviceIsRemote == false and .host.security.rootless == true and
    .store.graphRoot == ($backend + "/store") and .store.runRoot == ($backend + "/run")
' <<< "$info" >/dev/null
run_podman version
jq '{rootless: .host.security.rootless, kernel: .host.kernel,
    distribution: .host.distribution, runtime: .host.ociRuntime.version,
    network: .host.networkBackend, store: .store.graphDriverName}' <<< "$info"
mkdir "$backend/rootfs"
cp "$busybox" "$backend/rootfs/busybox"
tar --owner=0 --group=0 -cf "$backend/rootfs.tar" -C "$backend/rootfs" busybox
image=localhost/apc-mutation-probe
run_podman import --quiet --change 'CMD ["/busybox", "sleep", "300"]' "$backend/rootfs.tar" "$image"

project_id=0123456789abcdef0123456789abcdef
ownership=(--label managed_by=apc --label "apc.project_id=$project_id")
create_pod() {
    local name=$1
    run_podman pod create --name "$name" "${pod_flags[@]}" "${ownership[@]}"
}
create_container() {
    local name=$1
    shift
    run_podman create "${container_flags[@]}" --name "$name" "$@" "$image"
}
create_service() {
    local name=$1 pod_id=$2
    create_container "$name" --pod "$pod_id" "${ownership[@]}" \
        --label apc.role=service --label apc.name=service
}
container_field() {
    local container=$1 field=$2
    run_podman container inspect --format "{{.$field}}" "$container"
}
verify_service() {
    local name=$1 pod_id=$2
    run_podman container inspect "$name" | jq -er --arg name "$name" --arg pod "$pod_id" --arg project "$project_id" '
        .[0] | select(.Name == $name and .Pod == $pod and
        .Config.Labels.managed_by == "apc" and .Config.Labels["apc.project_id"] == $project and
        .Config.Labels["apc.role"] == "service" and .Config.Labels["apc.name"] == "service") |
        .Id | select(test("^[0-9a-f]{64}$"))'
}
preflight_pod() {
    # Verify the original pod ID, infra membership, and exactly the expected member IDs.
    local id=$1
    shift
    run_podman pod inspect "$id" | jq -e --arg id "$id" --arg project "$project_id" --args '
        .Id == $id and (.Id | test("^[0-9a-f]{64}$")) and
        .Labels.managed_by == "apc" and .Labels["apc.project_id"] == $project and
        (([.InfraContainerID] + $ARGS.positional | sort) == ([.Containers[].Id] | sort))
    ' "$@" >/dev/null
}

check_missing_service() {
    local service_id=$1 action
    for action in start stop restart; do
        expect 125 container "$action" "$service_id"
    done
    expect 1 container rm "$service_id"
    expect 0 container rm --force "$service_id"
    [[ ! -s $backend/stdout ]]
}

check_missing_pod() {
    local pod_id=$1
    expect failure pod restart "$pod_id"
    expect 1 pod rm "$pod_id"
    expect 0 pod rm --force "$pod_id"
    [[ ! -s $backend/stdout ]]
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
check_missing_service "$service"
replacement=$(create_container apc-service --pod "$pod")
[[ $replacement != "$service" ]]
replacement_state=$(container_field "$replacement" State.Status)
check_missing_service "$service"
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
check_missing_pod "$pod"
replacement=$(create_pod apc-whole)
[[ $replacement != "$pod" ]]
check_missing_pod "$pod"
[[ $(run_podman pod inspect --format '{{.Id}}' apc-whole) == "$replacement" ]]
[[ $(run_podman pod inspect --format '{{.State}}' "$replacement") == Created ]]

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
    client=$(create_container "apc-late-client-$action-client" --pod "$pod" "${ownership[@]}" \
        --label apc.role=client --label apc.name=client)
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
remaining=$(run_podman pod ls --quiet --no-trunc)
while IFS= read -r id; do
    [[ -z $id ]] || run_podman pod rm --force --time 1 "$id" >/dev/null
done <<< "$remaining"
remaining=$(run_podman image ls --quiet --no-trunc | sort -u)
while IFS= read -r id; do
    [[ -z $id ]] || run_podman image rm "$id" >/dev/null
done <<< "$remaining"
rm -rf -- "$backend"
echo 'Podman mutation probe passed.'
