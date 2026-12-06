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

## Whole-pod race window

The probe models the interleaving deterministically. It checks the original pod ID, ownership labels, and expected membership, including infra. For the Client case it also checks that the Client is inactive. A separate Podman invocation then changes the same pod before another invocation mutates it by ID. The outcomes are for that ordering.

| Change after the final check | `podman pod restart "$pod_id"` | `podman pod rm "$pod_id"` |
| --- | --- | --- |
| An unlabeled container joins the pod in the created state. | Exit 0. Podman started the late member. | Exit 0 without force. Podman removed the late member. |
| A correctly labeled, previously inactive Client starts. | Exit 0. The Client remained running with a new start timestamp. | Without force, exit 125. The Client remained running with its original start timestamp, and a stopped sibling was removed. A subsequent forced removal stopped and removed the Client and the rest of the pod. |

In v4.3.1, restart and removal acquire Podman's pod lock and read membership within the mutation. Adding a container to the pod also takes that lock, so the member set at mutation time includes additions committed before the lock was acquired. Podman takes individual container locks for state changes, and a direct container start uses the container lock. The CLI has no precondition tying either pod mutation to the member IDs or Client states observed by a previous inspection. Restarts and removals can partially succeed. APC's lifecycle lock coordinates cooperating APC commands, including Client launch. Direct Podman commands can run between APC's final inspection and its mutation. [Pod restart](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/pod_api.go#L453) · [Pod removal lock](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/runtime_pod.go#L30) · [Removal traversal](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/runtime_pod_common.go#L178) · [Member registration](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/runtime_ctr.go#L560) · [Container start](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/container_api.go#L85) · [Pod dependency traversal](https://github.com/podman-container-tools/podman/blob/v4.3.1/libpod/container_graph.go#L195)

## Remaining verification

- Repeat on current releases, including their default local database backend and the default macOS and Windows Podman machines. Verify selectors, return values, and race behavior through the remote CLI used by those machines.
- Determine whether supported backends expose an exact-ID selector for whole-pod actions and whether APC can reliably detect disappearance after Podman selects the target, including with force.
- Determine how whole-pod operations can meet APC's membership and running-Client rules under direct Podman races. This probe exercises changes between CLI invocations. It leaves timing within the mutation, including a Client starting during dependency traversal, to follow-up work.
