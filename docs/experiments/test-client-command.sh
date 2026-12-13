#!/usr/bin/env bash
# Exercise the APC executable against a disposable rootless Linux Podman store.
set -euo pipefail

if (( $# < 2 || $# > 4 )); then
    echo "Usage: $0 PATH_TO_APC PATH_TO_STATIC_BUSYBOX [PATH_TO_PODMAN] [--sandbox]" >&2
    exit 2
fi
export APC_CLIENT_TEST_BIN="$(realpath "$1")"
busybox="$(realpath "$2")"
export APC_CLIENT_TEST_PODMAN="$(realpath "${3:-$(command -v podman)}")"
export APC_CLIENT_TEST_SANDBOX="${4:-}"
export APC_CLIENT_TEST_ROOT="$(mktemp -d)"
root="$APC_CLIENT_TEST_ROOT"
mkdir -p "$root"/{bin,empty,project/.apc,rootfs}
unset CONTAINER_CONNECTION CONTAINER_HOST
cat > "$root/bin/podman" <<'WRAPPER'
#!/bin/sh
root=$APC_CLIENT_TEST_ROOT
if [ "$1" = create ]; then
    if [ -e "$root/inject-conflict" ] && [ ! -e "$root/incumbent" ]; then
        mv "$root/inject-conflict" "$root/creating-incumbent"
        "$0" create --network=none --name apc-client-test-tool localhost/apc-client-test 'exit 77' > "$root/incumbent"
    fi
    if [ "$APC_CLIENT_TEST_SANDBOX" = --sandbox ]; then
        shift
        set -- create --uts=host "$@"
    fi
fi
exec "$APC_CLIENT_TEST_PODMAN" --root "$root/store" --runroot "$root/run" \
    --tmpdir "$root/tmp" --storage-driver=vfs --events-backend=file "$@"
WRAPPER
chmod +x "$root/bin/podman"
export PATH="$root/bin:$PATH"

cleanup() {
    cd /
    podman pod rm --force --time 1 apc-client-test >/dev/null 2>&1 || true
    if [[ -s "$root/incumbent" ]]; then
        id=$(<"$root/incumbent")
        podman container rm --force --filter "id=^${id}\$" >/dev/null 2>&1 || true
    fi
    podman image rm localhost/apc-client-test >/dev/null 2>&1 || true
    rm -rf -- "$root"
}
trap cleanup EXIT

id="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
image=localhost/apc-client-test
cp "$busybox" "$root/rootfs/busybox"
tar -C "$root/rootfs" --owner=0 --group=0 -cf "$root/rootfs.tar" busybox
podman import --quiet --change 'ENTRYPOINT ["/busybox","sh","-c"]' "$root/rootfs.tar" "$image"

opts=(--network=none --share-parent=false)
if [[ "$APC_CLIENT_TEST_SANDBOX" == --sandbox ]]; then
    opts+=(--share=ipc,net --uts=host -v "$root/empty:/proc:ro" -v "$root/empty:/sys/fs/cgroup:ro" -v /dev/pts:/dev/pts)
fi
pod="$(podman pod create --name apc-client-test --infra-image "$image" \
    --infra-command '/busybox sleep 600' "${opts[@]}" --label managed_by=apc --label apc.project_id="$id")"
podman pod start "$pod"

printf '{"version":1,"project_id":"%s"}\n' "$id" > "$root/project/.apc/state.json"
cat > "$root/project/apc.toml" <<'TOML'
version = 1
[pod]
name = "apc-client-test"
[services.web]
image = "localhost/apc-client-test"
[clients.tool]
image = "localhost/apc-client-test"
[commands.pipe]
client = "tool"
command = ['test ! -t 0 && test ! -t 1 && test ! -t 2 || exit 81; read -r line; printf "out:%s:%s\n" "$line" "$1"; printf "err:pipe\n" >&2; exit 37', 'probe']
[commands.terminal]
client = "tool"
command = ['test -t 0 && test -t 1 && test -t 2 || exit 82; read -r line; printf "out:%s\n" "$line"; printf "err:tty\n" >&2; exit 23']
[commands.interrupt]
client = "tool"
command = ['trap "exit 41" INT; echo ready; while :; do /busybox sleep 0.1; done']
[commands.ok]
client = "tool"
command = ['exit 0']
TOML
cd "$root/project"
apc="$APC_CLIENT_TEST_BIN"

status=0
printf 'probe input\n' | "$apc" pipe '$HOME; *' > "$root/out" 2> "$root/err" || status=$?
test "$status" = 37
grep -Fx 'out:probe input:$HOME; *' "$root/out"
grep -Fx 'err:pipe' "$root/err"

status=0
printf 'tty input\n' | timeout 20 script -q -e -c 'exec "$APC_CLIENT_TEST_BIN" terminal' /dev/null > "$root/tty" || status=$?
test "$status" = 23
grep -F 'out:tty input' "$root/tty"
grep -F 'err:tty' "$root/tty"

"$apc" interrupt < /dev/null > "$root/sigout" 2> "$root/sigerr" &
apc_pid=$!
for ((i = 0; i < 100; i++)); do
    if grep -qx ready "$root/sigout"; then break; fi
    sleep .05
done
grep -x ready "$root/sigout"
"$apc" ok # The first attachment remains open after releasing the lifecycle lock.
kill -INT "$apc_pid"
status=0
wait "$apc_pid" || status=$?
test "$status" = 41

touch "$root/inject-conflict"
"$apc" ok
podman container exists "$(<"$root/incumbent")"
test -z "$(podman container ls --all --filter label=apc.role=client --quiet)"
echo "Live Client checks passed"
