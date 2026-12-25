# CLI versioning

APC uses [Semantic Versioning 2.0.0](https://semver.org/). Its public contract
covers the [documented CLI](cli-contract.md), the
[TOML configuration](configuration.md), and the
[JSON export](configuration.md#configuration-json-export). The CLI stays in
`0.x.x` until a human maintainer explicitly requests `1.0.0`.

## Release impact

Every pull request describes its release impact. During `0.x`, use the
following classifications.

| Change | Release impact |
| --- | --- |
| New user-facing functionality | Minor |
| Breaking change to the public contract | Minor. Describe what breaks and any migration steps. |
| Backward-compatible bug fix | Patch |
| Documentation or internal changes without user-visible effects | No version bump |

Set the version in `cmd/apc/main.go` in a dedicated release pull request. Use
the highest impact among changes since the last release. For example, a patch
fix and a new command released together after `0.3.0` produce `0.4.0`.

## Prepare a GitHub Release

Once the version change and the release workflow are on `main`, tag the exact
merged commit you want to ship. Replace `<release-commit>` with that commit's
SHA and use the version reported by its `apc --version`.

```sh
git tag -a v0.3.1 -m 'APC 0.3.1' <release-commit>
git push origin refs/tags/v0.3.1
gh run list --workflow release.yml --commit <release-commit>
```

The [release workflow](../.github/workflows/release.yml) runs when a version tag
is first pushed. It checks that the tagged commit is on `main` and that the
CLI reports the version in the tag. It builds `amd64` and `arm64` binaries for
Linux and macOS (`.tar.gz`) and Windows (`.zip`). The GitHub Actions token is
used to create a draft GitHub Release with generated notes, six archives, and
`SHA256SUMS`.

Review the draft and complete the applicable
[platform verification](implementation.md#open-decisions) before publishing.
Once it is ready, publish it on GitHub or run `gh release edit v0.3.1 --draft=false`.
If the upload fails, check whether a partial draft exists. Remove only the
incomplete draft before rerunning the workflow and keep the tag in place.

GitHub permanently reserves tags used by published immutable releases.
To replace a deleted immutable release, prepare a release with a new version.
