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
- All Podman interaction belongs in `internal/podman/` and uses the Podman CLI via `exec.CommandContext`, with sensible timeouts.
- Capture stdout, stderr, and exit status. Surface useful stderr and identify failed commands. Prefer machine-readable output where available.
- Unit tests use fakes and never invoke Podman. Integration tests requiring Podman are clearly marked and skipped when unavailable.

## Project state

- Store project identity, ownership records, and recovery records in the versioned internal JSON file `.apc/state.json` in the config directory. Ignore `.apc/` in git. The project state module owns identity, state validation, locking, and publication. Download and certificate workflows own the meaning of their records and the recovery of their outputs.
- Reading state never initializes it. Report missing state separately from unreadable or corrupt state. Initialize only when the caller determines it needs persistent state and can proceed without adopting existing resources. Help and validation do not initialize state.
- Generate a random 128-bit project ID encoded as lowercase hexadecimal. Generate it independently of the project configuration and keep it out of `apc.json`. Moving a project with its state preserves its identity. Copies that include `.apc/` share the copied identity but have independent state files. A fresh checkout or independent copy without state receives a new ID at initialization. Losing state gives APC no authority to adopt existing resources.
- Validate required fields, including the project ID, for supported state versions before returning records. If the file exists but cannot be read, parsed, or validated, fail operations that require state and identify the file and error. For an unsupported version, report the version and preserve the file. Explain that a newer APC may be needed for future versions. Use only explicit, tested migrations and preserve identity and ownership records. Help and validation remain usable.
- Serialize competing writers to the same state file, including access through alternate paths. Under the state lock, re-read and validate the latest state before deciding whether to initialize or update it. Concurrent initialization yields one persisted project ID. Read-only callers can read the last complete published snapshot during an update. Decisions that authorize changes use state read under the locks required for the operation.
- Hold the state lock across full certificate generation and download or extraction replacement operations. Workflows can publish intermediate recovery records and later record completion under the same lock. If the operation fails after an intermediate publication, keep the published record for recovery.
- Publish state atomically. After a failed or interrupted write, use the last complete published state, including any recovery records it contains. Temporary files do not establish that an update was published.
- Bound the wait for the state lock and allow cancellation, including `Ctrl+C`. A waiter that is cancelled or times out reports the failure and exits the guarded operation before changing managed resources. A live owner retains the lock until release. An interrupted owner's lock becomes available when its process exits.

The internal version 1 snapshot has required `version` and `project_id` fields and optional `ownership` and `recovery` objects. Each object maps a workflow key to that workflow's JSON record. Field names and workflow keys must represent valid Unicode so reading and republishing a snapshot preserves the keys. Before staging a snapshot, validate the complete JSON document, including the nesting added around individual records. Callers hold the lock while reading, modifying, and publishing a complete record set. To publish an intermediate recovery record, update the current record set and publish it while keeping the lock for subsequent work.

Writers hold an OS lock on the stable sibling `.apc/state.lock` with a ten-second acquisition limit or the caller's earlier deadline. Keep the lock file in place. The state directory and its managed files use their own directory entries, and alternate paths to the project directory use the same lock. Symbolic links at the state directory or files and hard links to the state files are rejected. Locked operations check that the open project directory still contains the original state directory and that the state directory still contains the original lock file. Writers stage, sync, and close complete snapshots. Before publishing by same-directory rename, they compare the destination with the bytes, file identity, and metadata from the read, or verify that it is still absent during initialization. They also repeat the directory and lock checks. The OS lock coordinates writers across APC processes. See the [state filesystem verification](experiments/config-filesystem.md#project-state-filesystem-verification).

## Pod and container names

