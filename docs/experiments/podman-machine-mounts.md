# Podman machine setup and config-relative bind mounts

[Issue #9](https://github.com/ogobrecht/apc/issues/9) in [PRD #1](https://github.com/ogobrecht/apc/issues/1) investigates the [runtime baseline](../implementation.md#open-decisions) and [config-relative mount rules](../configuration.md#validation-and-invariants).

## Set up the backend for verification

On a fresh macOS or Windows host with Podman installed, run `podman machine init` and then `podman machine start`. For an existing machine, use `podman machine list` to identify it and start it by name if needed. On Windows, first check `wsl --status` for WSL 2 or verify that Hyper-V is enabled for a Hyper-V machine. To test a different provider on a disposable host, use `podman machine init --provider <provider> <machine>` if the installed release offers that flag. Use `podman system connection list` to verify which connection targets the machine under test. If needed, set `CONTAINER_CONNECTION` in the verification shell to select that connection for both the image pull and the probe. Record whether the connection is rootless or rootful. These are upstream setup steps pending native verification. [Machine init](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows setup](https://podman-desktop.io/docs/installation/windows-install)

Choose a Podman release available for the host architecture. Upstream distributes Podman 6 for Apple silicon only. Intel Macs need a separate run with a release available for Intel and its `applehv` provider. Use the actual provider reported by `podman machine list` for the installed version. [Podman Desktop release notes](https://podman-desktop.io/blog/podman-desktop-release-1.29) · [Machine provider options](https://podman-desktop.io/docs/podman/creating-a-podman-machine)

Record the host OS version, architecture, filesystem or drive, selected provider and guest image build, sharing overrides, and connection mode. Capture `podman --version` before setup so a failed init or start still has a client version. Record the failing command, exit status, and stderr. After startup, capture `podman machine list`, `podman machine inspect <machine>`, `podman version`, and `podman info` for the provider, client and server versions, guest configuration, selected storage backend, and rootless status. Record the image ID or digest used by the probe. Omit private connection and identity details from shared notes.

## Reproduce the bind probe

The [opt-in Go probe](podman_mount_test.go) loads a disposable `apc.toml` from a caller directory with a different parent. The caller and config directories resolve the relative mounts to different paths. The probe checks APC's resolved arguments and the unchanged relative strings in `apc.json`. The runtime subtests log the client and backend versions and the local image ID and digest. They pass each resolved argument to Podman as one `--volume` value. Two directory binds and one regular-file bind must expose distinct markers. The file bind includes spaces in both the host path and the container destination. The missing-source control expects exit 125 with a diagnostic identifying the source. Each run uses a short-lived container with networking disabled. Only the image pull below requires registry access. A successful marker read establishes host-to-container visibility for this path and option set. The probe leaves provider setup, access-mode enforcement, and actual APC pod orchestration for separate verification.

The native commands below retain the disposable fixture for guest inspection. `APC_PODMAN_PROBE_KEEP_UNDER` must point to an existing directory. The probe creates and logs a unique child directory there, even when the runtime checks fail. Remove that child directory after recording the results. Leaving the variable unset gives the probe its normal automatic cleanup.

For a comparison against explicit guest paths, set `APC_PODMAN_PROBE_GUEST_UNDER` to the guest path of that same **parent** directory before running the probe. For example, if WSL exposes the host fixture parent `C:\Users\example` at `/mnt/c/Users/example`, use `/mnt/c/Users/example`. The probe appends the generated fixture name and repeats all marker reads and the missing-source control. The `Podman/native` and `Podman/guest` results use the same connection, image, and fixture. Both groups run even if a native bind fails, and any failed check makes the overall run fail.

On macOS, run this from the repository root to place the fixture under a shared home directory.

```sh
(
  podman pull docker.io/library/busybox:1.37.0 || exit
  APC_PODMAN_PROBE_KEEP_UNDER="$HOME" APC_PODMAN_PROBE_IMAGE=docker.io/library/busybox:1.37.0 \
    go test -tags=podmanmountprobe -count=1 -v ./docs/experiments
)
```

In native Windows PowerShell, run this from the repository root with a user profile on a local drive visible to the machine.

```powershell
$previousProbeParent = $env:APC_PODMAN_PROBE_KEEP_UNDER
$previousProbeImage = $env:APC_PODMAN_PROBE_IMAGE
try {
    $env:APC_PODMAN_PROBE_KEEP_UNDER = $env:USERPROFILE
    $env:APC_PODMAN_PROBE_IMAGE = 'docker.io/library/busybox:1.37.0'
    podman pull $env:APC_PODMAN_PROBE_IMAGE
    if ($LASTEXITCODE -ne 0) { throw 'Probe image pull failed' }
    go test -tags=podmanmountprobe -count=1 -v ./docs/experiments
    if ($LASTEXITCODE -ne 0) { throw 'Bind probe failed' }
} finally {
    $env:APC_PODMAN_PROBE_KEEP_UNDER = $previousProbeParent
    $env:APC_PODMAN_PROBE_IMAGE = $previousProbeImage
}
```

Compare the logged host paths with guest visibility. With default macOS settings, upstream documents sharing the home directory at the same path. For Windows WSL, it documents the `C:` drive at `/mnt/c` and native Windows drive paths in `--volume` arguments. The Podman 6.2.1 Windows client converts drive paths to `/mnt/<drive>/...` when preparing bind mounts. Hyper-V uses configured 9p share targets. Confirm where the provider exposes the fixture and compare the native bind with the explicit guest bind if the paths differ. [Machine volume defaults](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows bind conversion](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/specgenutil/volumes.go#L142-L151) · [Drive mapping](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/specgen/winpath.go#L23-L58) · [Hyper-V share targets](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/machine/hyperv/volumes.go#L19-L43)

Open `podman machine ssh <machine>` and substitute the guest path to the retained fixture directory. Record the backing mount, whether each file is readable, and whether the marker contents match the host fixture.

```sh
fixture='/guest/path/to/apc-mount-probe-123456'
findmnt -T "$fixture"
cat "$fixture/project with spaces/child data/marker"
cat "$fixture/sibling data/marker"
cat "$fixture/project with spaces/marker file"
```

Repeat with `APC_PODMAN_PROBE_KEEP_UNDER` set to a host directory outside the configured shares, if available. Read all markers on the host and repeat the guest checks. Record the host path, attempted guest path, guest visibility, and Podman exit status and stderr. Podman can return the same diagnostic for an unshared host source and a missing source, as observed in the Linux remote test below.

If the guest sees the markers, set `APC_PODMAN_PROBE_GUEST_UNDER` to the verified guest parent and rerun the probe. Record the arguments and results for both groups. If the explicit guest arguments work while the native arguments fail, include the two path spellings when documenting the provider's path translation.

## Observations and coverage

| Host and backend | Version and result |
| --- | --- |
| Debian 12 arm64, local rootless Podman 4.3.1 | Both directory reads and the file read passed with the sandbox settings below. The missing-source control exited 125 and reported `statfs <fixture>/project with spaces/missing data: no such file or directory`. Go 1.27.4 resolved the paths and preserved the original JSON strings. |
| Debian 12 arm64, remote CLI and rootless service over a same-host Unix socket | Podman client, server, and API 4.3.1. Both directory reads and the file read passed with the same sandbox options. The missing-source control exited 125 and identified the same resolved path. |
| Debian 12 arm64, local rootless Podman 6.2.1 | Both directory reads, the file read, and the JSON check passed. The missing-source control exited 125 with a `statfs` error naming the path. |
| Debian 12 arm64, remote CLI and rootless service in a private mount namespace | Podman client, server, and API 6.2.1. All three marker reads passed at server-visible paths. When the fixture was exposed at a different server path, the explicit guest binds returned all three markers. All three original paths exited 125 with the same type of `statfs` error as the missing-source control. |
| macOS, libkrun | Untested on arm64. Native setup, default home sharing, customized shares, and paths outside a share remain open. |
| macOS, applehv | Untested on arm64 and amd64. Native setup and the same path checks remain open. |
| Windows, WSL 2 | Untested on amd64 and arm64. Native setup, drive-letter translation from PowerShell, additional drives, and paths outside a share remain open. |
| Windows, Hyper-V | Untested on amd64 and arm64 where available. Native setup, host sharing and guest paths, and drive-letter translation remain open. |
| Linux Podman machine | Untested. The Linux service tests use a Unix socket on the same host. |

On Linux, with `<fixture>` standing for the generated temporary directory under `/tmp` on overlayfs, `./child data` resolved to `<fixture>/project with spaces/child data` and `../sibling data` resolved to `<fixture>/sibling data`. The caller is now `<fixture>/invocation/caller`. Both reads used the resolved host paths with `:ro` and returned their distinct markers. A temporary mutation that resolved `../sibling data` from the caller passed with the earlier fixture and failed with the revised layout.

The 4.3.1 local run used kernel `6.12.13-200.fc41.aarch64`, Debian Podman package `4.3.1+ds1-8+deb12u1+b3`, conmon 2.1.6, crun 1.31, netavark, and an isolated VFS store. It used the local CLI with a single UID/GID mapping and no API server. The image was a locally imported Debian static BusyBox 1.35.0 with `/bin/cat`, digest `sha256:9b47f0edc65d9589bc6b7407d130b428a0c09cc281e77ffe29f1c6b14ba61212`.

With cgroups disabled for the probe containers, the first runtime attempt still exited 126 on each read because crun reported permission denied mounting `/proc`. Both reads passed after adding `--uts=host` and mounting empty read-only directories over `/proc`, `/dev/pts`, and `/sys/fs/cgroup`, following the [Linux mutation probe's sandbox setup](podman-mutations.md#reproduce-the-probe). The test bind arguments stayed identical. The missing-source control produced the same error with either setup.

For the 4.3.1 remote CLI run, the same isolated VFS store and image were served by `podman system service --time 0 unix://<private-dir>/podman.sock`. The client selected that socket through `CONTAINER_HOST`. The first run reproduced the exit 126 `/proc` denial. Adding the same UTS and empty-directory mounts to the remote CLI's `run` invocations yielded both markers. The service and caller shared the Linux filesystem, so this covers API handling of the absolute paths with spaces and `:ro`. [Podman API service](https://docs.podman.io/en/v4.3/markdown/podman-system-service.1.html)

The 6.2.1 run used the same Linux host and OCI sandbox options, with the [arm64 static bundle](https://github.com/mgoltzsche/podman-static/releases/tag/v6.2.1), crun 1.31, conmon 2.2.1, netavark, and a fresh rootless VFS store with SQLite. The sandbox's shared-memory lock failed to open with `numerical result out of range`. Setting `lock_type = "file"` under `[engine]` let Podman use the isolated store. Reimporting the same BusyBox root filesystem yielded image ID `df3b91698b78e1e2b2e809fcd07f93f4df900f6d101e8ac63c194003256caec9` and digest `sha256:86644c332a3628a7eec5e401e8fbf842e84a054014dda247d6d4df05ec584243`.

For the visibility control, the service ran under `podman unshare` with private propagation (`mount --make-rprivate /`) and an empty directory bind-mounted over the disposable `host-only` parent. Its Unix socket was outside the hidden directory. Use the [standalone 6.2.1 remote client](https://github.com/podman-container-tools/podman/releases/tag/v6.2.1) for this setup and select the socket through `CONTAINER_HOST`. The full Linux binary using the same rootless runtime directory as the service failed before connecting because it could not change to the caller directory under `host-only`. With the standalone client and `APC_PODMAN_PROBE_KEEP_UNDER` pointing at a visible directory, both marker reads passed. With it pointing at `host-only`, both reads failed with exit 125 and `statfs <source>: no such file or directory`. Both retained markers were readable from the host shell. This isolates server-side path visibility on Linux. Native guest sharing and Windows path translation still need separate runs.

For the path comparison, bind-mount the disposable host fixture parent at a second path inside the service namespace before masking the original parent with the empty directory. In the 6.2.1 run, the probe created the fixture under `<temp>/host`, where the markers were readable from the host. The server could read it only at `<temp>/guest alias`. The relative file mount `./marker file:/probe/marker file:ro` resolved to `<temp>/host/<fixture>/project with spaces/marker file:/probe/marker file:ro`. The native directory and file binds exited 125 with `statfs` naming their original paths. Setting `APC_PODMAN_PROBE_GUEST_UNDER` to the alias returned all three markers and exit 125 for the missing-source control. The overall probe failed as expected while its explicit guest subtests passed.

The verification environment was Linux arm64. GitHub returned HTTP 403 for Actions permissions, workflow discovery, and self-hosted runner discovery with the available token. Native machine startup was unavailable.

## Minimum-version decision

The linked [inspection](podman-inspect.md), [mutation](podman-mutations.md), and [Client](https://github.com/ogobrecht/apc/issues/8) probes provide local rootless Linux evidence on Podman 4.3.1. The bind and inspection probes establish readable local mounts and normalized bind metadata on that version. The 4.3.1 and 6.2.1 remote runs add evidence for API handling of absolute Linux paths for directory and file binds. The mutation and Client probes found gaps in exact targeting, whole-pod race behavior, and launch and cleanup signals. Machine startup and native CLI behavior remain open on both macOS and Windows.

Keep the minimum release open. Repeat the feature probes on a current local rootless Linux release, and run all probes with the default native macOS and Windows providers. Record matching client and server versions, along with the provider and guest image. Verify alternate providers and common project locations to define the support boundary. Once compatible releases meet the required behaviors across the release platforms, test older candidates before setting the minimum. Include guest visibility, Windows drive spelling, host path aliases and symlinks, and actionable diagnostics for missing or unshared sources in that follow-up.
