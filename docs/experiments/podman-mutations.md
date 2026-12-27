# Podman mutation targets and whole-pod races

[Issue #7](https://github.com/ogobrecht/apc/issues/7), part of [PRD #1](https://github.com/ogobrecht/apc/issues/1), investigates the [lifecycle coordination requirements](../implementation.md#lifecycle-coordination).

## Reproduce the probe

Use Bash, jq, GNU tar, a statically linked BusyBox for the host architecture, and local rootless Podman. Run from the repository root.

```sh
bash docs/experiments/probe-podman-mutations.sh /path/to/static/busybox podman
```

The [probe](probe-podman-mutations.sh) creates a fresh VFS store and run root, checks that Podman selected them, and imports a synthetic sleep workload. Pods use `--network=none` and publish no ports. The probe creates and deletes resources only in this store. It prints each mutation's arguments, output, and exit status, and checks container IDs, membership, state, and start timestamps. It removes the private store on success and prints its path for inspection on failure.

The recorded run used Debian 12 arm64, kernel `6.12.13-200.fc41.aarch64`, Podman 4.3.1 (Debian `4.3.1+ds1-8+deb12u1+b3`), conmon 2.1.6, crun 1.31, netavark and VFS. It used the local CLI without an API server. The Linux sandbox allowed a single UID/GID mapping and required cgroups disabled for the workloads (`cgroups = "disabled"` under `[containers]` and `cgroup_manager = "cgroupfs"` under `[engine]` in the probe's `containers.conf`). To reproduce those mount and UTS workarounds, use the same local setup and run:

```sh
APC_PROBE_SANDBOX=1 bash docs/experiments/probe-podman-mutations.sh \
    /path/to/static/busybox podman --runtime /path/to/crun
```

Sandbox mode uses the host UTS namespace and mounts empty read-only directories over `/proc`, `/dev/pts`, and `/sys/fs/cgroup` in the probe pods. The workload and Podman still run through the real OCI runtime.

## Named Service selectors on Linux

[Issue #31](https://github.com/ogobrecht/apc/issues/31) follows up on [issue #24](https://github.com/ogobrecht/apc/issues/24). The [Service selector probe](probe-podman-service-selectors.py) uses uniquely labeled, standalone containers to isolate the container selectors used for named Service operations.

Run on Linux with Python 3, a static BusyBox for the host architecture, a local Podman executable, and the standalone Podman remote client.

```sh
python3 docs/experiments/probe-podman-service-selectors.py \
    /path/to/static/busybox /path/to/podman /path/to/podman-remote \
    > service-selectors.log 2>&1
```

The probe checks that the engine is rootless and using the allocated VFS and run roots, then starts an API service on a Unix socket in the same private directory. It records full selectors, stdout, stderr, exit statuses, and the actual IDs, states, and start timestamps before and after each operation. It removes the private store on success and prints its path at startup for inspection on failure.

The recorded run used Debian 12 arm64, kernel `6.12.13-200.fc41.aarch64`, Podman 6.2.1 for the local engine, remote client, server and API, SQLite, VFS, crun 1.31, conmon 2.2.1, and netavark. Every container used `--network=none` and published no ports. The sandbox used a single UID/GID map. For this environment, pass `--sandbox` and point `CONTAINERS_CONF_OVERRIDE` at a private `containers.conf` with `cgroups = "disabled"` and `default_sysctls = []` under `[containers]`, plus `cgroup_manager = "cgroupfs"` and `lock_type = "file"` under `[engine]`. Sandbox mode uses host UTS, masks `/proc` and `/sys/fs/cgroup` with empty directories, and bind mounts the Linux sandbox's `/dev/pts` to allow a real container PTY. [Linux engine bundle](https://github.com/mgoltzsche/podman-static/releases/tag/v6.2.1) · [Standalone remote client](https://github.com/podman-container-tools/podman/releases/tag/v6.2.1)

### Results before command selection

The local engine and API client agreed when the original had already disappeared before the command began. In the table, `O` is the verified full ID, and each replacement was checked by its own full ID. For positional start, stop, restart and forced removal, successful CLI stdout was `O` plus a newline, including when the operation hit a replacement. Stderr was empty on those successes.

| Positional selector `O` | Original exists | Original missing, with no replacement or one reusing its ordinary name | Replacement named `O` |
| --- | --- | --- | --- |
| `container start` | 0. Created to running, start time set. | 125, empty stdout, missing-container error. | 0. Created to running, start time set. |
| `container stop --time 1` | 0. Running to exited, same start time. | 125, empty stdout, missing-container error. | 0. Running to exited, same start time. |
| `container restart --time 1` | 0. Running with a new start time. | 125, empty stdout, missing-container error. | 0. Running with a new start time. |
| `container rm --force --time 1` | 0. Original removed. | 0, both streams empty. | 0. Replacement removed. |
| `exec -i` | 42, fixture output from the original, state and start time unchanged. | 125, empty stdout, missing-container error. | 42, fixture output from the replacement, state and start time unchanged. |

The same-name replacements kept their state and start time. As the sole selector on start, stop, restart, and forced removal, `--filter 'id=^O$'` reported `O` on a successful mutation. All three absent-original cases returned 0 with empty stdout and stderr. Replacements kept their state and start time. Adding the invalid filter `apc-unknown=fail` returned 125, empty stdout, and `Error: apc-unknown is an invalid filter` on stderr in both modes. These results distinguish an empty selection, a reported operation, and a backend rejection. There is a further distinction for local forced removal: the 6.2.1 engine can suppress disappearance errors after selection and still report the selected ID. That interleaving inside a local invocation was checked in source. [Local selection](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/abi/containers.go#L59) · [Local removal report](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/abi/containers.go#L541-L554)

Both exec CLIs reject `--filter` with 125, empty stdout, and `Error: unknown flag: --filter`. With `-i`, the BusyBox fixture received `spaces * ; $(echo expanded) --flag` as one argument and `pipe input` on stdin. Stdout printed the container marker and both values literally. Stderr contained `separate stderr`, and the CLI returned the command's status 42. A separate `-t` check with the client streams redirected verified that all three container descriptors were terminals. Both fixture output lines arrived on stdout, stderr was empty, and the CLI returned 43.

### Remote selection and execution

For each filtered mutation, a private Unix-socket relay let the real API service complete `GET /libpod/containers/json` with the anchored ID filter and return the original in its response. The relay held that response while the probe removed the original and created a container named `O`. Once the client received the response, its next request addressed `/libpod/containers/O` by path and included no filter. The service resolved that value as a name and hit the replacement. Every CLI exited 0 with empty stderr.

| Action | Mutation after the list | CLI stdout | Replacement observed by its own ID |
| --- | --- | --- | --- |
| Start | `POST …/O/start`, HTTP 204 | Original ID | Created to running, start time set. |
| Stop | `POST …/O/stop`, HTTP 204 | Original ID | Running to exited, same start time. |
| Restart | `POST …/O/restart`, HTTP 204 | Original ID | Running with a new start time. |
| Forced removal | `DELETE …/O?force=true…`, HTTP 200 | Replacement ID | Running to absent. |

| Action | Original ID | Observed replacement ID |
| --- | --- | --- |
| Start | `12bb4c6e07fa0db65f85ce600e68b993786758367778e567ade2c6092e70987e` | `c27bc6ffdbd176fc4e24114f0cd24e367328e4f28598088704cfb4b71a6e36d8` |
| Stop | `d0d6ca6f644af6cb7ae7552c92752d5f7f97b86be3137695ec13c7967ac50565` | `7ae4576f11e9f442b8fbbb00e7b3fb0c5830839bb881198215ed7eab67099dcd` |
| Restart | `8512dd3a1826096f2f2708de75514645695f38b33cf66fd162133dc105be11ed` | `f87d26d437274e103e41eacab9fd660868c0803d611bf242ccd8c1e189446c11` |
| Forced removal | `17b5d82a4b8f1e40cdf03ef7b7a7f81b4ccfe86be13ab51dc61cd1aaf93688d6` | `bc419749c3050dde2990b0cca348ded0ad4a8cfcb667ee3742feaab60490f00c` |

The released stop, restart and remove API routes accept a name or ID and expose no exact-ID precondition. Container prune rejects the ID filter with HTTP 500 and only works on inactive containers. The local CLI on the backend host passed the anchored-filter matrix for stop, restart and removal on the same store. Invoking that CLI through `podman machine ssh` is a possible transport for a machine backend. Binding the selected connection to the same guest account and store requires native checks. An equivalent transport for arbitrary remote connections is unresolved. [Remote client selection](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/tunnel/helpers.go#L23-L44) · [Remote mutation client](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/tunnel/containers.go#L142-L319) · [API routes](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/api/server/register_containers.go) · [Prune filters](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/filters/containers.go#L328-L349) · [Machine SSH](https://docs.podman.io/en/v6.2.1/markdown/podman-machine-ssh.1.html)

The Service start adapter in [`internal/podman/start.go`](../../internal/podman/start.go) checks the selected ID against stdout. The traced remote start returned exactly that ID even though the replacement started, so the existing check would report success. The project lifecycle lock coordinates cooperating APC commands and does not prevent the direct Podman interleaving. The remote start contract remains open. [Remote start client](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/tunnel/containers.go#L798)

### Remote exec sessions

The remote CLI starts the issued session immediately after exec creation. The API offers a separate check between those steps. The probe created a session with `POST /libpod/containers/O/exec` (201), read its `ContainerID` from `GET /libpod/exec/<session>/json` (200), then started the verified session by session ID (200). The detached command wrote a marker in the original. A second verified session returned 404 when started after the original disappeared. The backend retrieves the session's container by its stored ID, without a name lookup at start. [Remote exec client](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/tunnel/containers.go#L630-L675) · [Exec handlers](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/api/handlers/compat/exec.go) · [Session lookup](https://github.com/podman-container-tools/podman/blob/v6.2.1/libpod/runtime_ctr.go#L1335-L1347)

After the swap, submitting the original ID created a session on the replacement. Its inspected `ContainerID` was `0eb71c2b5f5fd4aa79babc48a4bcf3088b61b5d174f1ca161231807044b6d0be`, distinct from the original `e86800011ec4a116613b3c2ede7b99a1abc285de7ac7ef9c44db14ee2d5c4807`. The probe discarded the session by session ID (200, then inspect returned 404). The marker was absent and the replacement's running state and start time were unchanged. This check can gate process execution. Exec creation itself still writes session metadata on the replacement before the check. The candidate relies on API support for inspecting and removing sessions, and it has only been tested for detached execution. Attached streams, terminal behavior, cleanup after lost responses, and whether creating a session on the replacement is acceptable remain open for APC. [Session registration](https://github.com/podman-container-tools/podman/blob/v6.2.1/libpod/container_exec.go#L204-L241)

### Named Service open decisions

- Keep the implementation dependencies under #24 in place. Native macOS and Windows runtime verification stays with the maintainer under #24. Verify selectors on the actual client/server pairs and settle supported remote behavior before implementing named stop, restart, removal, or Service exec.
- Verify default rootless networking on an unrestricted Linux host as part of the wider runtime baseline. The selector probe uses `--network=none`.

## Verified IDs and name reuse

| Command | Existing verified target | Vanished target, both with and without a replacement using the original name |
| --- | --- | --- |
| `podman container start "$cid"` | Exit 0. Service became running. | Exit 125 with a missing-container error. |
| `podman container stop --time 1 "$cid"` | Exit 0. Service exited. | Exit 125 with a missing-container error. |
| `podman container restart --time 1 "$cid"` | Exit 0. Started an exited service and changed the start timestamp on a running service. | Exit 125 with a missing-container error. |
| `podman container rm "$cid"` | Exit 0 on an inactive service. A running service required `--force`. | Exit 1 with a missing-container error. With `--force`, exit 0 and no removal ID. |
| `podman pod restart "$pod_id"` | Exit 0. Started the pod and its service. | Exit 125 with a missing-pod error. |
| `podman pod rm "$pod_id"` | Exit 0 on an inactive pod with members. `--force --time 1` removed a running pod and its containers. | Exit 1 with a missing-pod error. With `--force`, exit 0 and no removal ID. |

The ordinary same-name replacements kept their original IDs and states. A different case arises when a new resource's **name is the old resource's full ID**. Podman accepted these names and the positional ID commands targeted the new resources. The probe started, stopped, restarted, and forcibly removed the substitute container, and restarted and forcibly removed the substitute pod. The v4.3.1 BoltDB lookups try the full ID before trying the same input as a name. [Container lookup](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/boltdb_state_internal.go#L1028) · [Pod lookup](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/boltdb_state.go#L2159)

All four service commands also worked with `--filter "id=^${cid}$"` as the sole selector. The anchored filter matches the actual container ID. When a replacement used the vanished ID as its name, each filter command exited 0 with empty stdout and left the replacement untouched, including with forced removal. A caller using this selector needs to detect an empty result as a failure after successful preflight. The tested pod restart and removal commands have no corresponding filter flag. [Local selection path](https://github.com/podman-container-tools/podman/blob/v4.3.1/pkg/domain/infra/abi/containers.go#L37) · [ID filter](https://github.com/podman-container-tools/podman/blob/v4.3.1/pkg/domain/filters/containers.go#L17)

## Native macOS named Service selectors

[Issue #24](https://github.com/ogobrecht/apc/issues/24) repeated the named operations with the native arm64 Podman 6.2.1 client on macOS 26.7.3 and an existing rootless `applehv` machine running the Linux arm64 Podman 5.4.2 server. Each operation used a separate labeled BusyBox sleep container with networking disabled. After checking the original target, the probe removed it and tested an absent target, a replacement named after the original container, and a replacement named after the original container's full ID. Replacement state and start time were compared by its own ID. Cleanup removed the labeled fixtures.

| Operation | Exact filter with original present | Exact filter after original removal | Positional old ID with the ID-as-name replacement |
| --- | --- | --- | --- |
| `container stop --time 0` | Exit 0, original ID, container exited. | Exit 0, empty output, replacement untouched. | Exit 0, printed the input, stopped the replacement. |
| `container restart --time 0` | Exit 0, original ID, container running. | Exit 0, empty output, replacement untouched. | Exit 0, printed the input, changed the replacement's start time. |
| `container rm --force --time 0` | Exit 0, original ID, container removed. | Exit 0, empty output, replacement untouched. | Exit 0, printed the input, removed the replacement. |
| `container exec` | Exit 125, unknown `--filter` flag. | Same flag error. | Exit 0, emitted the marker from the replacement. |

The filter was `--filter "id=^${cid}$"`. With no replacement or one reusing only the original name, positional stop, restart, and exec returned 125 with a missing-container error. Forced positional removal returned 0 with empty output. With a nonexistent backend socket, all four operations exited 125 with a connection diagnostic. Exit 125 alone does not distinguish an absent container from a backend failure. A positional exec on the available original passed piped stdin, separated stdout and stderr, propagated exit 17, and allocated a terminal with `-it`.

A separate trace with the same macOS CLI and a disposable Unix-socket stub showed that filtered stop, restart, and removal each issue a filtered container-list request followed by an individual mutation addressed by the selected ID. The live checks exercise replacement before the list, so they do not establish protection if the replacement appears between those two requests. The output ID is insufficient as proof of which container was affected because the positional collision cases printed the old input. Keep the remote mutation and exec prerequisites open while looking for an operation that binds selection to execution. Check the same behavior on current local Linux and native Windows separately. [Podman 6.2.1 remote implementation](https://github.com/containers/podman/blob/v6.2.1/pkg/domain/infra/tunnel/containers.go#L142)

### Guest-local mutations and attached exec on macOS

On the same macOS 6.2.1 client and rootless applehv 5.4.2 server, `podman machine ssh podman-machine-default` reached the user associated with the selected API socket (guest UID 501). The remote CLI and the guest-local `podman --remote=false` reported matching graph roots and run roots. A container created through the selected remote connection was visible by its full ID to the guest-local CLI.

Through machine SSH, guest-local start, stop, restart, and forced removal each affected the intended fixture and returned its full ID when invoked with the anchored ID filter. For each action, the same filter returned empty stdout with the original absent, with a replacement using the original name, and with one named after the original full ID. The replacements retained their state and start time. This verifies the candidate transport on the selected rootless machine. Matching other selected connections to their guest accounts and stores still needs verification.

The guest API also supported attached execution after session verification. The probe created a session, inspected its `ContainerID`, and started it by session ID through an HTTP upgrade. Without a TTY, the process received the input line and returned stdout and stderr in distinct stream frames. With a TTY, the process verified all three descriptors were terminals and returned both markers in the terminal stream. Both sessions reported exit status 17 and the session removal endpoint returned 200.

After the verified original disappeared, starting its old session returned 404. Creating a session using the vanished container ID after an ID-as-name replacement existed returned the replacement's actual ID on inspection. The probe removed the mismatched session without starting it. Subsequent session inspection returned 404 and the replacement had no command marker. Session creation still registers metadata before APC can verify the target. Whether that is acceptable, cleanup after lost responses, APC's own signal and terminal handling, and Windows runtime verification remain open.

## Whole-pod race window

The probe models the interleaving deterministically. It checks the original pod ID, ownership labels, and expected membership, including infra. For the Client case it also checks that the Client is inactive. A separate Podman invocation then changes the same pod before another invocation mutates it by ID. The outcomes are for that ordering.

| Change after the final check | `podman pod restart "$pod_id"` | `podman pod rm "$pod_id"` |
| --- | --- | --- |
| An unlabeled container joins the pod in the created state. | Exit 0. Podman started the late member. | Exit 0 without force. Podman removed the late member. |
| A correctly labeled, previously inactive Client starts. | Exit 0. The Client remained running with a new start timestamp. | Without force, exit 125. The Client remained running with its original start timestamp, and a stopped sibling was removed. A subsequent forced removal stopped and removed the Client and the rest of the pod. |

In v4.3.1, restart and removal acquire Podman's pod lock and read membership within the mutation. Adding a container to the pod also takes that lock, so the member set at mutation time includes additions committed before the lock was acquired. Podman takes individual container locks for state changes, and a direct container start uses the container lock. The CLI has no precondition tying either pod mutation to the member IDs or Client states observed by a previous inspection. Restarts and removals can partially succeed. APC's lifecycle lock coordinates cooperating APC commands, including Client launch. Direct Podman commands can run between APC's final inspection and its mutation. [Pod restart](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/pod_api.go#L453) · [Pod removal lock](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/runtime_pod.go#L30) · [Removal traversal](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/runtime_pod_common.go#L178) · [Member registration](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/runtime_ctr.go#L560) · [Container start](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/container_api.go#L85) · [Pod dependency traversal](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/container_graph.go#L195)

## Native macOS pod targeting and membership

[Issue #25](https://github.com/ogobrecht/apc/issues/25) repeated the pod checks with the native macOS 6.2.1 CLI and the rootless applehv 5.4.2 server. Disposable BusyBox pods used no networking or published ports.

- Container creation by the full live pod ID joined the expected pod. Once that pod was removed, creation by the old ID failed with exit 125. Once a replacement used the old ID as its name, the same selector joined the replacement.
- Positional pod restart started a member of the ID-as-name replacement. Unforced pod removal removed an inactive ID-as-name replacement. Guest-local pod restart through machine SSH also started the ID-as-name replacement. The macOS CLI exposed no filter option for either pod command.
- After the probe recorded membership, it added an unrecognized container in the created state. Restart started the late member, and unforced removal removed it in a separate run. Both commands exited 0.
- After the probe confirmed a Client was inactive, a separate invocation started it. Whole-pod restart returned 0 and changed the Client's start time. In the removal case, unforced removal returned 125, preserved the running Client and its start time, and removed the inactive sibling.

These results reproduce two independent gaps. A positional pod ID can select a replacement. Even with the original pod, a direct Podman operation can change the members or Client state between APC preflight and the mutation. An APC lifecycle lock can order cooperating calls, while both direct interleavings remain open for the lifecycle design. [Client launch results](podman-client.md#native-macos-client-probe)

## Current Linux whole-pod verification

[Issue #34](https://github.com/ogobrecht/apc/issues/34) repeats these experiments on rootless Podman 6.2.1 using both the local engine and its matching standalone remote client against the private Linux API service. See the [reproduction command and environment](podman-client.md#current-linux-client-verification). Observations use the backend CLI and actual IDs, including when a command prints a selector. The local CLI on the backend host is the Linux equivalent of a guest-local invocation.

| Full pod ID supplied to CLI | Live original | Absent original, including ordinary name reuse | Replacement named with the vanished full ID |
| --- | --- | --- | --- |
| `create --pod ID` | 0 and Client full ID. Inspect shows membership in original. | 125, empty stdout, no such pod. | 0 and Client full ID. Inspect shows membership in replacement. |
| `pod restart ID` | 0 and original full ID. Infra starts. | 125, empty stdout, no such pod. | 0 and replacement's actual full ID. Replacement infra starts. |
| `pod rm ID` on the inactive original, `pod rm --force --time 1 ID` for disappeared targets | 0 and original full ID. Original removed. | 0, empty stdout and stderr. Ordinary name replacement untouched. | 0 and replacement's actual full ID. Replacement removed. |

The local and remote results agreed. For example, remote `create --pod 43e8a7d0ca870335763d4812cbd9169e4a8a5211f77cbfdd2d347556e864c7d9` returned `7cf4ad3a12b706782448495a0f3d895ad864208ba260142f124cf3cf3f522e83` after the ID-as-name swap. Its inspected pod ID was `42471ff76c2c0d5d3a6a0d5382dfd0ef9441f32b5e9e044b9d46235c938bf485`. The original remained absent.

The raw Libpod API repeated the ID-as-name swap. A filtered pod list returned the original when it existed and `[]` after replacement. Container create with the old ID in the `pod` field returned 201, and inspection showed the replacement's actual ID. Both POST restart and DELETE removal returned HTTP 200 and affected the replacement even when supplied the same anchored `filters` query. The vanished selector was `b8f16edf83adf8c2a953979278d5125361daffbcb3c38ac7782be06086674441`, and the two mutation responses returned `57529bb57c5f4038b792b6a100109c179fa8fe7251e814763359b0fea5dc0552`.

An exact pod list filter can establish which pod exists at observation time. The released create spec uses `LookupPod` for the supplied `pod` value, and the pod restart and removal handlers do the same for their path argument. The local restart and removal CLI uses that lookup too. The SQLite runtime has a separate `GetPod` method that accepts an exact ID, but the tested CLI and Libpod routes do not expose it as a selector. A pod ID file supplies the positional value for removal. A list followed by a mutation leaves a lookup window. A post-create membership check can prevent APC from starting a Client in the wrong pod, after creation has already attached it there. [Create spec resolution](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/specgen/generate/container_create.go#L71) · [Pod routes](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/api/server/register_pods.go) · [Libpod handlers](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/api/handlers/libpod/pods.go#L239) · [Local selection](https://github.com/podman-container-tools/podman/blob/v6.2.1/pkg/domain/infra/abi/pods.go#L23) · [Exact runtime lookup](https://github.com/podman-container-tools/podman/blob/v6.2.1/libpod/runtime_pod.go#L51) · [Pod ID file](https://github.com/podman-container-tools/podman/blob/v6.2.1/cmd/podman/pods/rm.go#L75)

| Change committed through the local backend CLI after final inspection | Local and remote pod restart | Local and remote pod removal |
| --- | --- | --- |
| An unrecognized container joins in the created state | Exit 0 and the pod ID on stdout. Podman started the late member, sibling, and infra. | Exit 0 and the pod ID on stdout without force. All members and the pod disappeared. |
| A previously inactive labeled Client starts | Exit 0 and the pod ID on stdout. The Client remained running with a changed start time, and the sibling started. | Exit 125 without force, empty stdout, and removal errors on stderr. The running Client and infra stayed up. The stopped sibling was already gone. Forced removal then removed the pod and its remaining containers. |

For the remote partial removal, pod `09f3cd1e64ba8939536ade12c0131e7326d212ab0d59ebb74fc99ccc1489ce2d` kept Client `768920de1864aa01e99165c610f8792e378115b522af74c365646daf0a27af32` with its original start time `2026-12-12T19:46:24.120783198Z`. The ID query for stopped sibling `472658a44c6a392968d8c1029b52264b0952fd6410591a56522d49fdeca70c47` then returned empty output with exit 0.

The pod mutation API offers no membership or running-Client precondition. A backend operation would need to select the exact pod and validate membership and Client state while preventing pod registration and individual Client starts from invalidating the checks. The restart and removal code reads membership inside the pod lock. Direct Client start uses the container lock. A check under the pod lock alone would therefore leave a Client start race. Serializing every writer at the backend would change the deployment assumptions. Replacing pod operations with per-container actions could reduce the affected scope, but would need new semantics for concurrent starts, dependency order, infra handling, and partial success. An APC-only lock and a last-moment inspection still leave the direct Podman ordering exercised here. [Pod restart](https://github.com/podman-container-tools/podman/blob/v6.2.1/libpod/pod_api.go#L450) · [Pod removal](https://github.com/podman-container-tools/podman/blob/v6.2.1/libpod/runtime_pod_common.go) · [Direct container start](https://github.com/podman-container-tools/podman/blob/v6.2.1/libpod/container_api.go)

### Whole-pod open decisions

- The first release requires exclusive lifecycle access. APC rechecks the verified pod, members, and Client launches under its project lifecycle lock before calling Podman with the full pod ID. Consult the [lifecycle contract](../cli-contract.md#lifecycle-rules) for the restrictions on other Podman writers.
- Investigate a backend operation that can enforce exact identity, membership, and Client state in the presence of direct Podman changes.
- Verify APC whole-pod operations on native Podman machines. The [native macOS probe](#native-macos-pod-targeting-and-membership) exercised Podman selection, late members, and Clients started after inspection. [Issue #35](https://github.com/ogobrecht/apc/issues/35) tracks the native Windows checks required for `1.x.x` releases.
