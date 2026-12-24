# Host custom command demo

Run this from the repository root with Go and a POSIX shell. The demo uses a
temporary project and runs APC from a sibling directory. The configuration
explicitly launches `sh` for the demo script.

```sh
demo=$(mktemp -d)
go build -o "$demo/apc" ./cmd/apc
mkdir "$demo/project" "$demo/caller"
cat >"$demo/project/apc.toml" <<'TOML'
version = 1

[pod]
name = 'host-demo'

[services.web]
image = 'docker.io/library/busybox:1.37.0'

[[commands]]
name = 'report'
command = ['sh', '-c', 'printf "cwd=<%s> argument=<%s>\n" "$(pwd)" "$1"; exit 37', 'report']
TOML
(
    cd "$demo/caller" || exit 1
    status=0
    ../apc --config ../project/apc.toml report 'two words' || status=$?
    printf 'exit status=%s\n' "$status"
    test "$status" -eq 37 && test -f ../project/.apc/config.json
)
```

On Linux, the first line showed the temporary project's directory and
`argument=<two words>`. The second line printed `exit status=37`. APC
published `.apc/config.json` under the config directory. The demo requires no running pod.
