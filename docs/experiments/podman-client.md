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

See the [current Linux results](#current-linux-client-verification), [native macOS results](#native-macos-client-probe), and [Client open decisions](#client-open-decisions) for follow-up to the 4.3.1 run.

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

## Current Linux Client verification

[Issue #34](https://github.com/ogobrecht/apc/issues/34), part of [#25](https://github.com/ogobrecht/apc/issues/25) and [PRD #1](https://github.com/ogobrecht/apc/issues/1), uses a new private rootless Linux store with both the local CLI and the matching standalone remote client. The private API service uses a Unix socket. The probe uses uniquely labeled, network-disabled BusyBox fixtures and prints full IDs, commands, output, exit statuses, HTTP responses, and before and after state. It removes the private store on success and prints its path up front for inspection if interrupted or a check fails. [Probe script](probe-podman-client-lifecycle.py)

```sh
python3 docs/experiments/probe-podman-client-lifecycle.py \
    /path/to/static/busybox /path/to/podman /path/to/podman-remote \
    > client-lifecycle.log 2>&1
```

The recorded environment was Debian 12 arm64, Linux `6.12.13-200.fc41.aarch64`, Podman 6.2.1 local engine, remote client, server and Libpod API, SQLite, VFS, file-backed events, netavark, crun 1.31, conmon 2.2.1, and Debian static BusyBox 1.35.0. Use Python 3 and util-linux `script`. The probe imports its own infra image from the same BusyBox binary so pod creation requires no pull.

For the single UID/GID mapping sandbox, pass `--sandbox` and set `CONTAINERS_CONF_OVERRIDE` to a private config with `cgroups = "disabled"` and `default_sysctls = []` under `[containers]`, plus `cgroup_manager = "cgroupfs"` and `lock_type = "file"` under `[engine]`. Point `helper_binaries_dir` and `conmon_path` at the bundle if unpacked outside the default locations, and use a wrapper selecting the bundled crun via `--runtime`. Sandbox mode uses host UTS and substitutes empty directories for `/proc` and `/sys/fs/cgroup`, plus host `/dev/pts` for the PTY, using pod mounts inherited by its members. [Linux engine bundle](https://github.com/mgoltzsche/podman-static/releases/tag/v6.2.1) · [Standalone remote release](https://github.com/podman-container-tools/podman/releases/tag/v6.2.1)

### Creation and correlation on 6.2.1

| Scenario | Local and remote CLI result |
| --- | --- |
| `create` and attached `run` with an occupied name on an unrelated stopped container | Exit 125, empty stdout, and a name-in-use diagnostic identifying the incumbent. No container matched the attempt's token. |
| Missing image with `--pull=never`, with a free or occupied name | Exit 125, empty stdout, and an image lookup diagnostic. No container matched the token. Name occupancy after the error would misclassify the second case. |
| Fresh CID file and CID file containing a sentinel | Both commands exited 0 in both cases. The CID file contained the actual full ID, replacing the sentinel. `create` also printed the ID and left the container in `created`. The quiet `run` printed nothing and left an exited container. |
| CID file with a nonexistent parent | Both commands exited 125 with empty stdout and `creating idfile` on stderr. The exact token query found a created container after `create` and no matching container after `run`. |

For example, local `create` with a missing CID-file parent left container `5ab0f0fde160a5dcb300ac3aff4af628bb17f9e51fb183daf32c2cbbbf7b9530` in pod `94e1b0ac65a1d94a986b3b4023c708323ea7521c7af2de1de6a8b02180cb727e`. The unsuccessful command returned no ID. The probe found one result with token `c70aca05640f48aa9a83e3bf28be2dd6`, then verified its actual ID, name, pod ID, and all expected APC labels before filtered cleanup.

A fresh per-attempt token provides a correlation field on this backend. The probe lists all containers, including inactive ones, and accepts a single match only after independent inspection verifies the ID, pod, candidate name, and expected ownership labels. Multiple results authorize no invocation cleanup. An empty successful lookup reports absence at the observation time. After a deadline it cannot rule out a later commit. A failed query leaves even current presence unresolved. This evidence assumes controlled writers and a verified backend. The label is ordinary caller-supplied metadata and can be copied by another writer.

### Attachment and lifecycle lock observations

| Case | Local and remote result |
| --- | --- |
| Still attached | The workload emitted `ready`. Independent inspection confirmed the expected Client was running with a set start time while the CLI was still attached. This is a candidate for releasing the lifecycle lock while preserving attachment. |
| Immediate exit with pipes | All three workload descriptors were pipes or redirected. The CLI returned 37, stdout was `out:probe input`, and stderr was `err:probe input`. Inspection showed `exited`, exit 37, and changed start and finish timestamps for the verified ID. |
| Immediate exit with a PTY | All three workload descriptors were terminals. The CLI returned 23. `out:probe input` and `err:tty` arrived together on the terminal stream. Inspection showed `exited` with exit 23. |
| Missing executable | Attached start returned 125 with an OCI error. The verified container remained `created` with its original unset start time. |
| No matching ID | Filtered attached start returned 0 and both streams were empty. A replacement named with the vanished ID remained `created`. Filtered removal with the same absent selector also returned 0 without touching the replacement. |

Split create and start leaves an inspectable object for immediate exits. A verified terminal state or a confirmed launch failure can end the launch phase. A CID file, attach readiness, or a zero exit status alone is insufficient. The probe checks Podman subprocess behavior. The APC Client implementation will still need to demonstrate lock release, attachment, and cleanup handling through its own entry point.

The probe used a fresh process group per attached CLI with `--sig-proxy=true`. Group SIGINT and SIGTERM reached the workload's handlers in both modes. The CLI and inspected workload both reported 41 and 42, respectively. Group SIGKILL terminated the CLI (Python return code `-9`, shell status 137), while the exact Client ID was still running. In one remote run that ID was `2981794acf531f4aca331b540fedcb5ceebb97c6d035f2e26f028f024253a97a`. A separate backend-local filtered removal stopped it. This exercises process-group delivery through non-TTY attachment. The single outer PID signal check on 4.3.1 above used a different target.

### Delayed calls and independent cleanup

The Unix-socket relay gates one actual request. It can drop a response after the real backend commits, or wait to forward an already-received request until after the calling remote CLI hits a 250 ms test deadline and is killed. The relay uses a separate upstream connection. This models queued work and lost acknowledgments and does not assume how a direct server connection handles request cancellation.

| Relay case | Caller and backend observation |
| --- | --- |
| Lost create response after commit | The API returned 201 to the relay, but the CLI exited 125 with a transport diagnostic and no ID. Token `d432dfb67740429fa97517c130ae7829` recovered one created container, `6a1fe5b13a3d1067040c3b2038bf2bf4ca23ea0aa4f80e133aef74e0e3fc1830`, which was verified and removed. |
| Disconnect before create reaches the API | The client was killed while the relay held the request. The token query was empty. After relay release, the backend returned 201 and a fresh lookup recovered created container `64caff70622c2b067fae19c12926ae05b2b11949ecb25dd80b85109276bea01d`. |
| Disconnect before start reaches the API | Inspection at the deadline still showed `created`. After relay release, the API returned 204 and `416f740f3154aee2485ef2a800a787a44f177551b5adf21676d784d818486fbf` was running. A separate exact-ID cleanup removed it. This cancellation case used detached start. |
| Cleanup backend unavailable | A missing API socket produced exit 125 and a connection diagnostic. Backend-local inspection confirmed the verified container was still present. |
| Delayed cleanup dispatch | A new CLI invoked forced removal with a one-second stop grace period and an ID filter. At its deadline the ID still existed. After forwarding the held DELETE, the API returned 200 and a separate query showed absence. |
| Lost cleanup response after commit | The API returned 200 to the relay. At the caller deadline the ID was already absent. The caller got no acknowledgment. |

The probe uses a separate backend-local anchored ID filter and a bounded CLI call after launch failures, exits, and cancellations. The connected remote cleanup controls show outcomes when the target stays stable through selection. The remote CLI first lists by ID, then sends a positional DELETE. The [Service selector experiment](podman-mutations.md#remote-selection-and-execution) shows that the second request can hit a replacement named with the original ID. A backend-local anchored filter avoids that fallback in the tested cases.

### Client open decisions

- Decide in [#25](https://github.com/ogobrecht/apc/issues/25) which diagnostics permit a suffix retry, when an invocation token is sufficient for recovery, and how APC reports unknown or still-pending operations.
- Verify Client launch and cleanup on native Windows. Follow up on terminal interrupts, detach, delayed startup, and ambiguous cleanup on the selected Podman machine connections.
- Verify launch observation during rapid exit with automatic removal and races in event subscription or polling. Exercise APC's subprocess and lifecycle behavior after the implementation decisions, including reporting cleanup errors while preserving a known nonzero workload status.
