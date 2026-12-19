# Architecture and implementation requirements

## Architecture and technology

- Go, Cobra, TOML specifically via `github.com/pelletier/go-toml/v2`, standard-library `encoding/json` for JSON serialization, Bubble Tea/Bubbles/Lipgloss for the TUI, and standard-library certificate primitives. Export the data parsed by `go-toml/v2` as-is, as specified in [configuration](configuration.md#apcjson).
- Prefer standard-library capabilities before adding a dependency; choose maintained, permissively licensed dependencies.
- Keep `cmd/apc/` to the entry point.
- Keep platform-specific paths, permissions, process handling, and certificate trust-store behavior behind small, testable abstractions. Linux, macOS, and Windows support is required for the first release, including default Podman machines on macOS and Windows. Support rootless Podman on Linux; rootful Podman is outside the initial support guarantee. Use the selected local connection without silently switching modes; arbitrary remote connections are outside the initial support scope. Bind mounts must work for documented, machine-accessible host paths on all three platforms.

### Suggested packages

| Package | Responsibility |
| --- | --- |
| `internal/cli` | Thin Cobra adapter over `service`. Register built-in and custom commands, handle arguments and flags, and render results. Handle help fallback and supply the reserved command names for configuration validation. |
| `internal/tui` | Thin Bubble Tea adapter over `service` for the dashboard. |
| `internal/config` | Keep discovery, parsing, validation, and export behind one loading entry point and keep configuration types here. The loader owns the original parsed TOML and returns validated runtime configuration only after publishing `apc.json`. |
| `internal/service` | Coordinate lifecycle operations, ownership and drift checks, dashboard queries, and custom command execution. Keep operation results here and start custom command orchestration in `commands.go`. |
| `internal/podman` | Own all Podman CLI interaction and Podman inspection types. |
| `internal/projectstate` | Own project identity, state validation, atomic publication, and cancellable locking. See [project state](#project-state). |
| `internal/certs` | Manage certificate generation, replacement, and trust-store installation. Keep platform-specific trust-store adapters and certificate recovery here. |
| `internal/downloads` | Manage fetching, archive extraction, managed output replacement, and interruption recovery. |

Config validation detects overlapping outputs. Certificate and download workflows recheck path safety before replacing outputs. Extract a small internal package when these workflows have a concrete path operation to share.

Use the Cobra adapter's built-in command inventory for registration and for the reserved names supplied to the configuration loader. Include Cobra's `help` and `completion` in that inventory so configuration validation can enforce the same names without depending on Cobra.

## Podman and networking

- Podman pods share a network namespace. Services communicate through `localhost:<port>`; do not introduce service-name networking or separate namespaces by default.
- Publish ports only when the host or external tools need direct access.
- Collect port mappings from all configured services and clients and publish the combined list on the pod during pod creation.
- All Podman interaction belongs in `internal/podman/`. Use the Podman CLI via `exec.CommandContext` with sensible timeouts. Service exec also uses the Podman API to verify and attach by session ID.
- Capture stdout, stderr, and exit status. Surface useful stderr and identify failed commands. Prefer machine-readable output where available.
- Complete the same Service selection and verification for logs as for inspection before starting any log process. Run one Podman log process per verified container ID so Services can stream concurrently, including on Podman machines. Keep Podman's stdout and stderr on their respective output streams and serialize complete lines within APC. A failure ends the remaining log streams. A snapshot has a five-minute per-process timeout, and follow runs until the streams end, fail, or are cancelled.
- Unit tests use fakes and never invoke Podman. Integration tests requiring Podman are clearly marked and skipped when unavailable.

The [two-Service workflow check](experiments/two-service-localhost.md) covers
pull, start, repeat start, pod and Service inspection, and logs with a
Download-backed bind and a request over the shared pod loopback.

## Project state

- Store project identity, ownership records, and recovery records in the versioned internal JSON file `.apc/state.json` in the config directory. Ignore `.apc/` in git. The project state module owns identity, state validation, locking, and publication. Download and certificate workflows own the meaning of their records and the recovery of their outputs.
- Reading state never initializes it. Report missing state separately from unreadable or corrupt state. Initialize only when the caller determines it needs persistent state and can proceed without adopting existing resources. Help and validation do not initialize state.
- Generate a random 128-bit project ID encoded as lowercase hexadecimal. Generate it independently of the project configuration and keep it out of `apc.json`. Moving a project with its state preserves its identity. Copies that include `.apc/` share the copied identity but have independent state files. A fresh checkout or independent copy without state receives a new ID at initialization. Losing state gives APC no authority to adopt existing resources.
- Validate required fields, including the project ID, for supported state versions before returning records. If the file exists but cannot be read, parsed, or validated, fail operations that require state and identify the file and error. For an unsupported version, report the version and preserve the file. Explain that a newer APC may be needed for future versions. Use only explicit, tested migrations and preserve identity and ownership records. Help and validation remain usable.
- Serialize competing writers to the same state file, including access through alternate paths. Under the state lock, re-read and validate the latest state before deciding whether to initialize or update it. Concurrent initialization yields one persisted project ID. Read-only callers can read the last complete published snapshot during an update. Decisions that authorize changes use state read under the locks required for the operation.
- Hold the state lock across full certificate generation and download or extraction replacement operations. Workflows can publish intermediate recovery records and later record completion under the same lock. If the operation fails after an intermediate publication, keep the published record for recovery.
- Publish state atomically as JSON indented with two spaces. After a failed or interrupted write, use the last complete published state, including any recovery records it contains. Temporary files do not establish that an update was published.
- Bound the wait for the state lock and allow cancellation, including `Ctrl+C`. A waiter that is cancelled or times out reports the failure and exits the guarded operation before changing managed resources. A live owner retains the lock until release. An interrupted owner's lock becomes available when its process exits.

The internal version 1 snapshot has required `version` and `project_id` fields and optional `ownership` and `recovery` objects. Each object maps a workflow key to that workflow's JSON record. Field names and workflow keys must represent valid Unicode so reading and republishing a snapshot preserves the keys. Before staging a snapshot, validate the complete JSON document, including the nesting added around individual records. Callers hold the lock while reading, modifying, and publishing a complete record set. Publication checks against the snapshot observed at lock acquisition or the latest explicit read, initialization, or successful publication. An external replacement between preparing records and calling publish therefore cannot become the baseline for those records. To publish an intermediate recovery record, update the current record set and publish it while keeping the lock for subsequent work.

Writers hold an OS lock on the stable sibling `.apc/state.lock` with a ten-second acquisition limit or the caller's earlier deadline. Keep the lock file in place. The state directory and its managed files use their own directory entries, and alternate paths to the project directory use the same lock. Symbolic links at the state directory or files and hard links to the state files are rejected. When APC opens the state directory, it verifies that the open handle matches both the previously inspected entry and the current directory entry before reading a snapshot or opening the lock file. Locked operations check that the open project directory still contains the original state directory and that the state directory still contains the original lock file. Writers stage, sync, and close complete snapshots. Before publishing by same-directory rename, they compare the destination with the bytes, file identity, and metadata from the read, or verify that it is still absent during initialization. They also repeat the directory and lock checks. The OS lock coordinates writers across APC processes. See the [state filesystem verification](experiments/config-filesystem.md#project-state-filesystem-verification).

APC creates a missing lock file exclusively. If another process creates the entry first, APC checks that it is regular and opens it without creation. These open modes prevent a symlink introduced during the open from causing APC to create its target. When opening an existing lock, APC compares the handle with both the inspected entry and the current entry. APC rejects a different regular file substituted between inspection and open. Before each lock acquisition attempt, APC checks that the state directory and lock file still match their directory entries. This lets waiters report a replaced directory or lock while the original owner is still alive. After opening a snapshot, APC verifies that the current entry is a regular file and that the open handle matches the entry observed before or after opening. This rejects a symlink introduced during the open while allowing readers to use a complete snapshot during atomic replacement. Once APC has observed a regular snapshot, a transient disappearance or handle mismatch causes it to recheck the path and retry the open, up to five attempts in total. If the attempts fail, APC reports a read error distinct from missing project state.

Before rename, APC also compares the staged file's identity, metadata, and bytes with the snapshot it wrote. It takes the staged modification time after closing the writing handle because Windows can finalize the timestamp at close. A detected replacement or edit aborts publication and preserves the published snapshot. If the staged file or a previously read snapshot disappears, APC reports a publication failure. Cleanup checks that the staged path still names the file APC created before removing it.

APC verifies the state directory again before a read returns a snapshot or reports missing state from an open directory. Locked reads verify the lock file too. If the lock loses its directory link after inspection, APC reports a changed lock. An open snapshot with zero links can still supply the prior complete snapshot after an atomic replacement. A displacement detected during validation also prevents the lock callback from starting. If the state directory disappears after the lock setup creates it or finds that it already exists, APC reports that the directory changed.

After APC observes or publishes a project identity under a lock, later locked reads report a snapshot change if the snapshot disappears or contains a different project ID. The lock session can refresh records for its original project ID. If APC observes missing state under the lock, it reports an error if a snapshot appears before that session initializes the project. The next lock session can read and validate the published snapshot.

## Pod and container names

- Create project pods with the labels `managed_by=apc` and `apc.project_id=<project ID>`. Obtain the ID according to the [project state rules](#project-state).
- Refuse to manage a same-named pod without the APC label or with a different project identity; do not automatically adopt it, including when state was lost. Report missing or corrupt state when required to manage existing resources. If project identity is lost, explain that the user must remove the old pod directly with Podman before APC creates a new one; do not silently remove or adopt it.
- Label APC-created service and client containers with `managed_by=apc`, `apc.project_id`, `apc.role`, and `apc.name=<configured-name>`. Recognize the infra container by the infra-container ID Podman reports for the verified project pod, rather than requiring APC container labels on it; fail whole-pod operations safely if it cannot be reliably identified. Any other container without matching ownership labels is unrecognized even if its name follows APC's convention. Refuse whole-pod restart or removal when the pod contains unrecognized containers, and identify the blocking containers.
- A correctly labeled container remains project-managed when its service is removed from the config. Whole-pod operations include it; named service commands accept only names in the current config.
- Refuse whole-pod restart or removal while an APC-created ephemeral Client is running, and identify it so its invocation can finish. Refuse whole-pod restart if a verified inactive Client remains because Podman can start it along with other pod members. An inactive, correctly labeled leftover Client may be included in whole-pod removal.
- Treat a container occupying a service's expected name as a conflict if its project or service ownership labels do not match or if membership in the verified project pod cannot be established. Report the conflicting name before changing any selected service. Apply the CLI contract's no-op rules when the pod or selected container is absent.
- Validate names using the patterns and reserved names in [configuration](configuration.md#validation-and-invariants). Prefix every container name with the validated pod name, preserving it as configured.
- Name the infra container with the same prefix and `infra` suffix. For pod `pod-name`, service `db` is `pod-name-db`, and infra is `pod-name-infra`.
- Before creating a client container, check whether its base name exists in Podman. Check all existing containers on the selected Podman backend, including stopped containers and containers outside the project pod. If the base name is occupied, check `-2`, `-3`, and subsequent suffixes in order until a candidate is free. Increment only the generated suffix; for client `sqlcl2`, the first fallback is `<pod-name>-sqlcl2-2`.
- Retry from the next candidate only when Podman confirms a name conflict at creation time. Propagate other lookup or creation errors. Keep this retry under the lifecycle lock because other processes can change Podman's container namespace independently.

## Lifecycle coordination

- Keep ownership classification, lifecycle preflight, operation sequencing, and per-service results together in the project pod lifecycle module in `internal/service`. The Podman adapter in `internal/podman` supplies inspection observations and executes Podman operations.
- Normalize inspection representations only where compatibility testing establishes their equivalence for APC-managed settings. When a managed setting cannot be verified, fail `start` and identify the setting without printing sensitive values. Follow the [CLI drift rules](cli-contract.md#lifecycle-rules) for image references and check order.
- Use a dedicated per-project lifecycle lock across APC processes. Hold it from before lifecycle preflight through the final mutation. If an operation needs both locks, acquire the lifecycle lock first and the project state lock second. This lets `start` fetch and extract missing downloads under the existing project state lock.
- A client-targeted custom command uses the same lifecycle lock during [Client launch](#client-invocation). Whole-pod operations take the lock before checking for running clients.
- Use the verified resource ID for Podman mutations wherever the operation supports it. If that ID disappears, report the failure and preserve completed work. Never fall back to mutating a replacement by name.
- For Service start, stop, restart, and removal, use the anchored full-ID filter with the engine's local CLI. On a Podman machine, run that CLI through machine SSH. Match the selected connection's SSH endpoint and user to exactly one running machine. Verify the guest account and store against the selected connection and confirm that the guest-local CLI sees the same owned container by full ID before mutation. If any check fails, report the failure before mutation. Route the existing Service start adapter through this path on machine backends. See the [native macOS probe](experiments/podman-mutations.md#guest-local-mutations-and-attached-exec-on-macos).
- Immediately before whole-pod restart or removal, recheck membership and client state for the verified pod. Apply the infra, unrecognized-container, unresolved Client launch, and running-Client checks again. Whole-pod commands require exclusive lifecycle access under the [CLI contract](cli-contract.md#lifecycle-rules). The APC lock coordinates cooperating commands. The backend can resolve a positional pod ID as a name and can act on membership changes made outside that lock.
- After those checks pass, invoke Podman pod restart or forced pod removal using the verified full pod ID. Forced removal stops running Services and removes the pod in one backend operation. Preserve named volumes. On backend failure, report the error and inspect the original pod and member IDs for any verified disappearance or state change. Client cleanup reacquires the lifecycle lock after a confirmed Client launch has released it.

### Service stop

Stop holds the lifecycle lock while verifying the project pod, inspecting
all selected Services, and stopping verified active containers. An absent
pod or container and an already-stopped Service each get a successful
per-Service result. A preflight failure prevents all stop mutations.
Podman 6.2.1 requires a paused Service to be unpaused before stop can
succeed. [Podman stop state handling](https://github.com/containers/podman/blob/v6.2.1/libpod/container_internal.go#L1338-L1356)

APC uses the local or guest-local CLI with an anchored full-ID filter and
requires the expected ID in successful output. An empty selection after
preflight is a failure for that Service. APC reports each mutation outcome
and preserves completed stops if a later mutation fails.

### Named Service restart and removal

Both operations hold the lifecycle lock during selection preflight and
mutation. Restart requires every selected container to exist. APC uses
Podman restart for running Services and Podman start for stopped Services.
Podman start can also bring up the pod's infra container when it is stopped.
Removal treats absent targets as successful no-ops. It checks for a
container occupying each expected name even if the project pod is absent.

Both commands use the engine-local CLI with the anchored full-ID filter and
require the expected ID in successful output. Forced container removal can
remove running and stopped targets and leaves named volumes untouched.
APC reports each Service outcome and continues with subsequent verified
targets after an individual backend failure.
[Podman restart](https://docs.podman.io/en/v6.2.1/markdown/podman-restart.1.html) · [Podman removal](https://docs.podman.io/en/v6.2.1/markdown/podman-rm.1.html)

### Service startup

APC stores lifecycle lock files in `~/.apc-lifecycle/` under the local OS
account's home directory. The filename comes from the persisted project ID,
so copies of a project under the same account use the same lock even when
their config paths and state files differ. An initialization lock serializes
first starts before an ID is available. The process reserves an ID and holds
its lifecycle lock before preflight, then publishes the ID under the project
state lock only after ruling out adoption. If another state writer publishes
an identity first, APC retries preflight under that identity's lifecycle lock.
The lock wait is bounded to ten seconds or the caller's earlier deadline.
Lock files stay in place and the OS releases the lock when its handle closes.

On rootless Linux Podman 4.3.1 and 6.2.1, the pod's infra configuration
reports effective publish bindings, including expanded ranges and assigned
host ports. An omitted IPv4 host address appears as an empty string on
4.3.1 and as `0.0.0.0` on 6.2.1. Service inspection retains APC's original
create arguments alongside the effective command, environment, and mount
fields. APC checks the original image spelling and compares configured
settings using these observations. It uses the original image ID when it
needs the image's command default. For environment drift, it can establish
the configured values of literal assignments. Bare names and wildcards
depend on the backend's environment and can cause a later start to refuse
the container when it cannot verify those settings. Mount checks use
observed bind paths and volume identities. If a configured option lacks
corresponding evidence, startup reports that it could not verify the option.

Startup uses `podman container start --filter 'id=^<full-ID>$'` and requires
stdout to contain exactly the verified ID. On both tested local Linux engines, a
disappeared ID yielded empty output and APC returned failure. A replacement
named after the disappeared ID stayed in the created state. In each run an
earlier selected Service had already started and remained running. The
Linux checks also covered an all-selection preflight failure caused by
drift in a running Service, concurrent first starts, and concurrent starts
from two copies of a project with the same ID. The copied project waited
before its first Podman call until the original finished its mutation.

On the 6.2.1 remote CLI, Podman lists by exact ID and sends a separate
start request that can resolve a replacement by name. When the original was
replaced after the list, that CLI printed the original ID after starting the
replacement. A stdout check alone would accept this response. The
[remote selector probe](experiments/podman-mutations.md#remote-selection-and-execution)
records the interleaving.

APC checks the selected backend's Podman info before starting a container.
For a machine connection, it matches the local SSH port and user to one
running machine and checks the account against the API socket. In one SSH
session, APC verifies the guest user and UID, compares the guest hostname,
graph root, run root, and rootless mode with the selected backend, and
compares the inspected container's full ID, name, pod ID, and APC ownership
labels with the Service preflight. It then invokes the guest-local filtered
start and requires the expected ID in the output. Linux tests exercise the
route with simulated host and guest commands, including ambiguous machine
and connection metadata, mismatched guest identity, and a vanished target.

The 6.2.1 smoke test pulled a missing selected image from a local registry,
left unselected Service and Client images absent, and used a local Download
as a bind source. When a source disappeared after APC's host check, Podman
rejected the bind and APC reported the backend failure without printing the
path. The Linux sandbox runs used an isolated VFS store and network sandbox
workarounds. The published-port check verified Podman creation and
inspection. Traffic through published ports still needs a runtime check on
a host with Podman's rootless networking prerequisites.

## Downloads and pull

- Keep fetch decisions, extraction, and recovery in the download module in `internal/downloads`. Both `pull` and `start` use this module. Their orchestration owns image pulls, command-wide reporting, and whether to proceed with service startup.
- `apc pull` fetches service and client images plus configured downloads. Invoke Podman image pulls with `--policy=always`, including images tagged `latest`. Process images in sorted reference order and report each result on stdout as soon as its pull finishes, including on failure. Pull failures must fail the command. Pulling images does not recreate the pod or its containers; users are responsible for recreating the pod when they want it to use updated images.
- On every platform, write a newline-terminated announcement to stderr immediately before each Podman image pull. Escape line breaks and control characters in the displayed reference so it fits on one line. This applies to explicit pulls, missing Service images fetched during startup, and missing Client images fetched for custom commands. An image already present on a missing-only path needs no pull announcement.
- Attempt every independent configured image and download even if another fails, report each result, and return nonzero if any fail. Extract a download only when its own prerequisites succeed. Pull each distinct image reference once per invocation and report the configured entries using it.
- Classify download sources according to the [configuration validation rules](configuration.md#validation-and-invariants). Resolve relative local source paths, targets, and extraction destinations against the config directory. When fetching a local source, open it before replacing the target and report missing or unreadable files as source errors.
- Support HTTP and HTTPS downloads and local filesystem sources. Reject unsupported URL schemes.
- By default, reuse an existing regular target file. When `extract_to` already contains a directory, reuse the directory as-is. If the archive is missing in that case, report a warning and skip fetching it. When the destination is missing, extract the existing archive or fetch it first if needed.
- With `fetch_always = true`, `apc pull` fetches the source and, when configured, extracts the newly fetched archive. Existing outputs at `target` and `extract_to` are eligible for replacement even if another tool created them. Warn before replacing either output.
- Before publishing a forced refresh, reject an extraction replacement that would remove a configured local download source or a link that the source path traverses. Check sources across the project against the identities of the destination and its descendant directories so aliases such as Linux bind mounts are detected. Verify that the extraction destination still matches the directory or absence observed before the transfer, and that its parent is still the same directory.
- Check path safety before reuse, replacement, and recovery. Reject unsafe paths, including a symlink at either output path or in its parents, a hard-linked target file, or an extraction replacement that crosses filesystem mounts. Recheck the intended paths and entries immediately before mutation.
- When a download defines `extract_to`, extract the archive into that destination. If every archive entry is beneath the same single top-level directory and that directory name matches the destination directory name, strip that one wrapper directory during extraction so the destination does not contain a duplicated folder level. Otherwise preserve the archive's internal paths.
- Support ZIP and gzip-compressed tar archives (`.tar.gz` and `.tgz`), detecting format from contents and rejecting unsupported or unrecognized archives. Accept regular files and directories only; reject traversal, absolute paths, symlinks, hard links, device files, and other special entries without replacing the previous successful extraction.
- Finish and validate extraction in a temporary sibling directory before moving the old destination aside. Publish the staged directory as a complete replacement and record success only after publication. A failed or interrupted staging attempt leaves the previous successful extraction at its original path.
- Record the intended extraction replacement before moving the existing destination to a backup. On the next run, restore a verified backup before retrying if publication did not occur. If APC verifies that the recorded staged output was published, record success and then clean up the verified backup. If an unexpected occupant prevents verification or restoration, report the conflict and preserve both the occupant and any backup.
- Create missing parent directories for the target before writing it and for the extraction destination before staging.
- Write downloaded files atomically so a failed fetch leaves no partial target and preserves an existing target. Before publishing a refreshed archive, record the intended replacement. Recovery distinguishes an unpublished refresh from a published refresh. If a refresh leaves the new archive and the old extraction in place, the next explicit refresh retries both. Startup reuses an existing extraction after resolving any pending operations.
- A retry starts the transfer from the beginning. For `apc pull` and `apc start`, show progress on stderr for each HTTP(S) or local file transfer. When stderr is a terminal, redraw a single line with the Download name and percentage for a known size or bytes received for an unknown size. Fit each redraw to the terminal's display width, shortening the name and outcome text as space requires. Clear the previous text on each redraw. End the line on success, failure, or cancellation. A successful transfer with a known size ends at 100%, including an empty transfer.
- When stderr is redirected or its terminal width is unavailable at the start of the transfer, print a plain start line and a plain outcome line for each transfer. Reused Downloads and extraction-only operations produce no transfer progress. Report the transfer outcome before any publication warnings or extraction results.
- Never execute downloaded files automatically.
- Before starting, check selected service images and all project downloads; fetch only missing resources and stop clearly on failure. Do not force image pulls or refresh existing downloads, including those marked `fetch_always`. A full start checks all service images. Fetch a missing client image when its custom command is invoked.

The fetch module stages a synced, closed file beside the target and records the intended change under the project state lock. Recovery binds the pending download to its configured name, absolute target path, and parent directory identity. The workflow walks the path through directory handles, requires the directory entries' actual spellings, and rejects symlinks and unexpected hard links.

First publication creates the target with a hard link to the complete staged file so an unexpected occupant cannot be overwritten. Refresh uses same-directory replacement. Recovery verifies the recorded directory identity and compares each candidate's file identity, size, modification time, and SHA-256 digest. If publication occurred, recovery records a new download generation even for identical bytes. If publication did not occur, it retains the earlier generation. A conflict preserves the files and the journal for inspection. An exit before the journal is written can leave a randomly named sibling stage. A retry ignores these unrecorded stages. See [download filesystem verification](experiments/config-filesystem.md#download-publication-verification).

Extraction records the destination directory identity and the archive path, fingerprint, and fetch generation separately from target ownership. It stages the full directory beside the destination, journals the old tree and staged directory identity, then uses renames that reject occupied destinations. A retry resolves that journal before fetching. If it finds the old directory at the verified backup path and publication has not occurred, it restores the backup. If it finds the staged directory at the destination, it records success before cleaning up the backup. Cleanup checks each remaining backup entry against the journal, including after partial cleanup, and reports the backup path if it encounters unexpected content. For earlier journals without a descendant manifest, rollback and cleanup proceed only if the journal recorded an empty backup and the recorded directory is still empty. Recovery reports the path and preserves any backup it cannot verify. An exit before journaling can leave an unrecorded work or stage directory, which a retry ignores. See [extraction filesystem verification](experiments/config-filesystem.md#extraction-replacement-verification).

A rootless Linux smoke test with Podman 6.2.1 pulled a local OCI image and extracted a local download after an earlier image and download failed. The command exited with status 1 and reported all four results. The existing pod and container kept their IDs and states, and a missing Service bind source did not block the pull. Podman 4.3.1 rejects the required `pull --policy=always` flag. The minimum supported Podman version remains open.

## Certificates

- Use one project/pod root CA and one signed leaf certificate for each service explicitly listed in `[certificates]`, with SANs for `localhost`, `127.0.0.1`, `::1`, the service name, and configured SANs. An omitted certificates section requests no leaf certificates.
- `apc certs` creates the project CA even when no leaf certificates are configured.
- Set the X.509 subject Common Name of a newly issued root to `APC project CA (<pod.name>)`. Use the first 47 characters of the configured `pod.name` when it is longer, so the Common Name fits the [64-character X.509 limit](https://www.rfc-editor.org/rfc/rfc5280.html#appendix-A.1). Reuse a valid, owned root after a pod rename or when its Common Name is the legacy `APC project CA`. Evaluate leaf reuse independently of the root's Common Name.
- If existing CA certificate and key material is incomplete, mismatched, or invalid, fail with an explanation. The [manual recovery procedure](#manual-ca-recovery) covers deliberate replacement.
- Record prior CA generation in local state. If both CA files are missing but a prior CA is recorded, fail instead of creating a replacement. Generate an initial CA only when neither file exists and no prior CA is recorded.
- Regenerate a configured leaf using the valid existing CA if its certificate or key is missing, expired, mismatched, or invalid, provided its outputs are safe to overwrite. On `apc certs`, also renew a leaf with 30 days or less remaining and replace a leaf whose original validity period differs from the current 90-day policy. Warn before replacing existing files. Refuse output paths that collide with the CA, another leaf, or unrelated project files.
- Record certificate and key paths created by APC in `.apc/`. Refuse to overwrite an existing output without a matching ownership record, including default and custom leaf paths; report the path and suggest moving it aside or choosing another. If configured leaf paths change, create the leaf at the new paths subject to the same checks, leave old files untouched, and report their paths.
- If CA files exist but local state is lost, refuse to use or replace them automatically and explain the problem.
- For the first release, CA recovery is manual. Explain which old CA files must be moved aside before a new CA can be created; do not automatically remove or replace them or alter the trust store. Once the user has deliberately handled old material, generating and installing a new CA are explicit actions.
- To retire or recover a lost CA, the user must move aside any remaining CA files and explicitly remove its ownership record from `.apc/state.json` before generating a replacement. Never clear the record automatically.
- Set the root certificate validity to 9999 days and leaf certificate validity to 90 days. The [Safari login-keychain probe](experiments/https-trust.md#safari-with-ssl-trust-in-the-login-keychain) accepted a 90-day leaf signed by the 9999-day CA and rejected the previous 9998-day leaf. Verify browser acceptance of the actual generated certificates on supported combinations.
- Use an ECDSA P-256 key for the project CA. A Service leaf uses ECDSA P-256
  by default, with the key in SEC 1 PEM. With `key_algorithm = "rsa"`, issue
  an RSA-3072 leaf signed by the same project CA and write the private key
  as unencrypted PKCS#8 PEM.
- Store project-managed CA material in the `certificates/` directory under the config directory, ignored by git. Name the root certificate `certificates/root-ca.crt` and its private key `certificates/root-ca.key`. The CA is for local development only, never production.
- A certificate definition may set `cert_path` and `key_path` to choose the leaf certificate and private-key output paths. Resolve relative paths against the config directory. When omitted, use `certificates/leaf-<service>.crt` and `certificates/leaf-<service>.key` under the config directory. Path resolution and defaults apply at runtime; `apc.json` preserves only the configured values as written.
- Use restrictive key permissions (for example `0600`); never log or commit private keys, and never copy keys into container images.
- Regenerate leaf certificates if desired SANs or the selected leaf key
  algorithm change. Recover interrupted publications using the recorded pair
  before applying the current configuration.
- The `--install` flag installs the verified public root CA into supported current-user trust stores only after certificate generation succeeds. If generation fails, do not attempt installation; clearly report whether generation or installation failed.
- Follow the mkcert design for platform trust-store integration, using Go standard-library crypto primitives where possible.
- The first release targets warning-free HTTPS in current Safari, Chrome, Edge, and Firefox on their supported desktop platforms when the CA is installed in the relevant trust stores, the service serves the generated certificate, and the URL matches its SANs. Test trust-store installation and browser acceptance for supported combinations. Clearly report any required browser trust store that cannot be configured; do not claim its installation succeeded.
- If a supported browser rejects the specified certificate lifetimes, track it as a release blocker.
- Configure certificate mounts and service-specific HTTPS through the project configuration and service image. Do not guess how an image enables HTTPS. Document an example mounting the generated files and configuring a service to use them.
- Report leaf files created or changed and remind the user that affected running services may need a reload or restart. Do not automatically restart services.
- Limit the initial installer to current-user trust. Report each store and scope. If any required store cannot be resolved or updated, report each result and exit with failure while leaving successful installations in place. Provide recovery guidance.
- Configure required trust stores for detected browsers in scope. Report absent browsers and uninitialized profiles as skips. Document rerunning installation after adding a browser or initializing a profile.
- `--install` acts on the machine where APC runs. Installing trust on other devices is a documented manual task: copy only the CA certificate, never the CA private key, and install it in the device's relevant trust store.

### Initial trust-store scope

- On Linux, use the effective current-user NSS Shared DB for Chrome and Edge, preferring the initialized legacy database where it takes precedence. Import once if both browsers use the same database. For Firefox, use each detected initialized profile's NSS database. Use NSS TLS server CA trust (`C,,`). Distro-wide stores, elevated fallbacks, and confined packages such as Snap and Flatpak are outside the initial scope.
- On macOS, use SSL trust in the current user's login keychain. On Windows, use Current User Root as the implementation target, pending native verification. Preserve Firefox preferences and policy on both platforms. Report when Firefox's OS-root integration is disabled. Automatic Firefox profile imports on these two platforms are outside the initial scope.

The [local HTTPS trust probe](experiments/https-trust.md) records the verified
Linux browser stores and Safari's acceptance of the APC-issued 90-day leaf.
The remaining native browser checks are part of verification and can proceed
alongside implementation. Windows testing is deferred until a native host is
available. The Windows lifecycle release gates [#33](https://github.com/ogobrecht/apc/issues/33)
and [#35](https://github.com/ogobrecht/apc/issues/35) remain in effect.

### Trust installation and recovery

APC passes a temporary copy of the validated public certificate to the
platform trust tool. On Linux it uses the NSS `certutil` tool for Chrome and
Edge's initialized shared database and for initialized Firefox profiles
listed in `profiles.ini` under `~/.mozilla/firefox` or
`${XDG_CONFIG_HOME:-$HOME/.config}/mozilla/firefox`. It selects the legacy
shared database when initialized, otherwise uses `$XDG_DATA_HOME/pki/nssdb` (default
`~/.local/share/pki/nssdb`). Linux system TLS clients can use an explicit
CA bundle, for example `curl --cacert certificates/root-ca.crt`.

On macOS APC uses the built-in `security` tool and the current user's login
keychain. On Windows it uses Windows `certutil.exe` and Current User Root.
OS trust updates can require user authorization or be restricted by
policy. For Firefox on these platforms, APC checks installed policy and
registered profile preferences for OS-root integration. Check
`about:policies` and the selected profile's settings if Firefox still
rejects the certificate.

Close the browser before retrying an NSS database update. Resolve the
reported errors (such as a missing tool, locked database, authorization,
or disabled Firefox integration) and rerun `apc certs --install`.
Successful imports remain in place. If APC skipped a browser or profile,
install the browser and launch the profile once before rerunning. Restart
browsers after trust changes.

To remove trust, use the public root certificate to identify the exact
entry in each reported store. The Linux nickname is `APC project CA`
followed by the certificate's SHA-256 fingerprint as printed by APC.
Inspect the entry with `certutil -d "sql:$store" -L -n "$nickname" -a`, compare
its fingerprint with the project root, and remove it with
`certutil -d "sql:$store" -D -n "$nickname"`. On macOS, use Keychain Access to
remove the matching entry and its user trust setting from the login
keychain, or follow the [native probe cleanup](experiments/https-trust.md#reproduce-and-clean-up).
On Windows, use `certmgr.msc` to identify and remove the matching certificate
from Current User Trusted Root Certification Authorities. Keep
`root-ca.crt` available when retiring the trust entry. APC's
[manual CA recovery](#manual-ca-recovery) covers replacing the project CA.

### Certificate publication and retry

APC keeps the certificate ownership record at `.apc/state.json` under
`ownership.certificates`. It binds the CA to its paths, parent directory
identities, and certificate fingerprint. Leaf ownership records identify
the Service, file role, output path, and parent directory. APC checks
path spelling and rejects symlinks, non-regular files, and hard-linked
outputs. Use the actual directory paths for custom outputs. Private keys
use mode `0600` on Linux and macOS and a protected current-user ACL on
Windows. Staging applies those restrictions before writing key material.

APC holds the project state lock, stages both files beside their eventual
outputs, and saves an intent under `recovery.certificates` before publishing
either file. The record lists each output path and its `.apc-cert-*` stage
name in the same directory. Rerun `apc certs` to finish an interrupted
publication. APC verifies both files against the intent before resuming and
rejects unexpected files. Move an unexpected occupant of a previously
empty output path aside before retrying. Restore the verified files if a
recorded stage or output has been moved. Stages left by an interruption
before intent publication are ignored and may be moved aside once APC has
exited and the state record confirms they are unreferenced.

If a leaf path changes, APC issues a matched pair at the configured paths
and reports retired paths. A file at a path still in use by the pair can be
refreshed. Warnings precede replacements, and APC reports when a running
Service may need a reload or restart.

### Manual CA recovery

1. Stop other APC commands for this project. Back up `.apc/state.json` and
   any remaining CA material privately. If the original CA files and
   matching ownership record can be restored at their original paths and
   parent directory, restore them and rerun `apc certs`.
2. To generate a replacement CA, move aside both
   `certificates/root-ca.crt` and `certificates/root-ca.key` from the directory
   containing the selected config file, if present. Treat the old key as
   private even after retiring the CA.
3. If abandoning an interrupted publication, also move aside the stages
   listed in `recovery.certificates.files`. Each `stage` is relative to the
   parent directory of its `path`. For an interrupted leaf publication,
   move aside any partial outputs left by that publication. Remove
   `recovery.certificates` from the JSON only after handling those files.
4. In `.apc/state.json`, remove only `ownership.certificates.ca` when present.
   Preserve the project ID, leaf ownership, and all other workflow records.
   If the state snapshot was lost, move aside any existing configured leaf
   files as well or configure fresh leaf output paths. APC requires a
   matching ownership record to overwrite a leaf.
5. Run `apc certs`. APC creates a new root CA and updates configured leaves.
   Trust the new root certificate separately where needed and retire the
   old trust entry. Never distribute the CA private key.

The whole project is intended for local development and prototyping.

## Custom commands

- Configured custom commands are exposed as `apc <name>`. Host commands run from the config directory and inherit APC's environment. Container commands use the target container or image's working directory and configured environment; APC adds no special environment variables.
- Execute configured command arrays as literal arguments without implicit shell interpretation. Append all arguments after the custom command name literally, including `--`, as specified in the [CLI contract](cli-contract.md#custom-command-execution). Users who need shell syntax explicitly configure a shell, for example `['sh', '-c', '...']`.
- Without an execution target, run on the host. With a service target, run through Podman in that service. With a client target, create an ephemeral client container as specified in [configuration](configuration.md#services-and-clients).
- Inherit stdin, stdout, and stderr. For container execution, pass stdin through and allocate a TTY only when the relevant input and output are terminals, preserving pipes and redirection.
- Pass the configured client command and appended user arguments as the image command, preserving its entrypoint. Explicit entrypoint overrides are not in the current schema.
- A service-targeted custom command fails if its service is not running. Custom commands do not implicitly start or create the pod or services.
- For a Service-targeted command, create an exec session, inspect its associated container ID, and start the session by session ID only after it matches the verified running Service. Session creation can register temporary metadata on a replacement container before the check. If the ID differs or verification fails, leave the session unstarted, attempt cleanup by session ID if known, and report cleanup failure separately. See the [exec-session probe](experiments/podman-mutations.md#remote-exec-sessions).
- For Service exec on a Podman machine, use the existing API socket of the selected connection through the verified machine SSH endpoint and guest account. Use Podman's guest-side `system dial-stdio` relay and verify the guest account and store in each SSH connection before opening the relay. Verify the API's store before session creation. If APC cannot verify the connection or reach that socket, fail before creating an exec session. [Podman socket relay](https://github.com/containers/podman/blob/v5.4.2/cmd/podman/system/dial_stdio.go)
- For Service exec on local rootless Linux, use an existing suitable Podman API socket if APC can verify that it reaches the same user and store as the local CLI. Otherwise, start a short-lived rootless Podman API service on a private Unix socket, verify that it reaches the same user and store before creating a session, and shut it down when the invocation ends. Run the private service in its own process group so it remains available for cleanup when APC receives a terminal interrupt. If a matching API service cannot be established, fail before creating a session.
- Service exec requires Podman API 4.8 or later for session removal. APC removes known sessions using a separate bounded context, including after cancellation. A lost create response can leave a session without an ID that APC can safely use for cleanup. [Podman exec endpoints](https://github.com/containers/podman/blob/v5.4.2/pkg/api/server/register_exec.go)
- Stream stdout/stderr and propagate the executed command's exit status. For attached Service exec, pass stdin EOF to the backend without shutting down the output stream. With a TTY, pass the initial terminal size and restore the host terminal mode when the attachment ends.
- Show configured commands in help and in the TUI where appropriate.

### Client invocation

- Keep Client preflight, image preparation, name selection and retry, execution, and cleanup together in the custom command module in `internal/service`. Use the Podman adapter for observations and container operations.
- Take the lifecycle lock before verifying project pod ownership and running state. Fail before pulling an image or creating a Client if either check fails. Fetch the Client image only if missing. Check configured host bind-mount sources before creation and recheck the same verified pod ID and its running state immediately before creation. Fail if that pod stops or disappears.
- Before sending a Client create request, persist an unresolved launch record under the lifecycle lock. Include a unique invocation token and attach it to the create request as a container label. If the response is lost, look up the token and verify any unique match against the invocation's ownership and identity before taking action. A timeout, cancellation, or empty lookup does not resolve a create that could still commit. A whole-pod operation must refuse to proceed while a Client launch for that project remains unresolved.
- Create the Client separately from starting it. Verify the returned or recovered container's full ID, invocation token, ownership, and actual pod membership before starting it. Podman may temporarily attach an unstarted container to a replacement pod during creation. If membership differs from the verified project pod, report the mismatch and leave the Client unstarted. Attempt bounded exact-ID cleanup only if APC can verify that the container belongs to the invocation.
- Retry with the next Client name only after Podman positively identifies a name conflict. Prefer a structured conflict result when available. When using the tested CLI diagnostic, require it to identify the attempted name and incumbent ID, then verify the incumbent. An exit code and an occupied-name check alone are insufficient.
- When reconciling an unresolved launch from an earlier invocation, verify the invocation token, ownership, and exact container ID before acting. Report a verified running Client and leave it running. A definitively ended invocation can receive bounded exact-ID cleanup. Retain the launch record and report what is unknown if a backend request may still commit. Clear the record only after positive evidence resolves the launch.
- Before creating a new Client, reconcile earlier unresolved launches under the lifecycle lock. Retain any record that remains uncertain. A later Client invocation can proceed using a fresh token and record. Whole-pod operations remain blocked while a Client launch for the project is unresolved.
- Reuse the verified engine-local mutation route for attached Client startup and cleanup. Use the anchored full-ID filter with local Podman on Linux or through verified machine SSH for Podman Machine. Establish the launch outcome by inspecting the exact ID. An empty successful attached-start result does not establish that the selector matched. Verify piped streams, terminal attachment, signal and exit-status propagation, and independent cleanup through APC's command entry point.
- Select the container name using the [name and conflict rules](#pod-and-container-names) and carry the verified ID of the created container through execution and cleanup. Hold the lifecycle lock until the Client is known to be running or launch has ended, including a verified immediate exit. Container creation alone does not establish that launch finished.
- On execution or launch failure, normal exit, or cancellation after creation, attempt bounded cleanup using only the verified container ID. Give cleanup a separate timeout so execution cancellation does not prevent the attempt. Treat an already-absent verified ID as complete. If creation's outcome is uncertain and the ID cannot be established, report that a container may be left behind. A name match alone never authorizes cleanup.
- Preserve a Client's nonzero exit status if cleanup also fails and report the cleanup error separately on stderr. If the Client exits successfully and cleanup fails, report the error and return a nonzero status.

APC stores pending launches in `~/.apc-lifecycle/<project-id>-client-launches.json`.
Client commands and whole-pod restart and removal use this file under the
project's lifecycle lock. Atomic publication lets project copies run by
the same OS account on the same host see the same pending launches. The
entry key is the random `apc.invocation` label. Each entry records the
selected store fingerprint, expected pod ID, generated container name,
and configured Client name. APC adds the verified container ID before
dispatching attached start. An entry without an ID can represent a create that
has yet to commit. An entry with an ID can represent a start that has yet to
commit. A successful empty token lookup leaves the first case unresolved.
The same full ID being absent resolves the second case.

APC merges legacy `recovery.client_launches` records from the current project
snapshot. It publishes the merged shared file before clearing the legacy
entry, so a retry can merge identical records after an interruption.
Malformed records and conflicting copies of an invocation block Client
launch and whole-pod mutation. Project identity and directory-specific
ownership and recovery records stay in `.apc/state.json`.

The infra container's membership and running state establish that the pod
can host a Client. Podman can change the aggregate pod status as a Client is
created or exits. The CLI create result is a full ID on stdout. An exit-125
name-in-use diagnostic permits a suffix retry only if it identifies the
attempted name and an incumbent that APC verifies by full ID. The tested
missing-image rejection clears the record and returns the error. Other
ambiguous responses require token reconciliation.

The [Linux CLI integration check](experiments/test-client-command.sh) ran the
APC binary against rootless Podman 6.2.1 with separate pipes, a host PTY, a
workload trapping SIGINT, overlapping Client invocations, and a real
create-time name conflict. The automated CLI fixture covers delayed and lost
responses, replaced pods, absent exact IDs, and cleanup failures.
The [Linux Client probe](experiments/podman-client.md#current-linux-client-verification)
also exercises invocation-token recovery and launch observation with local and
remote Podman 6.2.1. A CID file can be available before a workload starts, and
the attached CLI can exit while the Client remains running.

## Safety

- Be conservative with user workloads. Never remove unknown resources or resources the user did not explicitly request to remove.
- Lifecycle commands act without confirmation. Remove only the pod or service containers explicitly selected by the user; never remove named volumes or unrelated resources.
- Do not expose host sockets, privileged containers, or host filesystem writes by default.
- Warn before overwriting configured download outputs or owned certificate outputs, then continue without prompting, including in noninteractive use. Fail if path safety, recovery, or required certificate ownership cannot be established.
- The dashboard is read-only; lifecycle operations are performed through the CLI commands.

## TUI

- The Service view shows the configured pod and all configured Services in name
  order. Confirmed absence appears as `missing`. The detail view shows the
  original verified container inspection as scrollable JSON.
- The shared service layer uses the same pod ownership and Service membership
  checks as `apc inspect`. The Images view shows local availability for each
  unique Service or Client image. The Ports view shows each configured Service
  or Client mapping and the published bindings reported by the verified pod,
  including host ports assigned by Podman. Published bindings belong to the
  shared pod network namespace and can remain visible when a Service is stopped.
- Certificates shows the configured leaf paths and additional SANs. Downloads
  shows the configured destinations, fetch policy, and local source or HTTP(S)
  origin. Both views observe file or directory presence. `incomplete` means
  one of two configured outputs exists. These observations check entry types
  and presence only. Commands shows the configured execution target, executable,
  and argument count.
- Bubble Tea commands perform observations asynchronously. Each view shows
  loading and errors and marks its last successful observation as stale during
  refresh or after failure. Successful observations in other views still update.
  Pressing `r` during Service inspection also refreshes the selected inspection.
- The project is loaded on entry, including the usual `apc.json` export.
  Refresh rechecks Podman and local output entries. Reopen the dashboard to
  load TOML changes.

| Key | Action |
| --- | --- |
| `Tab` / `Shift+Tab` | Switch to the next or previous view. |
| `↑` / `↓` or `k` / `j` | Select a row or scroll its details. |
| `PgUp` / `PgDn` | Scroll details a page at a time. |
| `/` | Edit the current view's case-insensitive name and status filter. The list previews matches as you type. |
| `Backspace` / `Ctrl+U` | Delete the last character or erase the filter text during editing. |
| `Enter` | Apply an edited filter or inspect the selected row. |
| `Esc` | Cancel editing, return from details, or clear the current filter. |
| `r` | Refresh observations. |
| `?` | Toggle help. |
| `q` / `Ctrl+C` | Quit. Use `Ctrl+C` while editing a filter. |

### Dashboard demo

Copy the example project to a fresh directory and open two terminals there.
The example uses host port 18443. Choose a free loopback port in `apc.toml`
if that port is in use. [Dashboard example](experiments/testdata/dashboard/)

1. Run `apc dashboard` in the first terminal. The `web` Service, leaf
   certificate, and Download show as missing on a fresh project. The Ports
   view already shows the configured loopback mapping.
2. Run `apc certs` and then `apc start web` in the second terminal. Check the
   HTTPS response with
   `curl --cacert certificates/root-ca.crt https://localhost:18443/`.
3. Press `r` in the dashboard. Inspect `web` for its container JSON. Use
   `Tab` to see the local Nginx image, the published port, and the certificate
   and Download outputs. In Images, type `/nginx` and press `Enter` to show
   only the Nginx reference. Press `Esc` to clear the filter.
4. Open Commands and inspect `check` to see its Client target. Run
   `apc check` in the second terminal to make the HTTPS request from inside
   the pod. Refresh the dashboard to see the Client image's local availability.

Linux arm64 terminal checks used live Podman 4.3.1 for the missing pod and
local image queries. The checks exercised view switching, filters,
inspection, refresh after certificate generation and Download target
creation, and terminal restoration. Runtime fixtures cover verified Service
states and published ports. The [maintainer-approved stack](https://github.com/ogobrecht/apc/issues/37) uses
Bubble Tea v2, the Bubbles viewport, and Lip Gloss v2. See the upstream
[Bubble Tea release notes](https://github.com/charmbracelet/bubbletea/releases),
[Bubbles compatibility guide](https://github.com/charmbracelet/bubbles/blob/main/UPGRADE_GUIDE_V2.md),
and [Lip Gloss release notes](https://github.com/charmbracelet/lipgloss/releases).

## Tests and documentation

- Use Go `testing`; table-driven tests for validation, parsing, discovery, formatting, and CLI flags.
- Keep unit tests fast and hermetic: no network, Docker, root, or Podman daemon requirement. Cover invalid TOML, duplicate config files, missing Podman, failed downloads, certificate failures, and malformed Podman output.
- Exercise the configuration loader through its loading entry point with temporary project directories. Cover multiple discovery candidates, explicit symlink resolution, collisions with the selected source, and preservation of relative paths and explicit empty fields in the export. Verify that validation and export failures preserve a previous export, the last successful concurrent publication leaves complete JSON, and invalid environment entries are reported without echoing their values. At the Cobra adapter, verify reserved-name rejection, built-in help fallback, failure before execution for config-dependent commands, and version output that bypasses configuration and state.
- Exercise the project state module with temporary project directories and competing processes. Verify one project ID after concurrent initialization, preservation of earlier updates by later writers, complete snapshots for read-only callers, and unchanged bytes for malformed or unsupported state. Interrupt a write before and after publication and verify that the last published recovery records remain available. Cover cancellation and timeout while waiting, lock availability after owner exit, and contention through alternate paths to the same state file.
- Exercise the project pod lifecycle module with a fake Podman adapter. Verify that a conflict or drift on the last selected service, or a required bind mount still missing after downloads finish, leaves all selected service states unchanged. Verify that a later mutation failure preserves completed work and reports per-service results. Cover concurrent `start` and `remove` for the same project, a client launching during whole-pod removal, and a replacement container taking a verified container's name.
- Exercise the Client invocation through the custom command module with a fake Podman adapter. Cover refusal before image fetch if the pod is absent, stopped, or unverified, and refusal before creation if the verified pod stops, is replaced, or a required bind mount is missing. Cover confirmed name conflicts, uncertain creation outcomes, immediate exit and lock release, bounded cleanup on cancellation, name reuse, and exit status when cleanup fails.
- Exercise the download module with temporary project directories and local archive fixtures. Cover extracting an existing archive, reusing an existing destination when its archive is missing, refreshing pre-existing outputs, and recreating a missing destination. Simulate interruptions before and after archive and extraction publication, and verify that recovery preserves unexpected content and refuses paths that can no longer be verified.
- Mark integration tests and skip when Podman is unavailable. Use small fixtures. Add tests for every behavior change; for bug fixes, first add a failing regression test.
- README updates are required for user-visible command, flag, schema, or behavior changes. Add docs/examples for nontrivial workflows, especially OIDC and localhost. Document every config field and corresponding JSON representation.
- Project templates and examples must ignore `.apc/`, `apc.json`, and project CA private keys. Never commit private keys in examples.

## Open decisions

- Verify the HTTPS dashboard demo on native macOS and Windows with Podman
  machines. Check keyboard input, view switching, filtering, scrolling,
  terminal resize and restoration, and quit while a query is in flight.
- Verify host custom commands on native macOS and Windows. Repeat the
  config-relative working directory, literal arguments, redirected streams, and
  exit-status checks from the [Linux demo](experiments/host-custom-command.md)
  and CLI tests. Check terminal behavior and cancellation on both platforms.
- Verify the cross-platform mechanisms for configuration file alias detection and atomic JSON publication. See the [config filesystem probe results](experiments/config-filesystem.md#observations) and [remaining gaps](experiments/config-filesystem.md#remaining-gaps), including Windows replacement and behavior on shared volumes.
- Run the [project state filesystem follow-up](experiments/config-filesystem.md#open-decisions-for-project-state) on native Windows NTFS and the actual Podman machine shares in both directions. Until a share passes, keep all APC state writers on one side of the host and guest boundary. The tested Linux QEMU VirtioFS setup and macOS `applehv` home share both allowed each side to acquire the lock while the other held it.
- Resource ownership: define detailed container recognition checks.
- Ownership and drift inspection: use the [rootless Linux capture](experiments/podman-inspect.md) as evidence for ownership fields and observed equivalences. Verify both modes of `apc inspect` against live current Podman releases and native macOS and Windows Podman machines. Include Service membership fields and exit statuses that distinguish missing containers from backend errors. Resolve the [verification gaps](experiments/podman-inspect.md#remaining-gaps) for original image references, command defaults, environment provenance, mount paths and options, and port forms.
- Verify Service log following against a running workload on Linux and verify snapshots, following, output streams, terminal color, and cancellation on native Windows Podman machines. The [native macOS follow-up](experiments/two-service-localhost.md#observed-runs) verified snapshots with separate redirected streams, terminal color, live following, and SIGINT. On rootless Linux Podman 4.3.1, two verified containers with seeded k8s-file logs passed snapshot and terminal-color checks. The local sandbox blocked starting those workloads. Determine whether Podman offers an exact-ID log selector across supported backends so a container named after a vanished ID cannot take over a positional log lookup. See the [positional ID lookup results](experiments/podman-mutations.md#verified-ids-and-name-reuse).
- Verify aligned Service log prefixes and per-Service colors on native macOS and Windows terminals with stdout and stderr redirected independently.
- Verify lifecycle lock contention and release, Service startup inspection,
  exact-ID filtering, progress, and bind diagnostics on native macOS and
  Windows with Podman machines. Determine lifecycle coordination across
  accounts or hosts that share a remote Podman backend.
- Verify APC's [guest-local Service start routing](https://github.com/ogobrecht/apc/issues/32)
  on native macOS and Windows. Exercise the selected rootless and rootful
  machine connections, guest verification failures, and target disappearance.
- Verify [APC Service stop](https://github.com/ogobrecht/apc/issues/26) against
  running Services on native Linux, macOS, and Windows. Exercise selected and
  default stops, repeated no-ops, guest routing on Podman machines, and
  disappearance after preflight. The CLI and guest tests use Podman fixtures.
- Verify [named Service restart and removal](https://github.com/ogobrecht/apc/issues/27)
  against live Services on rootless Linux and on native macOS and Windows
  Podman machines. Exercise running and stopped Services, volume preservation,
  partial failures, and target disappearance. The CLI and guest tests use fixtures.
  Determine whether Podman can distinguish removal from disappearance inside
  the engine after the filter selects the container. Podman 6.2.1 can report
  the selected ID for both outcomes. [Removal targeting evidence](experiments/podman-mutations.md#verified-ids-and-name-reuse)
- Verify image lookup, explicit image refresh, and selected-image preparation with Podman machines on macOS and Windows. Podman 4.3.1 lacks the standalone `pull --policy=missing` option used by startup. Repeat the whole-project `apc pull` check with mixed image and download results and an existing pod on native Windows. The [native macOS check](experiments/two-service-localhost.md#observed-runs) passed.
- Verify issue #49's image pull announcements and per-image result timing with native macOS and Windows Podman machines.
- Verify download progress and cancellation on native macOS and Windows terminals and with stderr redirected. Include narrow terminals with long and wide-character Download names.
- Verify APC's attached Service exec on native macOS and Windows Podman machines. Exercise the machine SSH relay with large redirected streams, native terminal input and cancellation, and cleanup after a lost response. Verify terminal resize and signal handling on the supported platforms. On rootless Linux arm64 with Podman 6.2.1, the APC executable passed literal arguments, piped stdin, separate output streams, and exit status using both a matching existing socket and a private API service. A private-service run verified allocation of a 24×80 TTY and merged output, and a process-group SIGINT check removed the session while leaving the Service running. The live fixture used an isolated VFS store and a static BusyBox image with only root in its group database for the sandbox's single UID/GID mapping. The Linux tests also use a fake API and a real PTY for raw mode and initial sizing. Determine separately whether an exact-ID selector is available when assigning a new container to a pod or mutating the whole pod. [Service targeting investigation](https://github.com/ogobrecht/apc/issues/24)
- Verify APC's Client pipe and terminal wiring, keyboard interrupts, cancellation, and bounded cleanup on native macOS and Windows. APC treats signals sent directly to the host process on Machine SSH as cancellation. Decide how to forward those signals to the attached workload, since OpenSSH's command process does not relay them and Podman's `kill` lacks the exact-ID filter. The native macOS probes cover [Podman Client launch](experiments/podman-client.md#native-macos-client-probe) and [pod targeting and membership](experiments/podman-mutations.md#native-macos-pod-targeting-and-membership).
- Verify APC whole-pod restart and removal on native macOS and Windows Podman machines, including shared launch records and forced removal preserving named volumes. On rootless Linux arm64 with Podman 6.2.1, the APC executable started a stopped pod and removed it while the Service was running. The named volume and its data remained available. [Issue #35](https://github.com/ogobrecht/apc/issues/35) is the native Windows release gate.
- Verify download publication and recovery on native Windows NTFS and the actual Podman machine shares. Repeat the download filesystem tests with the target on each volume. Host and guest writers must also pass the project state lock verification before sharing a project across that boundary.
- Verify extraction directory identities, no-replace renames, and backup recovery on native Windows NTFS and the actual Podman machine shares. Repeat the [extraction replacement checks](experiments/config-filesystem.md#extraction-replacement-verification) with both the stage and destination on each volume. Host and guest writers must also pass the project state lock verification before sharing a project across that boundary.
- Run the issue #45 download tests on native macOS and Windows. Verify local source aliases, destination and parent changes during transfer, and preservation of unexpected backup descendants on the native filesystems. On macOS, use `TMPDIR=/private/tmp` if the default temporary path passes through the `/var` symlink.
- Run the issue #46 regression checks on native macOS and Windows. On macOS, run `TestStartReusesArchiveBeforeCheckingBindSources` and the full suite with the default temporary directory. Run `TestRefreshPreservesSourceThroughDescendantBindMount` on a Linux host that permits test bind mounts.
- Verify certificate generation and interrupted publication on native macOS
  and Windows, including the root Common Name for 47- and 48-character pod
  names and root and leaf reuse after a pod rename from issue #51. On Windows,
  verify the protected private-key ACL and same-volume replacements on NTFS
  and supported Podman machine shares. Repeat the path-alias and ownership
  conflict checks on each platform.
- Complete the [remaining native HTTPS checks](experiments/https-trust.md#remaining-native-checks).
  Verify the installer in the agreed current-user stores on native macOS
  and Windows, including leaf validation with the installed root from a
  48-character pod name. Repeat the Linux Edge check with the APC-issued 90-day
  leaf. Treat rejection of the specified lifetimes by a supported browser
  as a release blocker.
- Runtime baseline. The [machine setup and bind-mount probe](experiments/podman-machine-mounts.md) verifies config-relative directory and file binds with spaces and missing-source rejection on rootless Linux Podman 4.3.1 and 6.2.1 through local and remote CLIs. The 6.2.1 service returned the same error for hidden paths as for a missing source. Regular binds and a relative symlink worked under the alternate guest parent. An absolute symlink still pointing into the hidden parent failed.
  - On Apple Silicon macOS, the probe verified an existing running `applehv` machine using the selected rootless connection (client 6.2.1 and server 5.4.2). The connection matched the machine's SSH user and port. With `/Users` shared at the same path via virtiofs, SSH and both native and explicit guest binds returned the markers, including through relative and absolute symlinks. Both bind sets rejected the missing source.
  - Verify fresh initialization and startup, rootful mode, custom and unshared paths, macOS `libkrun`, and `applehv` on Intel. The native Windows WSL 2 and Hyper-V probes are deferred under issue #9's exception. Verify Windows drive path translation and repeat the Hyper-V share check from a fresh shell after closing the initialization console. For each run, record the provider, startup outcome, client and server versions, guest mount target and filesystem type, SSH and bind reads, and source-specific missing-path diagnostics.
  - Repeat the [two-Service workflow](experiments/two-service-localhost.md) on native Windows Podman machines with the fixture on the selected backend's share. The workflow passed on native macOS with the existing rootless `applehv` machine. The issue #22 runs verified shared loopback traffic with local and same-host API backends on rootless Linux 6.2.1 using sandbox-specific Podman settings. Verify default networking on a regular Linux host as well.
  - Keep the minimum Podman version open until the [remaining platform and linked feature checks](experiments/podman-machine-mounts.md#minimum-version-decision) establish compatible releases for inspection, mutations, Client launch and cleanup, and binds across the supported platforms.
