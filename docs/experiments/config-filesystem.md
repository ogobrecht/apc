# Config source aliases and JSON publication

The [configuration contract](../configuration.md#configuration-json-export) requires the loader to protect the selected TOML file and publish a complete JSON document. [Issue #3](https://github.com/ogobrecht/apc/issues/3) probes the underlying Go filesystem operations using temporary project directories.

## Reproduce the probe

From the repository root, run the [Go probe](configfs_test.go) with the opt-in build tag.

```sh
go version
go test -tags=configfsprobe -count=5 -timeout=60s -v ./docs/experiments
```

By default the probe uses the OS temporary directory. To test a particular filesystem, set `TMPDIR` on macOS or Linux, or `TMP` in Windows PowerShell, to a writable directory on that volume. Record the OS, architecture, Go version, and filesystem hosting that directory. Use `df` and `mount` on macOS, `findmnt -T <directory>` on Linux, and `Get-Volume` on Windows. The link subtests report a skip if they cannot create their fixture. Keep those skips in the results.

To run on a Linux arm64 host without Go, cross-compile with `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -tags=configfsprobe -c -o configfs.test ./docs/experiments`. Transfer the binary to the host and run `TMPDIR=/var/tmp ./configfs.test -test.v -test.count=5 -test.timeout=60s`, pointing `TMPDIR` to the desired filesystem.

## Observations

Each run resolves an explicit path through a file symlink and a directory symlink. It compares metadata from the opened source against the export path for direct identity, symlink and hard-link aliases, distinct files with identical bytes, and an absent export. It also publishes into an absent and an existing destination, then forces a failed rename by trying to replace a regular export with a directory.

Four publisher goroutines each make 50 replacements while a reader repeatedly opens `apc.json`. The reader compares the bytes against the original and the four known replacement documents. After each publisher's first successful rename, it waits until the reader samples a replacement before continuing. The probe checks the final export against the four replacements. Concurrent return order does not establish rename order, so the probe cannot identify which publisher performed the last rename.

All five runs passed on each combination below with Go 1.27.4. On all three filesystems, the source and export matched through both types of link, and the equal-content files had distinct identities. Both explicit symlinks resolved to the real source. Publication succeeded with the export absent and present. The forced rename returned `ENOTDIR` and the previous export survived byte for byte.

| System | Filesystem used for temporary projects | Concurrent publication |
| --- | --- | --- |
| macOS 26.7.3 (25G342), arm64 | Local APFS data volume | 1,000 successful renames. All 3,020 reads matched a complete original or replacement. |
| Fedora CoreOS 41.20250215.3.0, Linux 6.12.13, arm64 | XFS under `/var/tmp` in the Podman VM | 1,000 successful renames. All 1,653 reads matched a complete original or replacement. |
| Same Fedora CoreOS VM | tmpfs at `/tmp` | 1,000 successful renames. All 578 reads matched a complete original or replacement. |

## Proposed Go mechanism

1. For an explicit path, call `filepath.Abs` and `filepath.EvalSymlinks`. Derive the export path from the resolved source directory. Use metadata from the opened source and `os.Stat` on the export to check identity with `os.SameFile` before staging any output. This detects the tested aliases even when the path strings differ. Inspect the error and the directory entry when the export cannot be statted, since both an absent destination and a dangling symlink can report a missing file. [Go path resolution](https://pkg.go.dev/path/filepath#EvalSymlinks) · [Go file identity](https://pkg.go.dev/os#SameFile)
2. On the tested Unix filesystems, create a unique temporary sibling with `os.CreateTemp`, write the whole JSON document, and close it successfully before a single `os.Rename`. Remove the staged file on failure and leave the export in place. Each successful rename replaces the directory entry, so the final export is determined by the last successful rename. Confirm generated-file permissions separately when implementing the loader. [Go rename semantics](https://pkg.go.dev/os#Rename)
3. Keep replacement behind a small platform-specific operation if Windows needs a different primitive. Go documents that `os.Rename` lacks an atomicity guarantee on non-Unix platforms. A candidate for a native Windows probe is `SetFileInformationByHandle` with `FileRenameInfoEx` and the replace-existing and POSIX-semantics flags. Verify the supported Windows versions, handle-sharing requirements, and failure behavior before selecting it. [Windows information classes](https://learn.microsoft.com/en-us/windows/win32/api/minwinbase/ne-minwinbase-file_info_by_handle_class) · [Windows rename flags](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_file_rename_information)

## Remaining gaps

- Run on Windows/NTFS, including symlink privileges, junctions, hard links and case aliases, replacement with an open reader, and a forced sharing or permission failure. Cross-compiling the probe checks buildability only.
- Confirm results on other relevant volumes, including Linux ext4 and network or VM-shared project directories. Test competing processes and hold an open read handle across replacement.
- Distinguish a dangling export symlink from an absent export. The static alias check does not cover a path changed between the identity check and the rename. Determine what safeguards the loader needs for concurrent path changes.
- The injected rename failure covers a directory/file mismatch. Other failure modes, abrupt process termination, and power-loss durability were outside the probe.

## Project state filesystem verification

The commands use `.apc/state.json` and `.apc/state.lock` under the config directory.
The historical results below also cover earlier pre-release layouts.

The [project state tests](../../internal/projectstate/process_test.go) launch independent processes to initialize and update a single project through directory aliases. They exercise cancelled waits, caller deadlines, APC's default ten-second deadline, and interruption with a complete staged file both before and after replacement. The owner-exit tests kill the owner after the waiter encounters contention through an alternate path. The same waiter acquires the original lock file and publishes its ownership record, initializing missing state or preserving the existing identity, ownership, and pending recovery record. The default deadline test advances the waiting process's clock while a separate process holds the actual filesystem lock. The tests also keep a read handle open across replacement, check concurrent reads for complete snapshots, and verify that an earlier recovery record survives both interruption cases.

The first-initialization interruption tests kill the writer on either side of the initial rename. Before publication, reads report missing state even with the staged file present, and retrying generates a fresh identity. After publication, the staged name is gone and the published bytes survive termination. A separate process adds an ownership record, and readers on both paths see the original ID and the new record.

Run the package repeatedly on the target filesystem by pointing the OS temporary directory at a writable directory on that volume. Keep the Go build directory on an executable filesystem. On Linux and macOS, set `TMPDIR` and use:

```sh
TMPDIR=/path/on/test/volume GOTMPDIR=/tmp go test -count=5 -timeout=90s ./internal/projectstate
```

In PowerShell, set `$env:TMP` to a directory on the test volume and run `go test -count=5 -timeout=90s ./internal/projectstate`. Record the Go version, OS, filesystem, and any skipped link cases.

The Windows suite also holds the published snapshot open with Win32 sharing restrictions. Denying read sharing must produce a state error distinct from missing state and prevent the guarded callback from running. Denying delete sharing while allowing reads must cause publication to fail, preserve the snapshot byte for byte, and allow the same project to publish after the handle closes. [Windows file sharing modes](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-createfilew)

### Podman machine share probe

Use the [Podman machine setup notes](podman-machine-mounts.md#set-up-the-backend-for-verification) to identify the provider and guest path for the host share. Build the state test binary for each OS and architecture with `go test -c -o <binary> ./internal/projectstate`. For example, use `/tmp/projectstate.test` on Unix or `projectstate.test.exe` on Windows. Keep each binary on a volume that allows execution. In each shell, set `project` to its local path to the same empty, disposable project directory on the share.

Run the holder in one terminal and wait for `ready`.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-hold "$project" peer
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-hold $project peer
```

In the other environment, run the contention check while the holder is still running.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-blocked "$project" peer
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-blocked $project peer
```

The check passes only if the waiter reaches the lock deadline and both reads see the same file with identical bytes or both report missing state. If the waiter acquires the lock while the holder is running, the probe fails before writing a snapshot.

While the holder is still running, start the cancellation check from the waiting environment.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-cancelled "$project" peer
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-cancelled $project peer
```

Wait for `ready`, which the waiter prints after its first attempt encounters the held lock. Press `Ctrl+C` in the waiter's terminal before the ten-second deadline. The probe passes only if it encounters contention, observes cancellation, and verifies that the snapshot is the same file with identical bytes or remains absent. Stop the holder with `Ctrl+C`, then publish from the waiting environment and inspect the state. The `peer` ownership record should contain the published snapshot ID.

On Unix, the automated suite sends `SIGINT` to the separate waiter after this checkpoint with both missing and published state. It lets the waiter exit while the holder is still running, then terminates the holder and verifies that a new writer can publish through the alternate path. The published case also checks that the original ID and recovery record survive. Use the two-terminal procedure to exercise `Ctrl+C` on Windows.

```sh
printf g | /tmp/projectstate.test -test.run='^TestStatePeer$' -- update "$project" peer
cat "$project/.apc/state.json"
```

```powershell
'g' | & .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' update $project peer
Get-Content -LiteralPath (Join-Path $project '.apc/state.json')
```

In both environments, read the published snapshot and confirm the same snapshot ID and `peer` record. The `update` probe requires a fresh ownership key and rejects a repeated key before staging a snapshot. For the initialized-project case, start a holder that publishes a pending recovery record while retaining the lock. Use a fresh recovery key. The holder rejects an existing key and preserves the published snapshot. Run both `probe-blocked` and `probe-cancelled` in the other environment once the holder prints `ready`.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-hold-recovery "$project" downloads
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-hold-recovery $project downloads
```

Check that the published snapshot retains the same snapshot ID and `peer` record and contains `{"phase":"pending"}` under `recovery.downloads`. After the contention check succeeds, stop the holder with `Ctrl+C` and confirm that the recovery record remains visible. Start an unlocked reader in the holder's terminal and wait for `ready`.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-read "$project" second-peer
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-read $project second-peer
```

From the other environment, run the publication command with `peer` replaced by `second-peer`. After it succeeds, press Enter in the reader's terminal. Before reporting `ready`, the probe validates the baseline with APC's normal state reader and checks that the retained handle matches the validated file and bytes. After publication, it checks that the original open handle still returns the exact previous bytes. After reopening, it checks that the snapshot ID and all earlier ownership and recovery records are intact and that the `second-peer` ownership record was added. It compares records after applying the writer's JSON compaction and HTML escaping. Repeat both cases with the host and guest roles reversed, using a fresh disposable directory. Record the share provider, filesystem, deadline and cancellation results, outcome after holder exit, and open-reader result in both directions.

#### Waiting writer after owner interruption

Use a fresh disposable project directory. Start `probe-hold "$project" peer` as shown above and wait for `ready`. In the other environment, start the writer.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-wait-owner-exit "$project" waiting-writer
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-wait-owner-exit $project waiting-writer
```

Once the writer prints `ready` after encountering contention, confirm that `.apc/state.json` is absent. Interrupt the holder with `Ctrl+C` before the waiter's ten-second deadline. The same waiting process should acquire the lock, initialize the missing state, and publish its `waiting-writer` ownership record. Confirm in both environments that the record matches the published snapshot ID. Before publishing, the waiter requires observed contention and checks under the lock that the snapshot is still absent or is the same file with identical bytes from before the wait.

On a fresh fixture, run `update` with the key `earlier-writer`, then use `probe-hold-recovery "$project" downloads` as shown above to publish a pending recovery record and keep the lock held. Before starting the waiter, record the published snapshot's contents and hash. Once the waiter prints `ready`, verify the hash is unchanged and interrupt the holder. In both environments, confirm that the original ID, the `earlier-writer` ownership record, and the pending `downloads` recovery record survived, and that `waiting-writer` contains the original snapshot ID. Repeat both cases with host and guest roles reversed on fresh fixtures.

#### Competing writers across the share

Use a separate empty disposable project directory. Start the first writer in one environment and wait for `ready`. It holds the lock before initializing or updating state.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-hold-update "$project" first
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-hold-update $project first
```

Start the second writer from the other environment.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- probe-wait-update "$project" second first
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' probe-wait-update $project second first
```

The waiter's last argument is the first writer's ownership key. Use fresh keys for both writers. When the second writer prints `ready` after encountering contention, press Enter in the first writer's terminal before the waiter's ten-second deadline. Both writers should succeed. The waiter checks that the first writer published its ownership record before adding its own. Read `.apc/state.json` in both environments and confirm that the `first` and `second` ownership records both equal `snapshot_id`. The waiter fails before writing if it acquires the lock without contention or if the first writer's publication is missing.

Before repeating with new ownership keys, run `probe-hold-recovery "$project" downloads` as shown above to add a pending recovery record. Wait for `ready` and press Enter to release that lock. The competing waiter checks that the holder's publication retains the snapshot ID and earlier ownership and recovery records it read before waiting. After both writers succeed, confirm in both environments that all four ownership records contain the original snapshot ID and the `downloads` recovery record is still pending. Repeat both stages on a fresh directory with host and guest roles reversed.

#### Interrupted first publication across the share

Use a fresh disposable project directory. Start initialization in the writer's environment and wait for `ready`.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- before-initialize "$project" peer
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' before-initialize $project peer
```

In the reader's environment, verify that `.apc/state.json` is absent and record the `snapshot_id` from the staged `.apc/.state-*` file. Stop the writer with `Ctrl+C` while it is at the checkpoint. Verify that the staged file still contains the same ID and that `.apc/state.json` remains absent. Run the `update` command above from the reader's environment. In both environments, check that `.apc/state.json` contains a different snapshot ID and that the `peer` ownership record matches that new ID. Repeat with host and guest roles reversed on a fresh fixture.

On another empty fixture, substitute `after-initialize` for `before-initialize`. At `ready`, verify from the reader's environment that `.apc/state.json` contains a complete version 1 snapshot and that no staged `.apc/.state-*` file remains. Record the ID and hash (`cksum` on Unix or `Get-FileHash` in PowerShell). Send `Ctrl+C` to the writer and verify that the published hash is unchanged before retrying. Run `update` from the reader's environment. In both environments, check that the published ID stays the same and that the new ownership record equals that ID. Repeat with the host and guest roles reversed on another empty fixture.

#### Interrupted updates across the share

Use two initialized fixtures with the pending `downloads` recovery record and at least one ownership record. Prepare each fixture with `update` and `probe-hold-recovery` as shown above. In the reader's environment, record the contents and hash of `.apc/state.json` using `cksum` on Unix or `Get-FileHash` in PowerShell. In the writer's environment, start the before-publication checkpoint on the first fixture.

```sh
/tmp/projectstate.test -test.run='^TestStatePeer$' -- before-replace "$project" certificates
```

```powershell
& .\projectstate.test.exe '-test.run=^TestStatePeer$' '--' before-replace $project certificates
```

Once the writer prints `ready`, compare the published snapshot's hash from the reader's environment with the baseline. Verify that the staged `.apc/.state-*` snapshot contains the same snapshot ID, the earlier ownership records, and both recovery records. Record its hash. Stop the writer with `Ctrl+C` and check both hashes again. The published hash must still match the baseline, and the staged hash must match the hash at `ready`. From the reader's environment, run `update` with a fresh ownership key. Read the resulting snapshot from both environments and confirm that it keeps the original ID, the prior ownership records, and the pending `downloads` record. It must include the fresh ownership record and have no `certificates` recovery record.

Use the second fixture and run the same checkpoint command with `after-replace` in place of `before-replace`. At `ready`, the reader must see the earlier snapshot ID, ownership records, and pending `downloads` record, plus `{"phase":"published"}` under `recovery.certificates`. Verify that the new hash differs from the baseline and that no staged snapshot remains. Stop the writer with `Ctrl+C` and confirm that the hash remains the same as it was at `ready`. From the reader's environment, run `update` with a fresh ownership key. Confirm from both environments that the resulting snapshot contains the new ownership record and retains the original ID, earlier ownership records, and both recovery records. Repeat both checkpoints with host and guest roles reversed using fresh fixtures.

Both update checkpoints require a fresh recovery key. They reject a key that already exists, so repeating the probe cannot replace that record or publish an identical snapshot. Pressing Enter at either update checkpoint fails the probe. The snapshot keeps the bytes visible at that checkpoint. The automated tests verify that the writer's exit status matches the requested termination at the update and initialization checkpoints. A separate process then adds a fresh ownership record and verifies that the project retains the recovery records from the last publication.

### Single-guest and local filesystem results

Five runs passed on each of overlay (`/tmp`), tmpfs (`/dev/shm`), and the workspace's virtiofs mount. All processes ran in the same arm64 Linux environment using Debian 12 userspace, kernel 6.12.13, and Go 1.27.4. The workspace run exercises guest processes using the share. The tests exercise process termination. Power-loss durability is outside this verification.

Five runs on each of the same three filesystems also passed after adding the Unicode key, out-of-range version, and excessive snapshot nesting regressions. The link cases ran on all three filesystems. The nesting regression also passed with Go 1.26.0, whose JSON encoder previously accepted the snapshot that its decoder would reject. The project state test binaries cross-compiled for macOS arm64 and Windows amd64.

With the automated default deadline check, the state suite passed five runs each on Linux overlay, tmpfs, and virtiofs with Go 1.27.4. All link cases ran. The state suite also passed on Linux with Go 1.26.0, and the macOS arm64 and Windows amd64 state test binaries cross-compiled again.

With the initial publication interruption test, five more runs passed on each of overlay, tmpfs, and virtiofs with Go 1.27.4 and no skips. Linux tests also passed with Go 1.26.0. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The lock alias regression links a second project's lock path to a live owner's lock file. The waiter reports the hard link before waiting and leaves its snapshot absent. The state suite passed five runs on each of overlay, tmpfs, and virtiofs with Go 1.27.4 and no skips. The full Linux unit suite passed with Go 1.26.0 and 1.27.4, and the race suite passed with Go 1.27.4. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The lock replacement regression moves a live owner's lock file aside and lets another process publish through a new lock file. The original owner detects the replacement at publication and leaves the newer snapshot byte for byte. The state suite passed five runs on each of overlay, tmpfs, and virtiofs with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The state directory replacement regression moves a live owner's entire `.apc` directory aside and lets another process initialize the project. The original owner detects the displaced directory when retrieving the identity and again before publication. Both snapshots retain their published bytes. With this regression, the state suite passed five runs on each of overlay, tmpfs, and virtiofs with Go 1.27.4 and no skips. The full unit suite also passed with Go 1.26.0, and the macOS arm64 and Windows amd64 state test binaries cross-compiled.

The snapshot change regression covers a snapshot appearing during initialization, being replaced during an update, and being edited in place. In each case the guarded publication preserves the unsupported snapshot byte for byte. The state suite passed five runs each on overlay, tmpfs, and virtiofs with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The snapshot content regression changes the version in place while preserving the original file size and restoring its modification time. The writer detects the changed bytes and preserves the unsupported snapshot. With this regression, the state suite passed five runs each on overlay, tmpfs, and virtiofs with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The state directory open regression replaces the inspected entry with a different directory or a relative symlink to the displaced original. APC rejects both changes before returning the open state directory for a read or a lock acquisition. The state suite passed five runs each on Linux overlay, tmpfs, and the workspace VirtioFS mount with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The displaced lock regression moves the lock entry after the waiter opens it while a separate owner still holds the original file. APC reports the replacement before waiting, and no snapshot is published.

The concurrent process test reproduced a transient file-not-found error on the workspace VirtioFS mount when opening `state.json` after inspecting it during publication. The original implementation failed 12 of 20 runs. After checking that the entry is still a regular file and retrying the open once, the test passed 80 consecutive runs on that mount. With both fixes, the full state suite passed five runs each on overlay, tmpfs, and workspace VirtioFS with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 test binaries cross-compiled.

A separate regression replaces the lock path after a waiter has already tried to acquire a live owner's lock. Before the fix the waiter reached its deadline. By checking the path before every attempt, the waiter now reports the replacement while the owner is still alive and leaves state absent. The full state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 test binaries cross-compiled.

The Unix implementation uses nonblocking `flock`, and the Windows implementation uses a nonblocking exclusive `LockFileEx` byte-range lock. Publication uses Go's directory-relative `os.Root.Rename`. On Windows, Go attempts replacement with POSIX semantics, which allows existing reader handles to continue reading the previous file. Native verification of that behavior remains pending. [LockFileEx](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-lockfileex) · [Windows rename semantics](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_file_rename_information)

Moving the entire `.apc` directory during a wait also used to produce a deadline error. The old lock entry remained valid relative to the displaced directory's open handle. Checking the directory entry along with the lock on each poll now reports the directory replacement while the owner is alive and leaves state absent. With this regression, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

### XFS and cross-boundary VirtioFS

The full project state suite passed five runs with no skips on an XFS virtio block device inside an arm64 QEMU 10.0.0 VM. The guest used Alpine Linux 3.22 and kernel 6.12.121-0-virt. The volume was created with `mkfs.xfs` from xfsprogs 6.14.0. The statically linked Go 1.27.4 state test binary ran as an unprivileged user with `TMPDIR` on XFS and `-test.count=5 -test.timeout=90s -test.v`.

A separate run exported an overlay-backed directory from the Linux QEMU host to that guest using virtiofsd 1.13.1 with `--cache never`. The two-direction hold/update probe above allowed the guest updater to publish while the host held the lock and allowed the host updater to publish while the guest held the lock. The snapshot appeared during the hold in both directions. Each updater also succeeded after the holder exited. The tested setup cannot serialize APC writers across the VM boundary. The same-guest VirtioFS results apply to processes sharing one guest kernel.

The share probe's explicit contention check passed on the workspace VirtioFS mount with both processes in one Linux guest. It timed out after ten seconds, left state absent, and published the expected ownership record on retry after the holder was killed. Control runs failed the contention check when the holder was absent and when the snapshot was malformed. The macOS arm64 and Windows amd64 probe binaries cross-compiled.

The snapshot-open regression moves a regular snapshot aside after inspection and puts a relative symlink to it at the published path. APC now rejects that path after opening. The state suite passed five runs each on overlay, tmpfs, workspace VirtioFS, and the Alpine guest's XFS device with Go 1.27.4 and no skips. The competing-process test passed 100 consecutive runs on workspace VirtioFS. macOS arm64 and Windows amd64 state test binaries cross-compiled.

The lock-open regressions introduce a dangling symlink after inspection of a missing or previously regular entry. In both cases the old open flags created the target before APC could reject the lock. Exclusive creation and opening existing locks without creation kept the target absent. A separate regression confirmed that APC opens the same lock when a competing initializer creates it first. With these changes, the full state suite passed five runs each on overlay, tmpfs, workspace VirtioFS, and the Alpine guest's XFS device with Go 1.27.4 and no skips. The competing-process test and lock-open regressions passed 100 consecutive runs on workspace VirtioFS. macOS arm64 and Windows amd64 state test binaries cross-compiled.

The lock-open replacement regression substitutes a different regular file after inspection. APC now reports the changed lock by comparing the opened handle with the inspected entry and the current entry. The state suite passed five runs each on overlay, tmpfs, workspace VirtioFS, and the Alpine guest's XFS device with Go 1.27.4 and no skips. The competing-process test and lock-open regressions passed 100 consecutive runs on workspace VirtioFS. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The staged snapshot regression substitutes a new file or edits the existing file in place while preserving its size and restoring its modification time. Both cases previously overwrote the published snapshot. APC now verifies the staged file and preserves the published bytes. With Go 1.27.4, the state suite passed five runs each on overlay, tmpfs, workspace VirtioFS, and the Alpine guest's XFS device with no skips. The competing-process and staged snapshot tests passed 100 consecutive runs on workspace VirtioFS. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The locked-read regression displaces the lock after loading an existing snapshot and displaces the state directory after observing missing state. APC checks the lock and directory after both outcomes before using the result. With Go 1.27.4, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The unlocked-read regression replaces `.apc` after the reader sees an existing snapshot or observes missing state in the original directory. In both cases APC reports that the state directory changed. A subsequent read returns the replacement directory's identity. With Go 1.27.4, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The share probe passed on workspace VirtioFS with both processes in one Linux guest and with the snapshot both absent and already published. In each case the waiter reached the ten-second deadline while the owner was alive. The absent snapshot stayed absent, and the published snapshot stayed byte for byte. After owner exit, the next publication retained the project ID and both ownership records. The regression test also verifies that a pending recovery record survives contention and the later update. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The share probe regression changes only trailing whitespace in a valid snapshot while a separate process holds the lock. Comparing decoded records previously missed the change. Comparing the bytes of the validated snapshots now detects it. The state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

The open-reader share probe passed on workspace VirtioFS with both processes in one Linux guest. A separate updater published through rename, and the reader recovered the original bytes from its open handle and saw the new record after reopening. The probe rejected a deliberate in-place update. With Go 1.27.4, the state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 state test binaries cross-compiled.

With the Windows sharing regression in place, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. The Windows amd64 and arm64 and macOS arm64 state test binaries cross-compiled. The new sharing cases require native Windows execution.

The open-reader probe now detects when an update drops an earlier ownership or recovery record, even if the updater keeps the project ID and adds the expected new record. Both regressions failed with the earlier probe. With Go 1.27.4, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with no skips. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

A separate-process regression starts the open-reader probe with valid records containing whitespace and a literal ampersand. The probe previously reported a record change when the normal writer compacted and escaped those records. The regression and dropped-record checks passed in five state suite runs each on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4 and no skips. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The lock setup regression moves `.apc` after creation and before inspection. The lock path reports a changed directory, while an unlocked read of a project that has never been initialized still reports missing state. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The initialized share probe passed on workspace VirtioFS with both processes in one Linux guest. The owner published a pending recovery record and stayed alive while the waiter reached the ten-second deadline. The snapshot stayed byte for byte through owner termination. The next publication preserved the recovery record and passed the open-reader check. The automated test also contends and publishes through an alternate path. With Go 1.27.4, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The before- and after-publication checkpoints passed on workspace VirtioFS with the reader and writer in the same Linux guest and using different paths to the project. Interrupting the writer preserved the exact bytes visible at each checkpoint. The next publication retained the identity and both recovery records. The project state suites passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The competing-process test still encountered a transient snapshot open failure in one of 150 workspace VirtioFS runs with a single retry. The state reader now allows up to five attempts, inspecting the directory entry each time. The regression injects two consecutive open failures and separately checks that a snapshot which disappears after inspection produces a read error. The competing-process test passed 500 consecutive runs on workspace VirtioFS. The full state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with no skips. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

On workspace VirtioFS, with both processes in one Linux guest, sending SIGINT to the waiter passed the cancellation probe with both an absent and a previously published snapshot. The holder stayed alive, the published bytes stayed unchanged, and the next writer retained the identity and recovery record. Without the holder, the probe reported unexpected acquisition. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The cancellation probe previously accepted cancellation before the first lock attempt. The regression now rejects early cancellation, and a same-guest VirtioFS run verified that SIGINT after the contention checkpoint preserved both absent and published snapshots. A waiter without a holder failed without reporting readiness.

The competing-writers probe passed on Linux overlay, tmpfs, and workspace VirtioFS. A writer waited behind the lock during first initialization, then added its record after the holder published. The test switched the directory paths for a second round and verified that all four records retained the original project ID. The no-holder control left state absent. The full state suite passed five runs without skips on each filesystem, and the competing-process and new probe tests passed 100 runs on workspace VirtioFS with both processes in one guest. The macOS arm64 and Windows amd64 and arm64 test binaries cross-compiled.

Comparing bytes alone let a byte-identical snapshot replacement pass the contention probe. The regression replaces the snapshot after the waiter encounters the held lock, then cancels the waiter. The probe now checks file identity as well as bytes. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. A same-guest VirtioFS run also sent SIGINT after the contention checkpoint and verified that both absent and published snapshots stayed as they were. The macOS arm64 and Windows amd64 and arm64 test binaries cross-compiled.

The first-publication checkpoint passed on workspace VirtioFS with both processes in the Linux guest. SIGINT left the staged identity intact and the published snapshot absent. Retrying through the alternate path published a different ID, which both paths could read. The check passed with the paths swapped. The state suite passed five runs without skips on each of Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The checkpoint immediately after first publication also passed on workspace VirtioFS with both processes in the Linux guest. SIGINT preserved the published bytes. Retrying from the alternate path kept the same ID and added the ownership record. The check passed with the paths swapped, and the state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS.

The automated SIGINT test passed five times as part of the full state suite on Linux overlay, tmpfs, and workspace VirtioFS, and passed 100 additional runs on workspace VirtioFS with both processes in one Linux guest. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

Both interrupted-update checkpoints previously reported success when the writer resumed without interruption. The new regression checks that both return an error and preserve the snapshot visible at the checkpoint. The state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The recovery holder and both update checkpoints reject reused recovery keys before publication. The regression checks that each probe preserves the published file's identity and bytes. With Go 1.27.4, the state suite passed five runs without skips on each of Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The competing-writers probe previously allowed a waiter to publish after the holder exited without writing its record. The waiter now requires a fresh holder record for the same project ID before publishing. The regression terminates the holder after the waiter encounters contention and verifies that the waiter preserves the published file and its bytes. The state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The competing-writer probe tests passed 100 additional runs on workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The competing-writers probe now rejects a changed project ID even when the expected holder record matches the replacement ID. The regression replaces the snapshot while the waiter is blocked and checks that the waiter leaves the replacement file and its bytes intact. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS, and the regression passed 100 additional runs on workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The competing-writers probe now rejects a holder publication that drops an earlier recovery record even if it retains the project ID and adds the expected ownership record. The regression verifies that the waiter leaves that snapshot's file identity and bytes intact. The successful update case retains a pending recovery record through both writers. With Go 1.27.4, the state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The new regression passed 100 additional runs on workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The lock unlink regression removes the lock path after inspecting it while the handle remains open. APC detects that the inspected entry no longer has a directory link. The state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The staged snapshot regression simulates a modification time finalized at close. Publication preserves the staged file and its bytes, and later writes use the finalized timestamp. A byte-identical replacement staged under a different file identity is still rejected. The state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled. [Windows file times](https://learn.microsoft.com/en-us/windows/win32/SysInfo/file-times)

The project move test uses separate writers before and after the move. The writer at the new path retains the project ID, the earlier ownership record, and a pending recovery record. Recreating the old path with the same configuration gives a fresh writer its own identity and records. With Go 1.27.4, the state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The update probe regression reproduced a successful byte-identical replacement when a writer reused an ownership key. The probe now fails before replacing the file. The interruption tests also verify that a separate writer adds a fresh ownership record while keeping the recovery records visible at each checkpoint. With Go 1.27.4, the state suite passed five runs without skips on each of Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The interrupted-update test checks that the staged file contains the original project ID and both recovery records before rename and survives process termination byte for byte. The published snapshot still supplies the earlier records when a new writer starts. After rename, the test finds the updated snapshot at its published path and the staged name is gone. With Go 1.27.4, the state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

Both interrupted-update retries also check preservation of a previously published ownership record. Injecting a retry that drops this record caused both cases to fail. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS, and the interrupted-update test passed 100 additional runs on workspace VirtioFS with Go 1.27.4. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The automated interruption tests now distinguish a killed writer from a writer that failed after reaching the checkpoint. They verify SIGKILL on Unix and a dedicated termination exit code on Windows. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS. The interruption regressions passed 100 additional runs on workspace VirtioFS with Go 1.27.4. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The open-reader probe now rejects a hard-linked starting snapshot before reporting `ready`. It uses APC's normal state reader to validate the starting snapshot and confirms that the retained handle matches its file identity and bytes. The state suite passed five runs without skips on each of Linux overlay, tmpfs, and workspace VirtioFS. The new regression passed 100 additional runs on workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The first-publication test now verifies that rename consumes the staged name, that the published bytes survive writer termination before any retry, and that a separate writer preserves the ID when adding an ownership record. An injected copy that left the staged file behind failed the checkpoint check. The state suite passed five runs without skips on Linux overlay, tmpfs, and workspace VirtioFS. The updated test passed 100 additional runs on workspace VirtioFS, and the macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The waiting writer test passed five runs on each of Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4. Injecting a return from the wait loop immediately after contention caused the test to fail. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The share probe now runs the waiting writer in a separate process. On workspace VirtioFS, interrupting the holder with SIGINT after the writer reported contention let that same writer publish its ownership record. Both processes ran in one Linux guest. With Go 1.27.4, the state suite passed five runs without skips on overlay, tmpfs, and workspace VirtioFS. The owner-exit and no-holder checks passed 100 additional runs on workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The owner-exit probe also passed with an initialized snapshot on workspace VirtioFS using SIGINT within one Linux guest. While the holder was alive, the waiting writer left the published bytes unchanged. After the holder exited, the same writer added its ownership record and retained the original project ID, earlier ownership, and the holder's pending recovery record. With Go 1.27.4, the full state suite passed five runs without skips on each of overlay, tmpfs, and workspace VirtioFS, and the new regression passed 100 additional runs on workspace VirtioFS. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The owner-exit probe also rejects a snapshot that disappears after the waiter encounters contention. Before the check, the waiter reported success after initializing a different project ID. The regression removes a snapshot containing a pending recovery record while a separate owner holds the lock and verifies that the waiting writer exits without publishing. With Go 1.27.4, the state suite passed five runs without skips on each of overlay, tmpfs, and workspace VirtioFS. The new regression passed 100 additional runs on workspace VirtioFS, and the macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

The concurrent reader now checks for missing state before releasing the competing writers and samples again after they exit. Every observed publication must preserve the project ID and all ownership records from the preceding read. A fault injected into the reader's final sample confirmed that the check detects a missing record. The state suite passed five runs each on Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4. The concurrent process test passed 200 additional workspace VirtioFS runs. The macOS arm64 and Windows amd64 and arm64 state test binaries cross-compiled.

### Issue #13 verification

The project state suite passed five runs without skips on each of Linux overlay, tmpfs, and workspace VirtioFS with Go 1.27.4 on arm64. These runs verified concurrent initialization and updates through alternate paths, cancelled and timed-out waits, recovery after the owner exited, and preservation of complete snapshots and prior recovery records across interrupted publication. All processes ran inside the same Linux guest. The full unit and race suites passed, and the state test binaries cross-compiled for macOS arm64 and Windows amd64 and arm64.

### Native macOS APFS verification

On macOS 26.7.3 (25G342) on arm64 with Go 1.27.4 and temporary projects on the local APFS data volume, the config filesystem probe and the config, project state, and download package suites each passed five runs without skips. The config filesystem probe observed 3,179 complete reads during 1,000 successful replacements. The download suite included publication and extraction recovery. All writers in these runs executed on macOS.

### Native macOS and applehv share lock result

On macOS arm64 with the existing rootless `applehv` machine (Podman client 6.2.1, server 5.4.2), the guest saw the disposable projects under `/Users` on virtiofs. With the holder at the documented `ready` checkpoint, `probe-blocked` failed immediately because the guest acquired the state lock while macOS held it. Reversing the roles produced the same failure. Neither attempt published a snapshot. The remaining cross-boundary scenarios were stopped at this failed prerequisite. Keep all APC state writers on one side of this share.

### Open decisions for project state

- Run the full state suite on native Windows NTFS and record the results. Use the Windows sharing tests to verify replacement with an open reader and preservation of the old snapshot on a sharing failure.
- Run the share probe from each side of the actual Podman machine shares. Record contention, cancellation, owner exit, and interrupted publication with the holder or writer running first on the host and then in the guest. Keep state writers on one side of the boundary until the share passes both directions. The tested Linux QEMU VirtioFS setup failed this requirement.

## Download publication verification

Run the download package tests with temporary project directories on the volume under test. On Linux, build the test binary once with `go test -c -o /tmp/apc-downloads.test ./internal/downloads`, then run it with `TMPDIR` set to a writable directory on that volume. On Windows, use `TEMP` to select the volume. Keep the executable on a volume that permits execution.

`TestDownloadRecoveryAfterProcessExit` exits a separate writer after recording its intent and again in a separate run immediately after publishing. For first publication, recovery must remove the staged name when both names identify the same file. For refresh, recovery must advance the generation when rename has consumed the stage, including when both generations have identical bytes. Before publication, recovery must keep an existing target and its generation or fetch again if there was no target. The conflict tests substitute byte-identical files, edit bytes while restoring the original modification time, and change paths. They check that recovery preserves unexpected content.

The suite passed five runs each on Linux arm64 with Go 1.27.4 on overlay, tmpfs, and the workspace VirtioFS mount. The VirtioFS run used one Linux guest for all writers. The macOS arm64 and Windows amd64 test binaries cross-compiled. Native NTFS and Podman machine share verification remain open. The tests cover process exit and recovery.

## Extraction replacement verification

Use the [download publication test procedure](#download-publication-verification) to place temporary project directories on the tested volume. `TestExtractionRecoveryAfterProcessExit` exits a separate writer after staging, after journaling, after moving the backup, after publishing, after recording success, and before backup cleanup. For interruptions before publication, the test makes the archive invalid and verifies that startup succeeds by recovering and reusing the prior extraction without fetching or extracting. The cleanup case simulates a partially removed backup. The conflict tests substitute directories or add unexpected content to verify that recovery preserves the conflicting entries. The legacy journal case verifies that a forced retry reports the backup path and preserves the nested addition. A separate rename test verifies that an empty occupant also survives.

The download suite passed five runs each on Linux arm64 with Go 1.27.4 on overlay, tmpfs, and workspace VirtioFS. All VirtioFS writers ran inside one Linux guest. The extraction tests cross-compiled for macOS and Windows on amd64 and arm64. Native NTFS runs and testing across the actual Podman machine shares remain open. These checks cover process interruptions.
