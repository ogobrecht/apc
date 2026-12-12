# Two-Service localhost workflow

Run the opt-in check from the repository root with Go 1.26 or later and Podman
on `PATH`. Use a working Podman backend that can pull
`docker.io/library/busybox:1.37.0` and read the host fixture directory. For a
Podman machine, put Go's temporary directory under a share visible to the
selected backend, for example by setting `TMPDIR` on macOS. The test uses the
connection already selected for the Podman CLI.
[Podman machine and bind-mount setup](podman-machine-mounts.md)

```sh
go test -tags podmanintegration -count=1 -v ./docs/experiments -run '^TestTwoServiceLocalhostWorkflow$'
```

The check builds `apc` and copies the [fixture](testdata/two-service/apc.toml)
to a temporary project directory with spaces in its name. It runs APC from a
sibling directory with a relative `--config` path. Each run uses a random pod
name and verifies the pod's fixture label before removing it with Podman at
the end. The pulled image stays in the backend's image store.

1. `apc pull` refreshes the BusyBox image shared by both Services and copies
   the local Download into `./downloaded content/hello.txt` under the config
   directory. The test compares that file with the source fixture.
2. `apc start` starts both Services. The web Service reads the file from its
   read-only bind at `/srv` and serves it on the pod's IPv4 loopback on port
   8080. The reader Service retries
   `http://localhost:8080/hello.txt` until the web Service is ready. The pod
   publishes no host ports.
3. `apc logs` shows `web: download: Hello from the APC Download` and
   `reader: localhost response: Hello from the APC Download`. Both lines
   must match the fixture contents.
4. `apc inspect --pod` and `apc inspect` verify a pod with an infra container
   and two running Services. A repeat `apc start` reports both Services
   already running. A second inspection confirms the original pod ID,
   Service IDs, and Service start times.

## Observed runs

| Backend on Debian 12 arm64 | Client | Server | Result |
| --- | --- | --- | --- |
| Local rootless Podman 6.2.1, VFS, crun, netavark | 6.2.1 | Local engine 6.2.1, no API service | Passed the workflow and fixture cleanup. |
| Rootless API service over a same-host Unix socket, VFS, crun, netavark | 6.2.1 | 6.2.1 | Passed the workflow and fixture cleanup. |
| Local rootless Podman 4.3.1, VFS, crun, CNI | 4.3.1 | Local engine 4.3.1, no API service | Copied the Download. Image refresh failed because `podman pull` rejected `--policy`. |

Both 6.2.1 runs used the arm64 static bundle with crun 1.31, conmon 2.2.1,
and an isolated VFS store with file locks and a single UID/GID mapping.
This sandbox needed `--storage-opt ignore_chown_errors=true` to pull the
image. Its private `containers.conf` set `cgroups = "disabled"` and
`utsns = "host"` under `[containers]`, plus `cgroup_manager = "cgroupfs"`
and `lock_type = "file"` under `[engine]`. At pod creation, a Podman wrapper
mounted empty directories over `/proc`, `/dev/pts`, and `/sys/fs/cgroup`,
selected BusyBox with `/bin/sleep 3600` as the infra image and command,
and used `--network=none --share=ipc,net --share-parent=false --uts=host`.
The Services ran through crun and shared the pod's loopback interface.
The same-host API server saw the fixture at the same absolute path.
[Static bundle](https://github.com/mgoltzsche/podman-static/releases/tag/v6.2.1) ·
[Related sandbox setup](podman-mutations.md#reproduce-the-probe)

On macOS 26.7.3 (25G342) on arm64, native APC passed the workflow and
removed the disposable pod using the selected rootless connection to an
existing `applehv` machine. The macOS client was 6.2.1 and the Linux arm64
server was 5.4.2 with netavark, crun, and overlay storage. The fixture was
under the shared home directory. The reader retried while the web Service
started and then received the expected marker over loopback. A repeat
`apc start` preserved the pod and both running Services.

A follow-up on the same connection exercised both APC inspection modes against
the running fixture. A snapshot kept the container's stdout and stderr separate
and omitted ANSI color when redirected. A terminal follow session received new
lines, used color, and exited after SIGINT. Changing the running reader's
configured command produced the preflight drift diagnostic. A pull against the
existing pod refreshed the image, fetched one new Download, and reported a
missing local source for another with a nonzero exit. The original pod ID was
unchanged. For a random missing container name, raw Podman inspect returned 125
and container exists returned 1.

Native Windows workflow verification and the minimum Podman version
remain in the [runtime open decision](../implementation.md#open-decisions).
