# Podman machine setup and config-relative bind mounts

[Issue #9](https://github.com/ogobrecht/apc/issues/9) in [PRD #1](https://github.com/ogobrecht/apc/issues/1) investigates the [runtime baseline](../implementation.md#open-decisions) and [config-relative mount rules](../configuration.md#validation-and-invariants).

## Set up the backend for verification

On a fresh macOS or Windows host with Podman installed, run `podman machine init` and then `podman machine start`. For an existing machine, use `podman machine list` to identify it and start it by name if needed. On Windows, first check `wsl --status` for WSL 2 or verify that Hyper-V is enabled for a Hyper-V machine. To test a different provider on a disposable host, use `podman machine init --provider <provider> <machine>` if the installed release offers that flag. Use the rootless connection listed by `podman system connection list`. If needed, set `CONTAINER_CONNECTION` in the verification shell to select that connection for both the image pull and the probe. These are upstream setup steps pending native verification. [Machine init](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows setup](https://podman-desktop.io/docs/installation/windows-install)

Record the host OS version, architecture, filesystem or drive, selected provider and guest image build, sharing overrides, and connection mode. Capture `podman --version` before setup so a failed init or start still has a client version. Record the failing command, exit status, and stderr. After startup, capture `podman machine list`, `podman machine inspect <machine>`, `podman version`, and `podman info` for the provider, client and server versions, guest configuration, selected storage backend, and rootless status. Record the image ID or digest used by the probe. Omit private connection and identity details from shared notes.

## Reproduce the bind probe

The [opt-in Go probe](podman_mount_test.go) loads a disposable `apc.toml` from a different caller directory. It checks APC's resolved arguments and the unchanged relative strings in `apc.json`. The runtime subtests pass each exact resolved argument to the selected Podman CLI as one `--volume` value. Two mounts must expose distinct fixture markers, and the missing-source control expects exit 125 with a diagnostic identifying that source. Each run uses a short-lived container with networking disabled. Only the image pull below requires registry access. A successful marker read establishes host-to-container visibility for this path and option set. The probe leaves provider setup, access-mode enforcement, and actual APC pod orchestration for separate verification.

On macOS, run this from the repository root to place the fixture under a shared home directory.

```sh
(
  probe_tmp=$(mktemp -d "$HOME/apc-mount-probe.XXXXXX") || exit
  trap 'rmdir "$probe_tmp"' EXIT
  podman pull docker.io/library/busybox:1.37.0 || exit
  TMPDIR="$probe_tmp" APC_PODMAN_PROBE_IMAGE=docker.io/library/busybox:1.37.0 \
    go test -tags=podmanmountprobe -count=1 -v ./docs/experiments
)
```

In native Windows PowerShell, run this from the repository root with a user profile on a local drive visible to the machine.

```powershell
$previousTmp = $env:TMP
$previousProbeImage = $env:APC_PODMAN_PROBE_IMAGE
try {
    $env:TMP = $env:USERPROFILE
    $env:APC_PODMAN_PROBE_IMAGE = 'docker.io/library/busybox:1.37.0'
    podman pull $env:APC_PODMAN_PROBE_IMAGE
    if ($LASTEXITCODE -ne 0) { throw 'Probe image pull failed' }
    go test -tags=podmanmountprobe -count=1 -v ./docs/experiments
    if ($LASTEXITCODE -ne 0) { throw 'Bind probe failed' }
} finally {
    $env:TMP = $previousTmp
    $env:APC_PODMAN_PROBE_IMAGE = $previousProbeImage
}
```

Compare the logged host paths with guest visibility. With default macOS settings, upstream documents sharing the home directory at the same path. For Windows WSL, it documents the `C:` drive at `/mnt/c` and native Windows drive paths in `--volume` arguments. Confirm the effective mapping before using either convention in APC setup instructions. From `podman machine ssh <machine>`, use `findmnt -T` and `ls` on the guest path to the host fixture parent, or a separately created sentinel in the same share. For Hyper-V or customized shares, record the actual guest path. [Machine volume defaults](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-init.1.html) · [Windows volume syntax](https://github.com/podman-container-tools/podman/blob/main/docs/tutorials/podman-for-windows.md#volume-mounting)

Repeat with the fixture parent on a host path outside the configured shares, if available. The host marker should still exist and be readable, so this run distinguishes a host-only source from the missing-source control. Record the host path, attempted guest path, guest visibility, and Podman exit status and stderr. On Windows also compare the exact native argument against a manual guest-path bind when the guest can see the file. This helps distinguish drive-path translation from a missing share. If a backed share needs a different guest path, path translation remains an open implementation decision.

## Observations and coverage

| Host and backend | Version and result |
| --- | --- |
| Debian 12 arm64, Linux `6.12.13-200.fc41.aarch64`, current local sandbox | Go 1.27.4 resolved the fixture paths and preserved the original JSON strings. The opted-in runtime probe stopped at executable lookup because the sandbox had no `podman` on `PATH`. Client, server, and provider versions were unavailable. |
| macOS arm64 or amd64, libkrun and applehv | Untested. No native macOS host available for setup or a bind run. This includes default home sharing, customized mappings, and paths outside a share. |
| Windows amd64 or arm64, WSL 2 and Hyper-V where available | Untested. No native Windows host available for setup or a bind run. This includes drive-letter translation from native PowerShell, additional drives, and paths outside a share. |
| Linux Podman machine, and newer local rootless Linux releases | Untested by this probe. Linux machine behavior does not establish native macOS or Windows path handling. |

On Linux, with `<fixture>` standing for the generated temporary directory, `./child data` resolved to `<fixture>/project with spaces/child data` and `../sibling data` resolved to `<fixture>/sibling data`. The caller was `<fixture>/caller`. The missing directory similarly resolved to `<fixture>/project with spaces/missing data`. This records APC's host-side output. A container read or a Podman mount rejection requires an available runtime.

## Minimum-version decision

The linked [inspection](podman-inspect.md), [mutation](podman-mutations.md), and [Client](https://github.com/ogobrecht/apc/issues/8) probes provide local rootless Linux evidence on Podman 4.3.1. Inspection covered created containers, including normalized bind metadata. The mutation and Client probes found gaps in exact targeting, whole-pod race behavior, and launch and cleanup signals. They leave the corresponding remote CLI behavior open. This spike adds a reusable mount fixture and host-side path evidence with no successful native machine setup or mount run.

Keep the minimum release open. First repeat the feature probes and this bind probe on a current local rootless Linux release and the default native macOS and Windows providers. Record matching client and server versions, along with the provider and guest image. Verify alternate providers and common project locations to define the support boundary. Once a version meets the required behaviors across the release platforms, test older candidate versions before setting the minimum. Include guest visibility, Windows drive spelling, host path aliases and symlinks, and actionable diagnostics for missing or unshared sources in that follow-up.
