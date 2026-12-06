# Podman machine setup and config-relative bind mounts

[Issue #9](https://github.com/ogobrecht/apc/issues/9) in [PRD #1](https://github.com/ogobrecht/apc/issues/1) investigates the [runtime baseline](../implementation.md#open-decisions) and [config-relative mount rules](../configuration.md#validation-and-invariants).

## Set up the backend for verification

On a fresh macOS or Windows host with Podman installed, run `podman machine init` and then `podman machine start`. For an existing machine, use `podman machine list` to identify it and start it by name if needed. On Windows, first check `wsl --status` for WSL 2 or verify that Hyper-V is enabled for a Hyper-V machine. To test a different provider on a disposable host, use `podman machine init --provider <provider> <machine>` if the installed release offers that flag. Use `podman system connection list` to verify which connection targets the machine under test. If needed, set `CONTAINER_CONNECTION` in the verification shell to select that connection for both the image pull and the probe. Record whether the connection is rootless or rootful. These are upstream setup steps pending native verification. [Machine init](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows setup](https://podman-desktop.io/docs/installation/windows-install)

Record the host OS version, architecture, filesystem or drive, selected provider and guest image build, sharing overrides, and connection mode. Capture `podman --version` before setup so a failed init or start still has a client version. Record the failing command, exit status, and stderr. After startup, capture `podman machine list`, `podman machine inspect <machine>`, `podman version`, and `podman info` for the provider, client and server versions, guest configuration, selected storage backend, and rootless status. Record the image ID or digest used by the probe. Omit private connection and identity details from shared notes.

## Reproduce the bind probe

The [opt-in Go probe](podman_mount_test.go) loads a disposable `apc.toml` from a different caller directory. It checks APC's resolved arguments and the unchanged relative strings in `apc.json`. The runtime subtests log the client version, selected backend version output, and local image ID and digest. They pass each exact resolved argument to the selected Podman CLI as one `--volume` value. Two mounts must expose distinct fixture markers, and the missing-source control expects exit 125 with a diagnostic identifying that source. Each run uses a short-lived container with networking disabled. Only the image pull below requires registry access. A successful marker read establishes host-to-container visibility for this path and option set. The probe leaves provider setup, access-mode enforcement, and actual APC pod orchestration for separate verification.

The native commands below retain the disposable fixture for guest inspection. `APC_PODMAN_PROBE_KEEP_UNDER` must point to an existing directory. The probe creates and logs a unique child directory there, even when the runtime checks fail. Remove that child directory after recording the results. Leaving the variable unset gives the probe its normal automatic cleanup.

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

Compare the logged host paths with guest visibility. With default macOS settings, upstream documents sharing the home directory at the same path. For Windows WSL, it documents the `C:` drive at `/mnt/c` and native Windows drive paths in `--volume` arguments. Confirm the effective mapping before using either convention in APC setup instructions. For Hyper-V or customized shares, record the actual guest path. [Machine volume defaults](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows volume syntax](https://github.com/podman-container-tools/podman/blob/main/docs/tutorials/podman-for-windows.md#volume-mounting)

Open `podman machine ssh <machine>` and substitute the guest path to the retained fixture directory. Record the backing mount, whether each file is readable, and whether the marker contents match the host fixture.

```sh
fixture='/guest/path/to/apc-mount-probe-123456'
findmnt -T "$fixture"
cat "$fixture/project with spaces/child data/marker"
cat "$fixture/sibling data/marker"
```

Repeat with `APC_PODMAN_PROBE_KEEP_UNDER` set to a host directory outside the configured shares, if available. The host marker should still exist and be readable, so this run distinguishes a host-only source from the missing-source control. Record the host path, attempted guest path, guest visibility, and Podman exit status and stderr. On Windows also compare the exact native argument against a manual guest-path bind when the guest can see the file. This helps distinguish drive-path translation from a missing share. If a backed share needs a different guest path, path translation remains an open implementation decision.

## Observations and coverage

| Host and backend | Version and result |
| --- | --- |
| Debian 12 arm64, local rootless Podman 4.3.1 | Both marker reads passed with the sandbox settings below. The missing-source control exited 125 and reported `statfs <fixture>/project with spaces/missing data: no such file or directory`. Go 1.27.4 resolved the paths and preserved the original JSON strings. |
| Debian 12 arm64, remote CLI and rootless service over a same-host Unix socket | Podman client, server, and API 4.3.1. Both marker reads passed with the same sandbox options. The missing-source control exited 125 and identified the same resolved path. |
| macOS, libkrun | Untested. Native setup, default home sharing, customized shares, and paths outside a share remain open. |
| macOS, applehv | Untested on arm64 and amd64. Native setup and the same path checks remain open. |
| Windows, WSL 2 | Untested on amd64 and arm64. Native setup, drive-letter translation from PowerShell, additional drives, and paths outside a share remain open. |
| Windows, Hyper-V | Untested on amd64 and arm64 where available. Native setup, host sharing and guest paths, and drive-letter translation remain open. |
| Linux Podman machine and newer local rootless Linux releases | Untested by this probe. |

On Linux, with `<fixture>` standing for the generated temporary directory under `/tmp` on overlayfs, `./child data` resolved to `<fixture>/project with spaces/child data` and `../sibling data` resolved to `<fixture>/sibling data`. The caller was `<fixture>/caller`. Both reads used the resolved host paths with `:ro` and returned their distinct markers.

The local run used kernel `6.12.13-200.fc41.aarch64`, Debian Podman package `4.3.1+ds1-8+deb12u1+b3`, conmon 2.1.6, crun 1.31, netavark, and an isolated VFS store. It used the local CLI with a single UID/GID mapping and no API server. The image was a locally imported Debian static BusyBox 1.35.0 with `/bin/cat`, digest `sha256:9b47f0edc65d9589bc6b7407d130b428a0c09cc281e77ffe29f1c6b14ba61212`.

With cgroups disabled for the probe containers, the first runtime attempt still exited 126 on each read because crun reported permission denied mounting `/proc`. Both reads passed after adding `--uts=host` and mounting empty read-only directories over `/proc`, `/dev/pts`, and `/sys/fs/cgroup`, following the [Linux mutation probe's sandbox setup](podman-mutations.md#reproduce-the-probe). The test bind arguments stayed identical. The missing-source control produced the same error with either setup.

For the remote CLI run, the same isolated VFS store and image were served by `podman system service --time 0 unix://<private-dir>/podman.sock`. The client selected that socket through `CONTAINER_HOST`. The first run reproduced the exit 126 `/proc` denial. Adding the same UTS and empty-directory mounts to the remote CLI's `run` invocations yielded both markers. The service and caller shared the Linux filesystem, so this covers API handling of the absolute paths with spaces and `:ro`. Guest sharing and Windows drive translation remain untested. [Podman API service](https://docs.podman.io/en/v4.3/markdown/podman-system-service.1.html)

The verification environment was Linux arm64. GitHub returned HTTP 403 for workflow and self-hosted runner discovery with the available token. No native machine startup attempt was possible in this run.

## Minimum-version decision

The linked [inspection](podman-inspect.md), [mutation](podman-mutations.md), and [Client](https://github.com/ogobrecht/apc/issues/8) probes provide local rootless Linux evidence on Podman 4.3.1. The bind and inspection probes establish readable local mounts and normalized bind metadata on that version. The same-host remote run adds evidence for API handling of the absolute Linux bind arguments. The mutation and Client probes found gaps in exact targeting, whole-pod race behavior, and launch and cleanup signals. Machine startup and native CLI behavior remain open on both macOS and Windows.

Keep the minimum release open. First repeat the feature probes and this bind probe on a current local rootless Linux release and the default native macOS and Windows providers. Record matching client and server versions, along with the provider and guest image. Verify alternate providers and common project locations to define the support boundary. Once a version meets the required behaviors across the release platforms, test older candidate versions before setting the minimum. Include guest visibility, Windows drive spelling, host path aliases and symlinks, and actionable diagnostics for missing or unshared sources in that follow-up.
