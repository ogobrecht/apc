# Podman machine setup and config-relative bind mounts

[Issue #9](https://github.com/ogobrecht/apc/issues/9) in [PRD #1](https://github.com/ogobrecht/apc/issues/1) investigates the [runtime baseline](../implementation.md#open-decisions) and [config-relative mount rules](../configuration.md#validation-and-invariants).

## Set up the backend for verification

On a fresh macOS or Windows host with Podman installed, run `podman machine init` and then `podman machine start`. For an existing machine, use `podman machine list` to identify it and start it by name if needed. On Windows, first check `wsl --status` for WSL 2 or verify that Hyper-V is enabled for a Hyper-V machine. To test a different provider on a disposable host, use `podman machine init --provider <provider> <machine>` if the installed release offers that flag. Compare the selected URI's SSH port from `podman system connection list` with `podman machine inspect --format '{{.SSHConfig.Port}}' <machine>`. Record whether the connection is rootless or rootful. The macOS run verified the machine and connection checks on an existing running machine. The initialization and startup steps come from upstream and remain to be tested on fresh hosts. [Machine init](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows setup](https://podman-desktop.io/docs/installation/windows-install) · [Machine inspect](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-inspect.1.html) · [Connection list](https://docs.podman.io/en/v6.2.1/markdown/podman-system-connection-list.1.html)

Choose a Podman release available for the host architecture. Upstream distributes Podman 6 for Apple silicon only. Intel Macs need a separate run with a release available for Intel and its `applehv` provider. Use the actual provider reported by `podman machine list` for the installed version. [Podman Desktop release notes](https://podman-desktop.io/blog/podman-desktop-release-1.29) · [Machine provider options](https://podman-desktop.io/docs/podman/creating-a-podman-machine)

Record the host OS version, architecture, filesystem or drive, selected provider and guest image build, sharing overrides, and connection mode. Capture `podman --version` before setup so a failed init or start still has a client version. Record the failing command, exit status, and stderr. After startup, capture `podman machine list` and `podman machine inspect <machine>`. Run `podman --connection=<connection> version` and `podman --connection=<connection> info` using the connection selected for the probe. These commands record the client and server versions, guest configuration, storage backend, and rootless status for that backend. Record the image ID or digest used by the probe. Omit private connection and identity details from shared notes.

## Reproduce the bind probe

The [opt-in Go probe](podman_mount_test.go) loads a disposable `apc.toml` from a caller directory with a different parent. The caller and config directories resolve the relative mounts to different paths. The probe checks APC's resolved arguments and the unchanged relative strings in `.apc/config.json`. The runtime subtests log the client and backend versions and the local image ID and digest. They pass each resolved argument to Podman as one `--volume` value. Two directory binds and one regular-file bind must expose distinct markers. The file bind includes spaces in both the host path and the container destination. The missing-source control expects exit 125 and the source basename followed by `no such file or directory` on the same stderr line. Checking the basename accommodates drive-path translation by the client. If a provider uses another diagnostic, record the exact stderr and verify what produced it. Each run uses a short-lived container with networking disabled. Only the image pull below requires registry access. A successful marker read establishes host-to-container visibility for this path and option set. The probe leaves provider setup, access-mode enforcement, and actual APC pod orchestration for separate verification.

The native commands below retain the disposable fixture for guest inspection. `APC_PODMAN_PROBE_KEEP_UNDER` must point to an existing directory. The probe creates and logs a unique child directory there, even when the runtime checks fail. Remove that child directory after recording the results. Leaving the variable unset gives the probe its normal automatic cleanup.

The platform commands below set two additional variables for the guest visibility and bind path checks.

- Set `APC_PODMAN_PROBE_GUEST_UNDER` to the absolute guest path corresponding to the **parent** directory in `APC_PODMAN_PROBE_KEEP_UNDER`. With default macOS home sharing, use the same absolute home path. With WSL, if the host parent is `C:\Users\example` and the guest exposes it at `/mnt/c/Users/example`, use the latter.
- Set `APC_PODMAN_PROBE_MACHINE` to the machine name from `podman machine list`. Check that the selected Podman connection points to that machine. Under `Podman/machine`, the probe logs machine names and providers, checks the named machine's running state, and reads the three markers with `podman machine ssh`. Its stdout comparison checks the actual fixture contents. [Machine list](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-list.1.html) · [Machine inspect](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-inspect.1.html) · [Machine SSH](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-ssh.1.html)

The probe appends the generated fixture name to the guest parent. `Podman/native` uses APC's resolved host paths. `Podman/guest` repeats the container reads and missing-source control with the explicit guest paths on the same connection, image, and fixture. A failed guest read or native bind leaves the other groups runnable. Any failed check makes the overall run fail. To compare bind paths on a standalone remote service, set the guest parent and leave the machine name unset.

In machine mode, the probe selects the machine's registered rootless connection by default. To test the registered rootful connection, set `CONTAINER_CONNECTION` to `<machine>-root` and use the same connection for the image pull. The probe uses the machine's inspected remote username for rootless SSH reads and `root` for rootful reads. The explicit username makes the guest reads use the selected account even when the machine prefers the other mode. Before requesting the backend version, inspecting the image, or running containers, the probe checks that the connection uses local SSH with the expected port and user. Check the socket path manually if the connection was edited. [Podman SSH account selection](https://github.com/podman-container-tools/podman/blob/v6.2.1/cmd/podman/machine/ssh.go)

On macOS, run this from the repository root for a machine with default home sharing. Replace `podman-machine-default` if you selected a different machine. Append `-root` to the connection value for a rootful run.

```sh
(
  machine=podman-machine-default
  export CONTAINER_CONNECTION="$machine"
  podman --connection="$CONTAINER_CONNECTION" pull docker.io/library/busybox:1.37.0 || exit
  APC_PODMAN_PROBE_MACHINE="$machine" \
    APC_PODMAN_PROBE_KEEP_UNDER="$HOME" APC_PODMAN_PROBE_GUEST_UNDER="$(cd "$HOME" && pwd -P)" \
    APC_PODMAN_PROBE_IMAGE=docker.io/library/busybox:1.37.0 \
    go test -tags=podmanmountprobe -count=1 -v ./docs/experiments
)
```

In native Windows PowerShell, run this from the repository root for a WSL machine with a profile on `C:`. Adjust the machine name and guest path for your setup. Append `-root` to the connection value for a rootful run. For Hyper-V, use the configured share target and the path to the host fixture parent within that share.

```powershell
$previousProbeMachine = $env:APC_PODMAN_PROBE_MACHINE
$previousProbeParent = $env:APC_PODMAN_PROBE_KEEP_UNDER
$previousProbeGuest = $env:APC_PODMAN_PROBE_GUEST_UNDER
$previousProbeImage = $env:APC_PODMAN_PROBE_IMAGE
$previousProbeConnection = $env:CONTAINER_CONNECTION
try {
    $env:APC_PODMAN_PROBE_MACHINE = 'podman-machine-default'
    $env:CONTAINER_CONNECTION = $env:APC_PODMAN_PROBE_MACHINE
    $env:APC_PODMAN_PROBE_KEEP_UNDER = $env:USERPROFILE
    $env:APC_PODMAN_PROBE_GUEST_UNDER = '/mnt/c' + $env:USERPROFILE.Substring(2).Replace('\', '/')
    $env:APC_PODMAN_PROBE_IMAGE = 'docker.io/library/busybox:1.37.0'
    podman --connection $env:CONTAINER_CONNECTION pull $env:APC_PODMAN_PROBE_IMAGE
    if ($LASTEXITCODE -ne 0) { throw 'Probe image pull failed' }
    go test -tags=podmanmountprobe -count=1 -v ./docs/experiments
    if ($LASTEXITCODE -ne 0) { throw 'Bind probe failed' }
} finally {
    $env:APC_PODMAN_PROBE_MACHINE = $previousProbeMachine
    $env:APC_PODMAN_PROBE_KEEP_UNDER = $previousProbeParent
    $env:APC_PODMAN_PROBE_GUEST_UNDER = $previousProbeGuest
    $env:APC_PODMAN_PROBE_IMAGE = $previousProbeImage
    $env:CONTAINER_CONNECTION = $previousProbeConnection
}
```

For SSH-only verification, omit the image pull and set `APC_PODMAN_PROBE_IMAGE` to an empty value for the test. The probe checks machine state and reads the markers over SSH without contacting a registry or running a container.

On hosts that allow symlink creation, repeat the probe with `APC_PODMAN_PROBE_SYMLINK=relative` and then `APC_PODMAN_PROBE_SYMLINK=absolute`. Both runs put the child marker in `child target` and use the same `./child data` mount string. The probe verifies the marker is readable through the link on the host. Record the link target and whether SSH and the container can follow it. If the guest can see the target under a different absolute path, try a bind of that target directly on the same connection. Clear the variable for the regular directory fixture.

Compare the logged host paths with guest visibility. With default macOS settings, upstream documents sharing the home directory at the same path. For Windows WSL, it documents the `C:` drive at `/mnt/c` and native Windows drive paths in `--volume` arguments. The Podman 6.2.1 Windows client converts drive paths to `/mnt/<drive>/...` when preparing bind mounts. Hyper-V uses configured 9p share targets. Confirm where the provider exposes the fixture and compare the native bind with the explicit guest bind if the paths differ. [Machine volume defaults](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows bind conversion](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/specgenutil/volumes.go#L142-L151) · [Drive mapping](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/specgen/winpath.go#L23-L58) · [Hyper-V share targets](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/machine/hyperv/volumes.go#L19-L43)

The probe runs `findmnt` over SSH and logs the mount target and filesystem type for the guest fixture path. `findmnt` can report a mount covering an ancestor when the fixture itself is absent. Use the marker reads to confirm visibility. The probe still tries the marker reads if `findmnt` fails. For manual follow-up, open `podman machine ssh <machine>` and substitute the guest path to the retained fixture directory. [findmnt manual](https://man7.org/linux/man-pages/man8/findmnt.8.html)

```sh
fixture='/guest/path/to/apc-mount-probe-123456'
findmnt --noheadings --output TARGET,FSTYPE --target "$fixture"
cat "$fixture/project with spaces/child data/marker"
cat "$fixture/sibling data/marker"
cat "$fixture/project with spaces/marker file"
```

Repeat with `APC_PODMAN_PROBE_KEEP_UNDER` set to a host directory outside the configured shares, if available. Read all markers on the host and repeat the guest checks. Record the host path, attempted guest path, guest visibility, and Podman exit status and stderr. Podman can return the same diagnostic for an unshared host source and a missing source, as observed in the Linux remote test below.

Record the resolved host paths, explicit guest paths, and outcomes from each group. If SSH and the explicit guest bind return the markers while the native bind fails, include both path spellings and the native error when documenting the provider's path translation. If SSH fails to read a marker that is readable on the host, check the guest mount and permissions before interpreting the bind results.

On Hyper-V, repeat the reads from a fresh PowerShell session after closing the shell that ran `podman machine init`. Podman 6.2.0 release notes report a fix for host shares disappearing when the initialization console closed. The 6.2.1 release notes report a WSL machine-state parsing fix. Capture the version and the output of the failing stage when testing older candidates on either provider. [Hyper-V share fix](https://github.com/podman-container-tools/podman/releases/tag/v6.2.0) · [WSL state fix](https://github.com/podman-container-tools/podman/releases/tag/v6.2.1)

## Observations and coverage

| Host and backend | Version and result |
| --- | --- |
| Debian 12 arm64, local rootless Podman 4.3.1 | Both directory reads and the file read passed with the sandbox settings below. The missing-source control exited 125 and reported `statfs <fixture>/project with spaces/missing data: no such file or directory`. Go 1.27.4 resolved the paths and preserved the original JSON strings. |
| Debian 12 arm64, remote CLI and rootless service over a same-host Unix socket | Podman client, server, and API 4.3.1. Both directory reads and the file read passed with the same sandbox options. The missing-source control exited 125 and identified the same resolved path. |
| Debian 12 arm64, local rootless Podman 6.2.1 | Both directory reads, the file read, and the JSON check passed. The missing-source control exited 125 with a `statfs` error naming the path. |
| Debian 12 arm64, remote CLI and rootless service in a private mount namespace | Podman client, server, and API 6.2.1. All three marker reads passed at server-visible paths. When the fixture was exposed at a different server path, the explicit guest binds returned all three markers. All three original paths exited 125 with the same type of `statfs` error as the missing-source control. |
| macOS, libkrun | Untested on arm64. Native setup, default home sharing, customized shares, and paths outside a share remain open. |
| macOS, applehv | On arm64, client and API 6.2.1 with rootless server and API 5.4.2 passed the regular fixture and both symlink variants under the default home share on a running machine. Fresh initialization and startup, rootful mode, custom and unshared paths, and Intel Macs remain untested. |
| Windows, WSL 2 | Deferred in issue #9 because no Windows host was available. Native setup, drive-letter translation from PowerShell, additional drives, and unshared paths remain untested on amd64 and arm64. |
| Windows, Hyper-V | Deferred in issue #9 because no Windows host was available. Native setup, share persistence after closing the setup console, guest paths, and drive-letter translation remain untested on amd64 and arm64 where available. |
| Linux Podman machine | Untested. The Linux service tests use a Unix socket on the same host. |

On Linux, with `<fixture>` standing for the generated temporary directory under `/tmp` on overlayfs, `./child data` resolved to `<fixture>/project with spaces/child data` and `../sibling data` resolved to `<fixture>/sibling data`. The caller is now `<fixture>/invocation/caller`. Both reads used the resolved host paths with `:ro` and returned their distinct markers. A temporary mutation that resolved `../sibling data` from the caller passed with the earlier fixture and failed with the revised layout.

The 4.3.1 local run used kernel `6.12.13-200.fc41.aarch64`, Debian Podman package `4.3.1+ds1-8+deb12u1+b3`, conmon 2.1.6, crun 1.31, netavark, and an isolated VFS store. It used the local CLI with a single UID/GID mapping and no API server. The image was a locally imported Debian static BusyBox 1.35.0 with `/bin/cat`, digest `sha256:9b47f0edc65d9589bc6b7407d130b428a0c09cc281e77ffe29f1c6b14ba61212`.

With cgroups disabled for the probe containers, the first runtime attempt still exited 126 on each read because crun reported permission denied mounting `/proc`. Both reads passed after adding `--uts=host` and mounting empty read-only directories over `/proc`, `/dev/pts`, and `/sys/fs/cgroup`, following the [Linux mutation probe's sandbox setup](podman-mutations.md#reproduce-the-probe). The test bind arguments stayed identical. The missing-source control produced the same error with either setup.

For the 4.3.1 remote CLI run, the same isolated VFS store and image were served by `podman system service --time 0 unix://<private-dir>/podman.sock`. The client selected that socket through `CONTAINER_HOST`. The first run reproduced the exit 126 `/proc` denial. Adding the same UTS and empty-directory mounts to the remote CLI's `run` invocations yielded both markers. The service and caller shared the Linux filesystem, so this covers API handling of the absolute paths with spaces and `:ro`. [Podman API service](https://docs.podman.io/en/v4.3/markdown/podman-system-service.1.html)

The 6.2.1 run used the same Linux host and OCI sandbox options, with the [arm64 static bundle](https://github.com/mgoltzsche/podman-static/releases/tag/v6.2.1), crun 1.31, conmon 2.2.1, netavark, and a fresh rootless VFS store with SQLite. The sandbox's shared-memory lock failed to open with `numerical result out of range`. Setting `lock_type = "file"` under `[engine]` let Podman use the isolated store. Reimporting the same BusyBox root filesystem yielded image ID `df3b91698b78e1e2b2e809fcd07f93f4df900f6d101e8ac63c194003256caec9` and digest `sha256:86644c332a3628a7eec5e401e8fbf842e84a054014dda247d6d4df05ec584243`.

For the visibility control, the service ran under `podman unshare` with private propagation (`mount --make-rprivate /`) and an empty directory bind-mounted over the disposable `host-only` parent. Its Unix socket was outside the hidden directory. Use the [standalone 6.2.1 remote client](https://github.com/podman-container-tools/podman/releases/tag/v6.2.1) for this setup and select the socket through `CONTAINER_HOST`. The full Linux binary using the same rootless runtime directory as the service failed before connecting because it could not change to the caller directory under `host-only`. With the standalone client and `APC_PODMAN_PROBE_KEEP_UNDER` pointing at a visible directory, both marker reads passed. With it pointing at `host-only`, both reads failed with exit 125 and `statfs <source>: no such file or directory`. Both retained markers were readable from the host shell. This isolates server-side path visibility on Linux. Native guest sharing and Windows path translation still need separate runs.

For the path comparison, bind-mount the disposable host fixture parent at a second path inside the service namespace before masking the original parent with the empty directory. In the 6.2.1 run, the probe created the fixture under `<temp>/host`, where the markers were readable from the host. The server could read it only at `<temp>/guest alias`. The relative file mount `./marker file:/probe/marker file:ro` resolved to `<temp>/host/<fixture>/project with spaces/marker file:/probe/marker file:ro`. The native directory and file binds exited 125 with `statfs` naming their original paths. Setting `APC_PODMAN_PROBE_GUEST_UNDER` to the alias returned all three markers and exit 125 for the missing-source control. The overall probe failed as expected while its explicit guest subtests passed.

On Debian 12 arm64 with the same rootless Podman 6.2.1 VFS and sandbox setup, both symlink cases passed locally, including the config and JSON checks. The matching remote client and API service used the same private mount remap. All three native binds failed with exit 125. Under the guest alias, the relative symlink followed `child target` and all marker reads passed. The absolute symlink still pointed under the masked `<temp>/host` parent. Its bind exited 125 with `statfs <guest alias>/<fixture>/project with spaces/child data: no such file or directory`. The sibling and file binds passed, and a direct bind of the guest's `child target` returned the host marker. Both missing-source controls still passed. These runs used the Debian static BusyBox 1.35.0 package, imported as image ID `823b43c3663981751d10b50f83dc8e571bd6f28e6d47960942244d28cf1ca764` and digest `sha256:d668ddba7175aff3d6ebb3aebf77a8cc256cccea13e66389d736d5788f65cd21`.

Linux arm64 command fixtures exercised provider logging, the running state check, and SSH marker reads, including a guest path containing spaces, an apostrophe, and a dollar sign. They also checked that container probes still ran after an SSH read failed, and that an exit 125 volume-syntax error that echoed the missing path failed the missing-source control.

A later check found zero GitHub Actions workflows and zero registered self-hosted runners for this repository. A Linux command fixture verified that machine SSH runs by name while backend version, image inspection, and both sets of container reads use the explicit rootless or rootful connection. An unrelated connection caused the probe to fail after successful SSH reads, with no backend commands issued. The standalone probe also passed again with local rootless Podman 6.2.1 using the same isolated VFS setup and image.

A Linux command fixture executed the guest filesystem and marker commands in a local shell under overlayfs. The fixture path contained spaces, an apostrophe, and a dollar sign. The probe logged `/` and `overlay` and read all three markers. A second run simulated `findmnt` failing with exit 127 and still read all three markers.

On Linux arm64, the real Podman 6.2.1 remote CLI listed three disposable connection registrations while a command fixture supplied machine inspection, SSH, and backend responses. Registrations for both rootless and rootful connections passed on the matching port. A connection with the expected name and a stale port failed after the three guest marker reads and before any backend command. The probe output omitted connection URIs and identity paths. The local rootless 6.2.1 bind run also passed again with the same sandbox setup and image.

A Linux arm64 command fixture required the explicit guest account on all four SSH commands. Simulated rootless and rootful runs both passed. A rootful registration with the expected port and a rootless username failed before backend commands, after the three SSH marker reads passed.

### Native macOS applehv run

The host ran macOS 26.7.3 (25G342) on Apple Silicon (arm64) with APFS, Go 1.27.4, and Homebrew Podman client and API 6.2.1. The existing `podman-machine-default` was running with `applehv` and a rootless Podman 5.4.2 server (API 5.4.2). The guest ran Fedora CoreOS `41.20250215.3.0` on arm64 with kernel `6.12.13-200.fc41.aarch64` and overlay container storage. The selected connection matched the machine's SSH account and port. Guest `findmnt` reported `/Users` on `virtiofs`. The fixture had the same absolute path on both sides of that share.

With `<fixture>` under the macOS home directory and the caller at `<fixture>/invocation/caller`, APC resolved `./child data` to `<fixture>/project with spaces/child data`, `../sibling data` to `<fixture>/sibling data`, and `./marker file` to `<fixture>/project with spaces/marker file`. The JSON export kept the original relative strings.

The macOS command above passed all three SSH reads and both sets of container reads. Both bind sets rejected `<fixture>/project with spaces/missing data` with exit 125 and a `statfs` error naming the path and ending in `no such file or directory`. Repeat runs with `APC_PODMAN_PROBE_SYMLINK` set to `relative` and `absolute` also passed the SSH and container checks for the link to `child target`. The image was `docker.io/library/busybox:1.37.0` with digest `sha256:d82c2ab94640ded77cf76514ce6a84870761105058a4a9e51b05a8a79be97a6c`. [Native run report at `4343861`](https://github.com/ogobrecht/apc/issues/9#issuecomment-7496434089)

## Minimum-version decision

The [inspection](podman-inspect.md), [mutation](podman-mutations.md), and [Client](https://github.com/ogobrecht/apc/issues/8) probes provide local rootless Linux evidence on Podman 4.3.1. Inspection exposed normalized bind metadata, with alias and remote representations still to check. The mutation probe found positional ID fallback to names and whole-pod races. The Client probe found that a failed create can leave a container without returning an ID and that an interrupted CLI can leave it running. The 4.3.1 and 6.2.1 Linux remote bind runs cover absolute Linux paths for files and directories. The macOS result adds shared-home bind evidence for the observed 6.2.1 client and 5.4.2 server pair.

Keep the minimum release open. Repeat the feature probes on a current local rootless Linux release and on the default native macOS and Windows providers. Record both client and server versions, the provider, and the guest image. Verify fresh machine setup, alternate providers, and common project locations, including guest visibility, Windows drive spelling, host path aliases and symlinks, and diagnostics for missing or unshared sources. Once compatible releases meet the required behaviors across the release platforms, test older candidates before setting the minimum.