- Create project pods with the labels `managed_by=apc` and `apc.project_id=<project ID>`. Obtain the ID according to the [project state rules](#project-state).
- Refuse to manage a same-named pod without the APC label or with a different project identity; do not automatically adopt it, including when state was lost. Report missing or corrupt state when required to manage existing resources. If project identity is lost, explain that the user must remove the old pod directly with Podman before APC creates a new one; do not silently remove or adopt it.
- Label APC-created service and client containers with `managed_by=apc`, `apc.project_id`, `apc.role`, and `apc.name=<configured-name>`. Recognize the infra container by the infra-container ID Podman reports for the verified project pod, rather than requiring APC container labels on it; fail whole-pod operations safely if it cannot be reliably identified. Any other container without matching ownership labels is unrecognized even if its name follows APC's convention. Refuse whole-pod restart or removal when the pod contains unrecognized containers, and identify the blocking containers.
- A correctly labeled container remains project-managed when its service is removed from the config. Whole-pod operations include it; named service commands accept only names in the current config.
- Refuse whole-pod restart or removal while an APC-created ephemeral client is running, and identify it so its invocation can finish. An inactive, correctly labeled leftover client may be included in whole-pod removal.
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
- Immediately before whole-pod restart or removal, recheck membership and client state for the verified pod. Apply the infra, unrecognized-container, and running-client checks again. Verify what guarantees Podman provides when direct changes race with the final check.

## Downloads and pull

- Keep fetch decisions, extraction, output ownership, and recovery in the download module in `internal/downloads`. Both `pull` and `start` use this module. Their orchestration owns image pulls, command-wide reporting, and whether to proceed with service startup.
- `apc pull` fetches service and client images plus configured downloads. Invoke Podman image pulls with `--policy=always`, including images tagged `latest`. Report each image result; pull failures must fail the command. Pulling images does not recreate the pod or its containers; users are responsible for recreating the pod when they want it to use updated images.
- Attempt every independent configured image and download even if another fails, report each result, and return nonzero if any fail. Extract a download only when its own prerequisites succeed. Pull each distinct image reference once per invocation and report the configured entries using it.
- Classify download sources according to the [configuration validation rules](configuration.md#validation-and-invariants). Resolve relative local source paths, targets, and extraction destinations against the config directory. When fetching a local source, open it before replacing the target and report missing or unreadable files as source errors.
- Support HTTP and HTTPS downloads and local filesystem sources. Reject unsupported URL schemes.
- By default, if a download's `target` already exists, skip fetching it. The developer can remove the target to fetch it again. With `fetch_always = true`, fetch it on every `apc pull` if the target is missing or can be safely replaced.
- Record ownership of the target and extraction destination in local project state. To overwrite an existing output, require a record matching both the configured download name and the resolved path, subject to the first-extraction exception for an unowned empty directory below. Renaming a download does not transfer ownership of existing outputs.
- When fetching is skipped, APC may read and extract an existing target it does not own if the extraction destination independently passes its ownership and safety checks. Reading an existing target does not grant ownership, even if extraction succeeds.
- Ownership records identify managed paths even if their contents were edited. Warn before a permitted overwrite. Recheck path safety immediately before replacement and during recovery. Refuse the operation if a path has been replaced by a symlink or APC cannot verify that it still identifies the intended output.
- When a download defines `extract_to`, extract the archive into that destination. If every archive entry is beneath the same single top-level directory and that directory name matches the destination directory name, strip that one wrapper directory during extraction so the destination does not contain a duplicated folder level. Otherwise preserve the archive's internal paths.
- Support ZIP and gzip-compressed tar archives (`.tar.gz` and `.tgz`), detecting format from contents and rejecting unsupported or unrecognized archives. Accept regular files and directories only; reject traversal, absolute paths, symlinks, hard links, device files, and other special entries without replacing the previous successful extraction.
- Only replace an extraction destination when it can safely be treated as managed output. Never recursively delete an arbitrary existing directory merely because `fetch_always` is set; refuse operations that could delete the config directory, its ancestors, or unrelated files.
- An absent destination or an unowned empty directory may be used on first extraction. Refuse to overwrite a destination owned by another download or a nonempty unrecognized destination. If state is missing, an existing target archive gives APC no authority to replace a nonempty destination. Identify the blocked path and explain how the developer can resolve it.
- Before replacing a pre-existing empty extraction directory, verify that it is empty and safe, then record the intended ownership and replacement operation for interruption recovery. Never claim a nonempty unrecognized directory.
- Track successful extraction separately from the downloaded target and tie that success to the archive that produced it. Publishing a refreshed archive invalidates the previous extraction's success for skip decisions. Skip extraction only if fetching was skipped, the current archive has a matching success record, and the recorded destination still exists and passes path safety checks. A missing destination or failed extraction requires another extraction when configured.
- On explicit `pull`, `fetch_always` fetches again before retrying a failed extraction. `start` retries the existing archive without refreshing it.
- Finish and validate extraction in a temporary sibling directory before moving the old destination aside. Publish the staged directory as a complete replacement and record success only after publication. A failed or interrupted staging attempt leaves the previous successful extraction at its original path.
- Record the intended extraction replacement before moving the existing destination to a backup. On the next run, restore a verified backup before retrying if publication did not occur. If APC verifies that the recorded staged output was published, record success and then clean up the verified backup. If an unexpected occupant prevents verification or restoration, report the conflict and preserve both the occupant and any backup.
- Create missing parent directories for the target before writing it and for the extraction destination before staging.
- Write downloaded files atomically so a failed fetch leaves no partial target and preserves an existing target. Before publishing a refreshed archive, record the intended replacement. Recovery must distinguish an unpublished refresh, which leaves the previous archive and its valid extraction in place, from a published refresh, which requires extraction for the new archive when configured.
- Support resumable downloads or safe retries; show progress for long downloads.
- Never execute downloaded files automatically.
- Before starting, check selected service images and all project downloads; fetch only missing resources and stop clearly on failure. Do not force image pulls or refresh existing downloads, including those marked `fetch_always`. A full start checks all service images. Fetch a missing client image when its custom command is invoked.

## Certificates

- Use one project/pod root CA and one signed leaf certificate for each service explicitly listed in `[certificates]`, with SANs for `localhost`, `127.0.0.1`, `::1`, the service name, and configured SANs. An omitted certificates section requests no leaf certificates.
- `apc certs` creates the project CA even when no leaf certificates are configured; `apc certs --install` can install that CA.
- If existing CA certificate and key material is incomplete, mismatched, or invalid, fail with an explanation instead of silently replacing the CA. Initial creation when no CA material exists remains allowed. An explicit recovery procedure remains an open decision.
- Record prior CA generation in local state. If both CA files are missing but a prior CA is recorded, fail instead of creating a replacement. Generate an initial CA only when neither file exists and no prior CA is recorded.
- Regenerate a configured leaf using the valid existing CA if its certificate or key is missing, expired, mismatched, or invalid, provided its outputs are safe to overwrite. Warn before replacing existing files. Refuse output paths that collide with the CA, another leaf, or unrelated project files.
- Record certificate and key paths created by APC in `.apc/`. Refuse to overwrite an existing output without a matching ownership record, including default and custom leaf paths; report the path and suggest moving it aside or choosing another. If configured leaf paths change, create the leaf at the new paths subject to the same checks, leave old files untouched, and report their paths.
- If CA files exist but local state is lost, refuse to use or replace them automatically and explain the problem. An explicit recovery workflow remains an open decision.
- For the first release, CA recovery is manual. Explain which old CA files must be moved aside before a new CA can be created; do not automatically remove or replace them or alter the trust store. Once the user has deliberately handled old material, generating and installing a new CA are explicit actions.
- To retire or recover a lost CA, the user must move aside any remaining CA files and explicitly remove its ownership record from `.apc/` before generating a replacement. Never clear the record automatically. Document the exact state location and steps once the state format is chosen.
- Set the root certificate validity to 9999 days and leaf certificate validity to 9998 days.
- Keep these long validity periods to minimize local-development maintenance. Verify browser acceptance of the actual generated certificates on supported combinations; do not assume public-CA lifetime rules apply to a locally trusted CA.
- Use ECDSA P-256 keys for CA and leaf certificates, subject to compatibility verification across supported tools and trust stores.
- Store project-managed CA material in the `certificates/` directory under the config directory, ignored by git. Name the root certificate `certificates/root-ca.crt` and its private key `certificates/root-ca.key`. The CA is for local development only, never production.
- A certificate definition may set `cert_path` and `key_path` to choose the leaf certificate and private-key output paths. Resolve relative paths against the config directory. When omitted, use `certificates/leaf-<service>.crt` and `certificates/leaf-<service>.key` under the config directory. Path resolution and defaults apply at runtime; `apc.json` preserves only the configured values as written.
- Use restrictive key permissions (for example `0600`); never log or commit private keys, and never copy keys into container images.
- Regenerate leaf certificates if desired SANs change.
- `apc certs` first creates missing certificates and recreates leaf certificates when their configured SANs change. With `--install`, install the root CA into required system and browser trust stores only after certificate generation succeeds. If generation fails, do not attempt installation; clearly report whether generation or installation failed.
- Follow the mkcert design for platform trust-store integration, using Go standard-library crypto primitives where possible.
- The first release targets warning-free HTTPS in current Safari, Chrome, Edge, and Firefox on their supported desktop platforms when the CA is installed in the relevant trust stores, the service serves the generated certificate, and the URL matches its SANs. Test trust-store installation and browser acceptance for supported combinations. Clearly report any required browser trust store that cannot be configured; do not claim its installation succeeded.
- If a supported browser rejects the specified long-lived certificates, treat that conflict as an unresolved release blocker; do not silently shorten their lifetime.
- Configure certificate mounts and service-specific HTTPS through the project configuration and service image. Do not guess how an image enables HTTPS. Document an example mounting the generated files and configuring a service to use them.
- Report leaf files created or changed and remind the user that affected running services may need a reload or restart. Do not automatically restart services.
- Prefer current-user trust installation where supported. Where a required store needs elevated privileges, clearly request or explain them. Report each trust store and scope changed. If any required installation fails, report each result and exit with failure while leaving successful installations in place; provide recovery guidance.
- Configure required trust stores for browsers detected on the machine; do not fail solely because a supported browser is absent. Report configured stores, undetected browsers, and detected stores that failed. Document rerunning installation after adding a browser.
- `--install` acts on the machine where APC runs. Installing trust on other devices is a documented manual task: copy only the CA certificate, never the CA private key, and install it in the device's relevant trust store.

The whole project is intended for local development and prototyping, not production use.

## Custom commands

- Configured custom commands are exposed as `apc <name>`. Host commands run from the config directory and inherit APC's environment. Container commands use the target container or image's working directory and configured environment; APC adds no special environment variables.
- Execute configured command arrays as literal arguments without implicit shell interpretation. Append all arguments after the custom command name literally, including `--`, as specified in the [CLI contract](cli-contract.md#custom-command-execution). Users who need shell syntax explicitly configure a shell, for example `['sh', '-c', '...']`.
- Without an execution target, run on the host. With a service target, run through Podman in that service. With a client target, create an ephemeral client container as specified in [configuration](configuration.md#services-and-clients).
- Inherit stdin, stdout, and stderr. For container execution, pass stdin through and allocate a TTY only when the relevant input and output are terminals, preserving pipes and redirection.
- Pass the configured client command and appended user arguments as the image command, preserving its entrypoint. Explicit entrypoint overrides are not in the current schema.
- A service-targeted custom command fails if its service is not running. Custom commands do not implicitly start or create the pod or services.
- Stream stdout/stderr and propagate the executed command's exit status.
- Show configured commands in help and in the TUI where appropriate.

### Client invocation

- Keep Client preflight, image preparation, name selection and retry, execution, and cleanup together in the custom command module in `internal/service`. Use the Podman adapter for observations and container operations.
- Take the lifecycle lock before verifying project pod ownership and running state. Fail before pulling an image or creating a Client if either check fails. Fetch the Client image only if missing. Check configured host bind-mount sources before creation and recheck the same verified pod ID and its running state immediately before creation. Fail if that pod stops or disappears.
- Select the container name using the [name and conflict rules](#pod-and-container-names) and carry the verified ID of the created container through execution and cleanup. Hold the lifecycle lock until the Client is known to be running or launch has ended, including a verified immediate exit. Container creation alone does not establish that launch finished.
- On execution or launch failure, normal exit, or cancellation after creation, attempt bounded cleanup using only the verified container ID. Give cleanup a separate timeout so execution cancellation does not prevent the attempt. Treat an already-absent verified ID as complete. If creation's outcome is uncertain and the ID cannot be established, report that a container may be left behind. A name match alone never authorizes cleanup.
- Preserve a Client's nonzero exit status if cleanup also fails and report the cleanup error separately on stderr. If the Client exits successfully and cleanup fails, report the error and return a nonzero status.

## Safety

- Be conservative with user workloads. Never remove unknown resources or resources the user did not explicitly request to remove.
- Lifecycle commands act without confirmation. Remove only the pod or service containers explicitly selected by the user; never remove named volumes or unrelated resources.
- Do not expose host sockets, privileged containers, or host filesystem writes by default.
- Warn before overwriting existing managed downloads or certificates, then continue without prompting, including in noninteractive use. Fail rather than prompt when ownership or safety cannot be established.
- The dashboard is read-only; lifecycle operations are performed through the CLI commands.

## TUI

- Dashboard for the configured pod and service state; show containers, images, ports, certificates, downloads, and custom commands.
- Support refresh, filtering, selection, and help. Suggested keys: `q`/`Ctrl+C` quit, `r` refresh, `?` help, arrows or `j`/`k` navigate, `Enter` inspect selected service.
- Keep UI responsive: run Podman/download work asynchronously with Bubble Tea commands. Show loading, empty, error, and stale-data states.
- Read through the shared service layer; do not call `internal/podman` directly.

## Tests and documentation

- Use Go `testing`; table-driven tests for validation, parsing, discovery, formatting, and CLI flags.
- Keep unit tests fast and hermetic: no network, Docker, root, or Podman daemon requirement. Cover invalid TOML, duplicate config files, missing Podman, failed downloads, certificate failures, and malformed Podman output.
- Exercise the configuration loader through its loading entry point with temporary project directories. Cover multiple discovery candidates, explicit symlink resolution, collisions with the selected source, and preservation of relative paths and explicit empty fields in the export. Verify that validation and export failures preserve a previous export, the last successful concurrent publication leaves complete JSON, and invalid environment entries are reported without echoing their values. At the Cobra adapter, verify reserved-name rejection, built-in help fallback, failure before execution for config-dependent commands, and version output that bypasses configuration and state.
- Exercise the project state module with temporary project directories and competing processes. Verify one project ID after concurrent initialization, preservation of earlier updates by later writers, complete snapshots for read-only callers, and unchanged bytes for malformed or unsupported state. Interrupt a write before and after publication and verify that the last published recovery records remain available. Cover cancellation and timeout while waiting, lock availability after owner exit, and contention through alternate paths to the same state file.
- Exercise the project pod lifecycle module with a fake Podman adapter. Verify that a conflict or drift on the last selected service, or a required bind mount still missing after downloads finish, leaves all selected service states unchanged. Verify that a later mutation failure preserves completed work and reports per-service results. Cover concurrent `start` and `remove` for the same project, a client launching during whole-pod removal, and a replacement container taking a verified container's name.
- Exercise the Client invocation through the custom command module with a fake Podman adapter. Cover refusal before image fetch if the pod is absent, stopped, or unverified, and refusal before creation if the verified pod stops, is replaced, or a required bind mount is missing. Cover confirmed name conflicts, uncertain creation outcomes, immediate exit and lock release, bounded cleanup on cancellation, name reuse, and exit status when cleanup fails.
- Exercise the download module with temporary project directories and local archive fixtures. Cover extracting an unowned archive without taking ownership, rejecting overwrites after a download is renamed, retrying extraction from a refreshed archive without another fetch on `start`, and recreating a missing destination. Simulate interruptions before and after archive and extraction publication, and verify that recovery preserves unexpected content and refuses paths that can no longer be verified.
- Mark integration tests and skip when Podman is unavailable. Use small fixtures. Add tests for every behavior change; for bug fixes, first add a failing regression test.
- README updates are required for user-visible command, flag, schema, or behavior changes. Add docs/examples for nontrivial workflows, especially OIDC and localhost. Document every config field and corresponding JSON representation.
- Project templates and examples must ignore `.apc/`, `apc.json`, and project CA private keys. Never commit private keys in examples.

## Open decisions

- Verify the cross-platform mechanisms for configuration file alias detection and atomic JSON publication. See the [config filesystem probe results](experiments/config-filesystem.md#observations) and [remaining gaps](experiments/config-filesystem.md#remaining-gaps), including Windows replacement and behavior on shared volumes.
- Repeat the [state filesystem verification](experiments/config-filesystem.md#project-state-filesystem-verification) on local APFS, XFS, and NTFS, and on shared volumes with writers crossing host or VM boundaries.
- Resource ownership: define detailed container recognition checks and the exact manual CA recovery procedure once the state format is implemented.
- Ownership and drift inspection: use the [rootless Linux capture](experiments/podman-inspect.md) as evidence for ownership fields and observed equivalences. Resolve the [verification gaps](experiments/podman-inspect.md#remaining-gaps) for original image references, command defaults, environment provenance, mount paths and options, and port forms. Repeat on current Podman releases and macOS and Windows Podman machines.
- Determine how to share the lifecycle lock between local copies that have the same project identity.
- The [Podman mutation probe](experiments/podman-mutations.md) on local rootless 4.3.1 found that positional full IDs can resolve as names after disappearance. Verify exact-ID service filters and missing-target reporting on supported backends, and determine whether an exact-ID selector is available for whole pods.
- The [whole-pod race results](experiments/podman-mutations.md#whole-pod-race-window) show that Podman can act on members added or Clients started after final inspection, and that unforced removal can fail after partial changes. Determine how to enforce the lifecycle rules under direct Podman races and verify behavior on current releases and macOS and Windows Podman machines.
- The [Client launch probe](experiments/podman-client.md) on local rootless Podman 4.3.1 found that conflicts, unrelated errors, and a failure after creation can share exit 125. A CID file can be available before a workload starts, and the outer attached process can exit while the Client remains running. Verify conflict diagnostics, invocation-to-ID correlation after lost responses, and lock-release signals across supported backends.
- Verify terminal and pipe behavior through APC's subprocess wiring, cancellation during creation and startup, and bounded cleanup when the backend times out or becomes unreachable. Include [the Client probe's remaining cases](experiments/podman-client.md#remaining-verification) on current releases and macOS and Windows Podman machines.
- Determine the cross-platform path and symlink checks and the filesystem and state mechanisms for verifying archive and extraction publication during interrupted replacement recovery.
- Certificate recovery and trust: detail the manual CA recovery procedure and safe ownership checks; verify P-256 compatibility and identify the exact trust-store mechanisms and scopes on supported platforms.
- Runtime baseline. The [machine setup and bind-mount probe](experiments/podman-machine-mounts.md) verifies config-relative directory and file binds with spaces and missing-source rejection on rootless Linux Podman 4.3.1 and 6.2.1 through local and remote CLIs. The 6.2.1 service returned the same error for hidden paths as for a missing source. Regular binds and a relative symlink worked under the alternate guest parent. An absolute symlink still pointing into the hidden parent failed.
  - On Apple Silicon macOS, the probe verified an existing running `applehv` machine using the selected rootless connection (client 6.2.1 and server 5.4.2). The connection matched the machine's SSH user and port. With `/Users` shared at the same path via virtiofs, SSH and both native and explicit guest binds returned the markers, including through relative and absolute symlinks. Both bind sets rejected the missing source.
  - Verify fresh initialization and startup, rootful mode, custom and unshared paths, macOS `libkrun`, and `applehv` on Intel. The native Windows WSL 2 and Hyper-V probes are deferred under issue #9's exception. Verify Windows drive path translation and repeat the Hyper-V share check from a fresh shell after closing the initialization console. For each run, record the provider, startup outcome, client and server versions, guest mount target and filesystem type, SSH and bind reads, and source-specific missing-path diagnostics.
  - Keep the minimum Podman version open until the [remaining platform and linked feature checks](experiments/podman-machine-mounts.md#minimum-version-decision) establish compatible releases for inspection, mutations, Client launch and cleanup, and binds across the supported platforms.
