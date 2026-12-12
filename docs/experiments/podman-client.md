# Podman Client launch and cleanup signals

[Issue #8](https://github.com/ogobrecht/apc/issues/8), part of [PRD #1](https://github.com/ogobrecht/apc/issues/1), investigates the [Client invocation](../implementation.md#client-invocation) and [custom command execution](../cli-contract.md#custom-command-execution) requirements.

## Reproduce the probe

Run from the repository root with Bash, jq, GNU coreutils and tar, util-linux `script`, a statically linked BusyBox for the host architecture, and local rootless Podman configured to create pods.

```sh
bash docs/experiments/probe-podman-client.sh /path/to/static/busybox podman
```

The probe checks that Podman selected a new VFS store and run root before creating resources. It imports BusyBox locally and starts an infra-only pod with networking disabled and no published ports. It checks process exit status, separate output streams, CID files, and inspection results. It removes its disposable resources and storage on success and prints the retained path on failure. [Probe script](probe-podman-client.sh)

The recorded run used Debian 12 arm64, Linux `6.12.13-200.fc41.aarch64`, Podman 4.3.1 (Debian `4.3.1+ds1-8+deb12u1+b3`), conmon 2.1.6, and crun 1.31. Podman ran locally in rootless mode with BoltDB, VFS, file-backed events, and netavark configured. The pod used `--network=none`. The sandbox allowed a single UID/GID mapping and used `cgroups = "disabled"` under `[containers]` and `cgroup_manager = "cgroupfs"` under `[engine]` in `containers.conf`. For that environment:

```sh
APC_PROBE_SANDBOX=1 bash docs/experiments/probe-podman-client.sh \
    /path/to/static/busybox podman --runtime /path/to/crun
```

Sandbox mode shares the host UTS namespace, substitutes empty read-only mounts for `/proc` and `/sys/fs/cgroup`, and bind mounts the host's `/dev/pts` so the runtime can allocate a terminal.

## Creation and conflict evidence

| Scenario | Observed outcome |
| --- | --- |
| A second Podman invocation creates a stopped container outside the pod after `container exists NAME` returns 1. | Both `create` and attached `run` exit 125. Stderr says the requested container name is already in use and includes the incumbent's full ID. Stdout is empty and no CID file is created. The incumbent retains its ID. |
| `create --pull=never` references a missing image. | Exit 125 with an image lookup error, empty stdout, and no CID file. The free name stays free. Repeating against the occupied name returns the same image error while `container exists NAME` returns 0. |
| `create --cidfile` points to a file containing a sentinel. | Exit 125 with a CID-file error, empty stdout, and the sentinel unchanged. Independent inspection in the controlled store finds a new labeled container in the pod with state `created`. The failed command supplied no usable ID. |
| `create` succeeds with a fresh `--cidfile`. | Stdout and the CID file contain the same full ID. Inspection verifies the exact ID, name, pod, and labels. Runtime state is `created` with `Running=false` and unset start and finish timestamps. |

The tested conflict diagnostic identifies a reason to retry a generated suffix on this version. Exit 125 and a subsequent occupied-name check also occur for an unrelated error. The late CID-file failure demonstrates why an error with no returned ID can leave creation uncertain. The probe knows its store and writer, so it can observe the leftover by name. APC needs independent evidence tying a discovered ID to the invocation before any cleanup. If that evidence is unavailable, the contract calls for reporting a possible leftover. The local `create` CLI writes the CID file after creating the container. [Podman 4.3.1 create implementation](https://github.com/podman-container-tools/podman/blob/v4.3.1/cmd/podman/containers/create.go#L166)

## Launch and attachment evidence

| Command and workload | Observed outcome |
| --- | --- |
| Attached `run --cidfile` with a workload that prints a line and keeps running. | The line and full ID are available while the command remains attached. Inspection of the matching ID shows `Status=running`, `Running=true`, and a set `StartedAt`. |
| `create -i` followed by `start -ai --filter "id=^${id}$"` with piped input and redirected outputs. | The workload sees no TTY on its three descriptors, reads the input line, and writes distinct stdout and stderr. It exits 37. Inspection of the same ID shows `exited`, `Running=false`, changed start and finish timestamps, and `ExitCode=37`. A historical event query for that ID returned `create`, `init`, `start`, `attach`, `died`, and `cleanup`. |
| `create -i` followed by `start -ai ID` with a missing executable. | Attached start returns 125 with an OCI error. The verified ID remains inspectable in `created` state with unset timestamps. |
| Attached `run --cidfile` with the same missing executable. | Exit 127 with an OCI error. The CID file supplies the full ID, and the container remains in `created` state with unset timestamps. |
| `create -it` followed by `start -ai ID` inside a host PTY. | The workload sees terminals on all three descriptors and reads a line. Both output streams appear in the terminal output, with CRLF line endings. The attached command returns 23 and the same ID remains inspectable in `exited` state. |
| Attached `run --rm --cidfile` with a short workload. | The workload's output and status 19 are returned. The full ID remains readable from the CID file, but the ID is absent from an exact-ID container listing after exit. |

A running observation for the verified ID meets the lock-release condition while attachment continues. For the immediate exits, completed attachment and inspection of that ID establish that launch ended even when no poll caught the running state. The unchanged timestamps and reported OCI failure identify the tested failed starts. Both failed starts still need cleanup, and a CID file can already exist when launch has yet to execute the workload. Historical events corroborate the observed transitions in the file-backed run. The probe did not test a live event subscription or delivery ordering, and observed that the start timestamp can be slightly later than the finish timestamp for a fast exit. [Podman 4.3.1 run implementation](https://github.com/podman-container-tools/podman/blob/v4.3.1/pkg/domain/infra/abi/containers.go#L1116)

## Cancellation and bounded cleanup

- After verifying the attached Client was running, the probe sent SIGTERM or SIGKILL to the spawned outer rootless `podman run` process. The outer process returned 0 for SIGTERM and 137 for SIGKILL. In both cases the CID file still held the verified ID and the container was still running when inspected. The workload would exit 42 if it handled SIGTERM. These observations concern the outer CLI PID in this environment, with stdout and stderr redirected to files. They leave terminal interrupts and direct signal delivery to the re-executed child unverified.
- A new invocation of `container rm --force --time 1 --filter "id=^${id}$"` returned the matching full ID for running, exited, and never-started Clients. An exact-ID `container ls --all --quiet --no-trunc` query then returned empty output with exit 0. The probe applies Podman's one-second stop grace period inside a separate 12-second CLI timeout with a two-second kill escalation. A CLI deadline bounds the wait for that process. If it expires, the operation's outcome requires rechecking.
- After removal, the probe created a replacement whose literal name was the removed ID. Both filtered removal and filtered attached start returned exit 0 with empty stdout and left the replacement unchanged. An empty successful attached-start result can mean there was no target, and a quiet workload can also produce empty output. Verify the matched ID and its launch state independently. Exact-ID absence is sufficient for the already-absent cleanup case when the backend query succeeds. [Positional-ID behavior](podman-mutations.md#verified-ids-and-name-reuse)

## Native macOS Client probe

[Issue #25](https://github.com/ogobrecht/apc/issues/25) exercised disposable BusyBox 1.37.0 fixtures with the native arm64 Podman 6.2.1 client on macOS and the existing rootless applehv machine running Podman 5.4.2. Pods used no network and published no ports.

| Scenario | Observed outcome |
| --- | --- |
| Occupied name, with an available image | Both create and run exited 125 with the incumbent ID in the name-conflict diagnostic. Stdout was empty and neither command wrote a CID file. |
| Missing image with a free or occupied name | Create exited 125 with the same image error in both cases. Name occupancy cannot establish the cause. |
| Host-side CID file with successful create | A fresh file and a file containing a sentinel each ended up holding the same ID as stdout. The earlier Linux CID-file failure did not reproduce with an existing file on this client. |
| Create response body discarded | The API returned 201. An exact label query for a random invocation token returned one ID. Inspection confirmed the expected name, pod ID, and fixture ownership. |
| Create connection closed immediately after sending the request | The caller received no response. The same label and inspection checks recovered one created container. This observed a committed create after disconnect. An empty lookup after a lost response still cannot prove the create will never commit. |
| Attached immediate exit | Piped input produced separate stdout and stderr. The CLI returned 37 and the verified ID was inspectable as exited with exit code 37 and set timestamps. |
| Attached startup failure | A missing executable returned 125. The verified container remained created with unset start and finish timestamps. |
| Guest-local exact-ID attach through machine SSH | `start -ai --filter "id=^${id}$"` passed piped stdin and separate output streams and returned 39. |
| Native remote attach with a host PTY | The workload verified all three descriptors were terminals, received its input, emitted both markers in terminal output, and returned 23. |
| Signals after inspection confirmed running | SIGINT and SIGTERM sent to the native outer CLI were forwarded. The test workload trapped each signal, and the CLI and workload exited 42. SIGKILL killed the CLI and left the workload running. |
| Bounded cleanup after those signals | A separate guest-local `rm --force --time 1` with the exact ID filter returned the verified ID within its 12-second caller deadline. The remote existence query then reported absence. A separate cleanup against a nonexistent socket exited 125 with a connection diagnostic and left the disposable target present on the real backend. |

These observations support releasing the launch lock when the verified ID is observed running or when inspection and attachment establish a verified terminal outcome. They leave the APC cross-process lock implementation, cancellation during a delayed startup, and recovery after an ambiguous cleanup timeout to follow-up work. [Pod targeting and membership results](podman-mutations.md#native-macos-pod-targeting-and-membership)

## Remaining verification

- Repeat on current local releases and the remote CLI used by macOS and Windows Podman machines. Verify how those backends distinguish creation conflicts from unrelated failures, whether CID files are available to APC, and how to correlate an uncertain create with an invocation if its response or connection is lost.
- Verify a launch observation strategy across backends, including rapid exit with automatic removal, no-match attached start, and event subscription or polling races. A missing ID, a CID file by itself, or a zero exit status from an attached command leaves some outcomes unresolved. Establish how to end the launch safely when the backend cannot establish a running or terminal state.
- Verify cancellation during creation and startup, terminal interrupts and detach, and cleanup when an operation blocks or the connection is lost. Confirm that APC preserves terminal and pipe behavior through its Go subprocess wiring and reports cleanup errors while preserving a known nonzero workload status.
