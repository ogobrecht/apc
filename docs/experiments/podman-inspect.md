# Podman inspection for ownership and drift

[Issue #6](https://github.com/ogobrecht/apc/issues/6) captures evidence for the
[lifecycle rules](../cli-contract.md#lifecycle-rules) and
[lifecycle coordination](../implementation.md#lifecycle-coordination).

## Reproduce the capture

Use Bash, GNU tar, jq, and Podman with an empty, disposable backend. On a
configured rootless Linux host, run from the repository root.

```sh
backend=$(mktemp -d)
bash docs/experiments/capture-podman-inspect.sh podman \
    --root "$backend/store" --runroot "$backend/run" \
    --tmpdir "$backend/tmp" --storage-driver vfs > "$backend/inspect.json"
```

The script takes a Podman command and optional global arguments. It rejects a
backend with existing pods, containers, images, or volumes. It imports two
small synthetic service images from local tar files, creates pods and
containers, and leaves them in the disposable backend for inspection. It never
starts them or removes Podman resources. The bind sources exist during capture
and are deleted with the script's temporary directory. The test image's
command and port settings are inspected without executing a workload. Podman
provides the infra image using the selected backend's defaults.

The [Linux fixture](fixtures/podman-inspect-linux-arm64-4.3.1.json) was captured
with local rootless Podman 4.3.1 (Debian package
`4.3.1+ds1-8+deb12u1+b3`), netavark, crun, and VFS on Debian 12 arm64
with kernel `6.12.13-200.fc41.aarch64`. The capture ran in a Linux sandbox
with a single UID/GID mapping and no separate Podman API server.

The [jq projection](project-podman-inspect.jq) keeps relevant inspection
fields and records whether each inspection command returned an object or an
array. It remaps generated IDs and digests consistently, replaces temporary
paths and the volume storage prefix, sorts set-like lists for repeatability,
and keeps only the synthetic environment entries. The retained
`Config.CreateCommand` starts at the first literal `create` argument. In the
documented invocation, this is the subcommand and the preceding global
arguments are dropped. The fixtures contain no project data. Diagnostics derived
from inspection should name the affected setting, following the CLI contract's
restrictions on environment, command, and mount values.

## Ownership and pod settings

| Setting | Evidence on this backend |
| --- | --- |
| Pod ownership and configured labels | Pod `Labels` contains `managed_by`, `apc.project_id`, and the configured `fixture` key. The drift pod changes only the configured label value and the TCP host port. |
| Service ownership and membership | Container `Config.Labels` holds the four APC labels. Container `Pod` matches the pod's `Id` and the container's `Id` appears in the pod's `Containers[].Id`. The `wrong-pod` case has matching service labels and belongs to the equivalent pod. The `unlabeled` case belongs to the baseline pod and has null labels. |
| Infra identity | Pod `InfraContainerID` matches a member's `Id` and the inspected infra container's `Id`. That container also reports `IsInfra: true` and inherits some pod labels. The pod's reported infra ID establishes which member is the infra container. |
| Published ports | Pod `InfraConfig.PortBindings` maps container port/protocol to a list of `HostIp` and string `HostPort` values. Omitted TCP and explicit `/tcp` produced equal mappings after reversing the order of the publish flags. A changed host port was visible. An omitted host IP was represented by an empty string, while an explicit loopback IP was preserved. The infra container's `HostConfig.PortBindings` matched the pod. A service's `HostConfig.PortBindings` was empty even though its `NetworkSettings.Ports` repeated the pod's mappings. |

The CLI test for issue #14 replays the baseline pod object from this capture
through a Podman subprocess fixture and seeds the project with the matching
identity. It checks that APC emits the entire fixture object, including fields
it does not use for verification. The test also exercises a single-result array
and ownership and state failures. To run it on Linux, use
`go test ./internal/cli -run '^TestInspectPod$'`.

The CLI test for issue #15 replays the pod and container objects through a
Podman subprocess fixture. It adapts the captured Service names in
`apc.name` to match the test configuration and keeps the captured membership
IDs. It covers conflicting labels, a correctly labeled container in a
different pod, and an inspection failure after a successful lookup. Run it
with `go test ./internal/cli -run '^TestInspectServices$'`.

## Service settings

Container case names below are suffixes after `apc-inspect-fixture-`.
The comparisons use `base` as the baseline.

| Setting | Verified equivalent representations | Visible differences |
| --- | --- | --- |
| Image | `equivalent` adds an explicit `:latest` to the input. `ImageName`, `Image` and `ImageDigest` are equal. `Config.CreateCommand` preserves the different input spellings. | `alias` uses another tag of the same image. Its `ImageName` and input reference differ even though `Image` and `ImageDigest` match. Both input-reference changes count as drift under the CLI contract. `image-drift` uses a different image and differs in all three fields. After retagging `:latest`, the current image lookup points to the other image while the baseline retains its creation-time image ID and reference. The contract excludes a newer image under the same configured reference from drift. |
| Command | With this image's empty entrypoint, omitting the command and explicitly passing the image's default command produced identical `Config.Cmd`, `Path` and `Args`. | `command-drift` passes two arguments in place of one argument containing a space. The argument boundaries are visible in `Config.Cmd` and `Args`. |
| Environment | Reversing two distinct literal assignments produced the same effective entries in `Config.Env`. The image's inherited entry, the explicit empty value, and the override containing an embedded equals sign are visible. | `env-drift` changes the effective override's value. The unlabeled container uses the image default without the explicit override. |
| Mounts | Reordering a bind and a named volume, both with distinct destinations, and adding explicit `:rw` produced equal mount entries. `Mounts` exposes type, destination, access via `RW`, and effective options. Bind sources appear in `Source` and named-volume identity in `Name`. `HostConfig.Binds` shows normalized strings with runtime defaults. | `mount-drift` changes the bind source and makes it read-only, and replaces the named volume. The changes are visible in `Mounts.Source`, `Mounts.RW`, and `Mounts.Name`, respectively. |

## Remaining gaps

- Exact configured image spelling cannot be recovered from normalized
  `ImageName` alone. Establish whether the original create arguments are
  available and reliable across supported backends, and how APC can verify the
  configured reference when those arguments are missing. Registry short-name
  aliases, digests, and remote creation remain untested.
- The effective command fields do not establish whether an identical command
  was inherited or explicitly supplied. Check nonempty and multi-element
  entrypoints, image defaults after retagging, and missing command fields.
- Effective environment entries do not establish which values were configured,
  inherited from an image, or supplied by the backend. Check Podman's bare-name
  and wildcard environment inputs, duplicate keys, and how to verify removal
  of previously configured entries.
- Verify bind path aliases, symlinks, machine-shared paths, additional mount
  options such as relabeling and propagation, and runtime-injected mounts.
  Verify other publish forms, including IPv6, wildcard address spellings,
  ranges, and runtime-assigned host ports.
- Repeat on current Podman releases and on default macOS and Windows Podman
  machines. Compare local and remote create/inspect representations, including
  membership and infra ID, using both created and running containers. This
  capture establishes inspection output for created objects only.
