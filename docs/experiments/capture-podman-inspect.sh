#!/usr/bin/env bash
# Run only against an empty, disposable backend. Created objects are left there.
set -euo pipefail

if (( $# == 0 )); then
    echo "Usage: $0 PODMAN [GLOBAL_OPTIONS ...]" >&2
    exit 2
fi
podman=("$@")
for object in pod container image volume; do
    flags=(--quiet)
    if [[ $object == container || $object == image ]]; then
        flags+=(--all)
    fi
    existing=$("${podman[@]}" "$object" ls "${flags[@]}")
    if [[ -n "$existing" ]]; then
        echo "Capture requires an empty backend (found existing $object objects)." >&2
        exit 1
    fi
done

script_dir=$(cd -- "$(dirname -- "$0")" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
scratch=$(cd -- "$scratch" && pwd -P)
mkdir "$scratch/rootfs" "$scratch/bind" "$scratch/other"

project=0123456789abcdef0123456789abcdef
image=localhost/apc-inspect-fixture
pod=apc-inspect-fixture

# Import tiny synthetic images offline. No container or pod is started.
import_image() {
    printf '%s\n' "$2" > "$scratch/rootfs/fixture"
    tar --owner=0 --group=0 -cf "$scratch/rootfs.tar" -C "$scratch/rootfs" fixture
    "${podman[@]}" import --quiet \
        --change 'CMD ["/fixture", "two words"]' \
        --change 'ENV APC_OVERRIDE=image-default' \
        --change 'ENV APC_INHERITED=image-default' "$scratch/rootfs.tar" "$1"
}

base_id=$(import_image "$image:latest" base)
changed_id=$(import_image "$image:other" changed)
"${podman[@]}" tag "$base_id" "$image:alias"

create_pod() {
    local name=$1 label=$2
    shift 2
    "${podman[@]}" pod create --name "$name" --infra-name "$name-infra" \
        --label managed_by=apc --label "apc.project_id=$project" \
        --label "fixture=$label" "$@" >/dev/null
}

create_pod "$pod" synthetic -p 18080:8080 -p 127.0.0.1:18081:8081/udp
create_pod "$pod-pod-equivalent" synthetic -p 127.0.0.1:18081:8081/udp -p 18080:8080/tcp
create_pod "$pod-pod-drift" changed -p 18082:8080 -p 127.0.0.1:18081:8081/udp

create_service() {
    local name=$1 member=$2
    shift 2
    "${podman[@]}" create --pull=never --name "$pod-$name" --pod "$member" \
        --label managed_by=apc --label "apc.project_id=$project" \
        --label apc.role=service --label apc.name=service "$@" >/dev/null
}

env_flags=(--env APC_OVERRIDE=first=second --env APC_EMPTY=)
mount_flags=(--volume "$scratch/bind:/fixture-bind" --volume apc-inspect-data:/fixture-data)
create_service base "$pod" "${env_flags[@]}" "${mount_flags[@]}" "$image"
create_service equivalent "$pod" \
    --env APC_EMPTY= --env APC_OVERRIDE=first=second \
    --volume apc-inspect-data:/fixture-data:rw --volume "$scratch/bind:/fixture-bind:rw" \
    "$image:latest" /fixture 'two words'
create_service alias "$pod" "${env_flags[@]}" "${mount_flags[@]}" "$image:alias"
create_service image-drift "$pod" "${env_flags[@]}" "${mount_flags[@]}" "$image:other"
create_service command-drift "$pod" "${env_flags[@]}" "${mount_flags[@]}" "$image" /fixture two words
create_service env-drift "$pod" \
    --env APC_OVERRIDE=first=changed --env APC_EMPTY= "${mount_flags[@]}" "$image"
create_service mount-drift "$pod" "${env_flags[@]}" \
    --volume "$scratch/other:/fixture-bind:ro" --volume apc-inspect-other:/fixture-data "$image"
create_service wrong-pod "$pod-pod-equivalent" "${env_flags[@]}" "${mount_flags[@]}" "$image"
"${podman[@]}" create --pull=never --name "$pod-unlabeled" --pod "$pod" "$image" >/dev/null

# After creating the baseline service, point its existing reference at another image.
"${podman[@]}" tag "$changed_id" "$image:latest"
"${podman[@]}" image inspect "$image:latest" > "$scratch/retagged.json"

"${podman[@]}" version --format json > "$scratch/version.json"
"${podman[@]}" info --format json > "$scratch/info.json"
for name in "$pod" "$pod-pod-equivalent" "$pod-pod-drift"; do
    "${podman[@]}" pod inspect "$name"
done > "$scratch/pods.json"
for name in infra base equivalent alias image-drift command-drift env-drift mount-drift wrong-pod unlabeled; do
    "${podman[@]}" container inspect "$pod-$name"
done > "$scratch/containers.json"

jq -n --arg scratch "$scratch" \
    --slurpfile version "$scratch/version.json" --slurpfile info "$scratch/info.json" \
    --slurpfile pods "$scratch/pods.json" --slurpfile containers "$scratch/containers.json" \
    --slurpfile retagged "$scratch/retagged.json" -f "$script_dir/project-podman-inspect.jq"
