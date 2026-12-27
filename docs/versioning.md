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

Manual native Windows verification is a release gate for `1.x.x` releases.
It covers [named Service mutations and exec](https://github.com/ogobrecht/apc/issues/33),
[Client and whole-pod lifecycle](https://github.com/ogobrecht/apc/issues/35),
and interactive console behavior through the npm launcher. For `0.x.x`
releases, disclose pending native Windows verification when sharing install
instructions. The automated Windows npm smoke tests are required for every
npm and Homebrew release.

GitHub permanently reserves tags used by published immutable releases.
To replace a deleted immutable release, prepare a release with a new version.

## npm and Homebrew distribution

Use the binaries and version from a published, maintainer-approved GitHub
Release for both distribution channels. Verify the release archives against
`SHA256SUMS` before packaging them. Launch both public install commands with
the same non-prerelease version after the applicable release checks pass.

- `npm install -g @ogobrecht/apc` installs the `apc` launcher. It declares
  exact-version optional dependencies on six packages named
  `@ogobrecht/apc-<os>-<cpu>`, using npm's `darwin`, `linux`, and `win32` OS
  values and `x64` and `arm64` CPU values. Publish the six platform packages
  before the launcher. A maintainer publishes the first versions and then
  configures npm trusted publishing for each package.
- `brew install ogobrecht/tap/apc` installs the macOS or Linux executable.
  The formula uses the four macOS and Linux release archives and their
  checksums. A maintainer reviews the tap PR for each update initially.

Podman remains a separately documented runtime prerequisite.

### Verify the packages

Run the [Check distribution packages workflow](../.github/workflows/check-packaging.yml)
with the exact published release tag. The workflow builds the seven npm
tarballs and the Homebrew formula once and tests those artifacts. It installs
the npm package from a temporary registry on all six platforms and installs
the formula from a temporary tap on macOS and Linux, each on both architectures.
The npm launcher requires Node.js 22 or newer and npm optional dependencies.
The smoke test checks redirected streams on every runner. On Linux and macOS,
it checks terminal attachment and interruption through the installed launcher,
including interruption through the spawn fallback. Verify native Windows
interactive console behavior for `1.x.x` releases as part of the manual gate.

For a local check on macOS or Linux, install Node.js 22 or newer, npm, the
GitHub CLI, `tar`, `unzip`, and Python 3. From the repository root, run:

```sh
tag=v0.3.1
scratch=$(mktemp -d)
gh release download "$tag" --repo ogobrecht/apc --dir "$scratch/assets"
node packaging/build.mjs "$tag" "$scratch/assets" "$scratch/distribution"
node packaging/smoke-test.mjs "$scratch/distribution/npm"
```

### Publish the first packages

After the checks pass for the first stable release, download the
`apc-distribution` artifact from that workflow run and extract it. Keep those
tarballs for retries. Before publishing, confirm `npm whoami` reports the
account that owns the `ogobrecht` scope. From the repository root, set `tag` to
the tested release tag and pass the artifact's `npm` directory to the publisher:

```sh
npm whoami --registry=https://registry.npmjs.org/
node packaging/publish-npm.mjs "$tag" /path/to/apc-distribution/npm
```

The publisher checks the release state and the tarball integrity. It skips any
version already in the registry with the same integrity and stops on a mismatch.
A fully published matching artifact can be retried after npm's latest tag
advances. The publisher checks that each platform package is available before
publishing the launcher. npm scans uploads before making them installable. If a
run stops partway through, let npm finish processing any accepted uploads, then
rerun with the same artifact.

Put the artifact's `Formula/apc.rb` in the `ogobrecht/homebrew-tap` repository
and review it through a tap PR. After merging, verify the public tap with
`brew install ogobrecht/tap/apc`, `brew test ogobrecht/tap/apc`, and
`apc --version`. If Homebrew requests trust for the formula, review it and use
`brew trust --formula ogobrecht/tap/apc`. Add the public install commands to
the README once they have been verified.

### Publish later npm releases

Configure an [npm trusted publisher](https://docs.npmjs.com/trusted-publishers/)
on the launcher and all six platform packages with GitHub owner `ogobrecht`,
repository `apc`, workflow filename `publish-npm.yml`, and environment name
`npm-publish`. Enable direct `npm publish` for the workflow. The GitHub Actions
environment `npm-publish` allows deployments from `main` only. Use the `main`
branch when dispatching
[Publish APC to npm](../.github/workflows/publish-npm.yml), and enter the
published stable release tag. The workflow repeats the packaging checks before
publishing. Update the Homebrew formula in a tap PR using the same workflow
artifact.
