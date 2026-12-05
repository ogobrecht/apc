# Config source aliases and JSON publication

The [configuration contract](../configuration.md#apcjson) requires the loader to protect the selected TOML file and publish a complete JSON document. [Issue #3](https://github.com/ogobrecht/apc/issues/3) probes the underlying Go filesystem operations using temporary project directories.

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
