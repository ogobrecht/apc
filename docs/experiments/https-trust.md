# Local HTTPS certificate and trust-store probe

Issues [#38](https://github.com/ogobrecht/apc/issues/38) and [#41](https://github.com/ogobrecht/apc/issues/41) tested APC-generated certificates and informed the original installer in [#40](https://github.com/ogobrecht/apc/issues/40). For current setup steps, see [local HTTPS trust](../certificate-trust.md).

## Observed results

The December 13, 2026 run used Debian 12.15 (bookworm) arm64 in a Linux container, OpenSSL 3.0.22, and the NSS tools from Debian's `libnss3-tools` 3.87.1. OpenSSL inspected the APC output and accepted the leaf with strict TLS server verification and hostname checking against the generated root.

| Certificate | Key and signature | Constraints and usages | UTC validity |
| --- | --- | --- | --- |
| Root, `APC project CA` | ECDSA P-256, ECDSA with SHA-256 | Self-signed CA, path length 0, certificate and CRL signing | 2026-12-13 14:56:32 to 2054-04-29 14:56:32 (9,999 days) |
| Leaf, `web` | ECDSA P-256, ECDSA with SHA-256 | Signed by APC root, digital signature, TLS server authentication | 2026-12-13 14:56:32 to 2054-04-28 14:56:32 (9,998 days) |

The leaf had DNS SANs `localhost`, `web`, and `web.localhost`, and IP SANs `127.0.0.1` and `::1`. A loopback OpenSSL server served the leaf and its matching key. The browser probes loaded the actual response from `https://localhost:8443/`, `https://127.0.0.1:8443/`, and `https://web.localhost:8443/` in headless mode with certificate verification enabled and no exceptions. The server listened on IPv4. The Go CLI tests also verify the SANs, validity, and generated key curves and exercise HTTPS with a private root pool.

| Browser | Store and scope | Before import and after removal | With APC CA trusted |
| --- | --- | --- | --- |
| Google Chrome 159.0.8154.58 (Google arm64 package) | NSS Shared DB, disposable user's home at `~/.local/share/pki/nssdb` | `ERR_CERT_AUTHORITY_INVALID` on `localhost` | All three URLs served the expected page. A separate `localhost` check passed with the root only in the legacy `~/.pki/nssdb` and both databases present. |
| Firefox 162.0 (Mozilla stable arm64 build) | NSS SQL database in a disposable Firefox profile | `SEC_ERROR_UNKNOWN_ISSUER` on all three URLs | All three URLs served the expected page. Firefox also rejected all three URLs in an empty profile under the same home where Chrome trusted the CA through the legacy shared DB. |
| Firefox ESR 153.9.0 (Debian arm64 package) | NSS SQL database in a disposable Firefox profile | `SEC_ERROR_UNKNOWN_ISSUER` on all three URLs | All three URLs served the expected page. |

Chrome's headless DOM output contained the OpenSSL response and its load log identified the authority errors. Firefox WebDriver BiDi reported the navigation errors and confirmed the expected response text with `acceptInsecureCerts: false`. Every tested browser accepted both specified lifetimes. No lifetime release blocker was observed in these runs.

### Graphical Linux follow-up (#41)

The December 13, 2026 follow-up used Debian 12.15 (bookworm) and non-headless X11 browser windows under Xvfb and Openbox. Edge ran as an unprivileged user in a disposable QEMU x86-64 guest emulated on arm64. Chrome and Firefox ran in the arm64 container with fresh homes and profiles. Each environment used OpenSSL 3.0.22, Debian's NSS tools (`libnss3-tools` `2:3.87.1-1+deb12u4`), and the [fixture](#reproduce-and-clean-up) from #38, regenerated with APC built from `6a63032`. OpenSSL confirmed the P-256 profiles, 9,999-day CA and 9,998-day leaf, SANs, and strict TLS server verification.

The tests used `https://localhost:8443/`, `https://127.0.0.1:8443/`, and `https://web.localhost:8443/`. Each browser was restarted after each trust-store change. The probe imported the public root certificate with NSS trust flags `C,,` and verified its SHA-256 fingerprint against the generated root. Each result in the table applies to all three URLs.

| Browser and package | Architecture | Effective store and scope | Before import and after removal | With APC CA trusted |
| --- | --- | --- | --- | --- |
| Microsoft Edge Stable 159.0.4402.55 (Microsoft DEB `159.0.4402.55-1`) | x86-64 (emulated) | Current-user NSS Shared DB | `ERR_CERT_AUTHORITY_INVALID` | Secure TLS 1.3 and expected page |
| Google Chrome Stable 159.0.8154.58 (Google DEB `159.0.8154.58-1`) | arm64 | Current-user NSS Shared DB | `ERR_CERT_AUTHORITY_INVALID` | Secure TLS 1.3 and expected page |
| Mozilla Firefox 162.0 (Mozilla stable tarball) | arm64 | NSS SQL DB in the selected Firefox profile | `SEC_ERROR_UNKNOWN_ISSUER` | Valid navigation and expected page |
| Firefox ESR 153.9.0 (Debian DEB `153.9.0esr-1~deb12u1`) | arm64 | NSS SQL DB in the selected Firefox profile | `SEC_ERROR_UNKNOWN_ISSUER` | Valid navigation and expected page |

DevTools Protocol in Edge and Chrome reported the navigation error before trust and after removal. With trust, the visible security state was `secure` and the reported leaf SHA-256 fingerprint matched APC's leaf. For Firefox, WebDriver BiDi used `acceptInsecureCerts: false`, verified successful navigation, and checked the exact URL, the OpenSSL page marker, and `isSecureContext`. All tested browsers accepted the specified lifetimes with the APC root trusted.

Edge and Chrome initialized the NSS Shared DB at `~/.local/share/pki/nssdb` on first launch in a clean home. With a custom `XDG_DATA_HOME`, both initialized and read `$XDG_DATA_HOME/pki/nssdb`. Both browsers preferred an initialized legacy database at `~/.pki/nssdb`, even when it lacked the APC root.

| Root location and database state | Edge and Chrome |
| --- | --- |
| Root only in `~/.local/share/pki/nssdb`, legacy path absent | Accepted |
| Root only in `~/.local/share/pki/nssdb`, empty legacy database present | Rejected |
| Root only in `~/.pki/nssdb`, both databases present | Accepted |

Both Firefox builds rejected the page when both shared databases trusted the root and the selected profile lacked it.

#### Reproduce the Linux store checks

Start the [APC fixture](#reproduce-and-clean-up) and leave its OpenSSL server running. In a separate shell, set `probe` to the fixture directory and run `xvfb-run -a -s '-screen 0 1280x900x24' env probe="$probe" bash`. Start Openbox in that shell with `openbox --sm-disable &`. An existing X11 desktop session can also supply the display and display authorization.

Run the following setup in a fresh home for each browser package. For Firefox, use the executable for the build you are testing.

```sh
browser=chrome  # chrome, edge, or firefox
export HOME="$probe/$browser-home"
export XDG_CONFIG_HOME="$HOME/.config"
export XDG_DATA_HOME="$HOME/.local/share"
export XDG_CACHE_HOME="$HOME/.cache"
export XDG_RUNTIME_DIR="$HOME/runtime"
export GDK_BACKEND=x11
umask 077
mkdir -p "$XDG_RUNTIME_DIR" "$HOME/profile"
unset MOZ_HEADLESS

launch_browser() {
    case "$browser" in
        chrome)
            google-chrome-stable --ozone-platform=x11 --user-data-dir="$HOME/profile" --no-first-run
            ;;
        edge)
            microsoft-edge-stable --ozone-platform=x11 --user-data-dir="$HOME/profile" --no-first-run
            ;;
        firefox)
            firefox --no-remote --profile "$HOME/profile"
            ;;
    esac
}
launch_browser
```

At each stage, open all three URLs. Check the OpenSSL response and the connection security indicator when the page loads. If the browser rejects the certificate, record the error without accepting an exception. Close the browser before changing a database, then rerun `launch_browser`.

Set `db` to the database for the current stage. The shared database paths are `$XDG_DATA_HOME/pki/nssdb` and `$HOME/.pki/nssdb`. Use `$HOME/profile` for the Firefox profile. To initialize an empty database, run just these commands.

```sh
mkdir -p "$db"
test -f "$db/cert9.db" || certutil -d "sql:$db" -N --empty-password
```

To add trust, import the root and compare the two fingerprints.

```sh
certutil -d "sql:$db" -A -t 'C,,' -n 'APC issue 41' -i "$probe/certificates/root-ca.crt"
certutil -d "sql:$db" -L -n 'APC issue 41' -a | openssl x509 -noout -fingerprint -sha256
openssl x509 -in "$probe/certificates/root-ca.crt" -noout -fingerprint -sha256
```

To remove trust, delete the test root from the database where you imported it.

```sh
certutil -d "sql:$db" -D -n 'APC issue 41'
```

For Edge and Chrome, check the URLs after each of these steps.

1. Start without the root and locate the initialized database with `find "$HOME" -name cert9.db`.
2. Import the root into the current database while the legacy path is absent.
3. Initialize an empty legacy database. Leave the root in the current database.
4. Remove the root from the current database and import it into the legacy database. Keep both databases.
5. Remove the root from the legacy database and confirm that the browser rejects the certificate again.

For Firefox, start without the root, then import it into both shared databases and check rejection with the selected profile left empty. Remove the root from both shared databases before importing it into the selected profile. Verify acceptance, then remove the profile import and check rejection again.

### macOS SSL policy with a per-process root

On macOS 26.7.3 (25G342), arm64, APC built from `d7be75b` generated the
P-256 CA and leaf with the specified 9,999-day and 9,998-day lifetimes.
OpenSSL strict verification passed. The system curl 8.7.1 reached the
loopback server at `localhost`, `127.0.0.1`, and `web.localhost` with the
APC root passed using `--cacert`. Its checks rejected the unknown root
with the default trust configuration and rejected a hostname missing
from the SANs with the APC root supplied.

A separate probe applied Apple's SSL server policy (`SecPolicyCreateSSL`,
`SecTrustEvaluateWithError`) with network fetching disabled and the APC
root supplied through `SecTrustSetAnchorCertificates` and
`SecTrustSetAnchorCertificatesOnly`. It rejected the 9,998-day leaf for
`localhost` with OSStatus `-67901` and the detail `Certificate exceeds
maximum temporal validity period`. A 90-day diagnostic leaf signed by
the same CA and using the same leaf key and extensions passed for
`localhost`, `127.0.0.1`, `::1`, and `web.localhost`. The diagnostic leaf
failed for `wrong.localhost` with the root supplied and failed for
`localhost` with default roots.

These runs made no trust-store changes. The login-keychain follow-up
below tested the proposed user trust settings directly. [Apple TLS lifetime policy](https://support.apple.com/en-us/102028)

### Safari with SSL trust in the login keychain

Safari 26.6.2 (21624.5.1.11.3) on macOS 26.7.3 (25G342), arm64, was
tested with an APC build from `b280fce`. The test temporarily installed
only the public CA with `security add-trusted-cert -r trustRoot -p ssl`
in the current user's login keychain. It compared the generated 9,998-day
leaf with a 90-day diagnostic leaf signed by the same 9,999-day CA, with
the same leaf key and extensions. Safari WebDriver kept
`acceptInsecureCerts` disabled. An independent native `SecTrust` probe
used the default trust search and SSL server policy without a per-process
anchor or network fetching.

Before import, neither leaf produced an HTTP request in Safari. With
the CA in the login keychain, Safari made no HTTP request with the
9,998-day leaf at `localhost` or `127.0.0.1`. `SecTrust` reported
`Certificate exceeds maximum temporal validity period` (OSStatus `-67901`).
With the same trust setting, Safari loaded the expected page with the
90-day leaf at both names, and `SecTrust` accepted the certificate.
The probe removed the user trust setting, deleted the test CA by
fingerprint, and verified its absence from the login keychain. Safari
again made no HTTP request with either leaf. This result led to the
[90-day leaf policy](../implementation.md#certificates).

#### Safari follow-up with the APC-issued 90-day leaf (#40)

On December 13, 2026, the same macOS and Safari builds were tested with
certificates generated by `apc certs` from `f68cd23`. OpenSSL strict server
verification passed. The root was valid for 9,999 days and the leaf for 90 days.
With explicit approval, the probe imported only the disposable public root
into the current user's login keychain with `security add-trusted-cert -r
trustRoot -p ssl`. The command succeeded. Prompt behavior was unverified.

Safari WebDriver kept `acceptInsecureCerts` disabled. Safari made no HTTP
request before import, served the expected page in a secure context at
`https://localhost` and `https://127.0.0.1` on the fixture port after import,
and again made no HTTP request after removal. Native `SecTrust` confirmed
the same trust outcomes and rejected `wrong.localhost` with a hostname
mismatch while the root was trusted. The probe removed the user trust
setting and verified by SHA-256 fingerprint that the test root was absent
from the login keychain. Chrome, Edge, and Firefox were unavailable on this
host.

## Original installer proposal

| Platform | Proposed mechanism and scope | Tools and privileges |
| --- | --- | --- |
| Linux | The tested Edge and Chrome packages use the current user's NSS Shared DB. For #40, resolve the effective store from `~/.pki/nssdb` and `${XDG_DATA_HOME:-$HOME/.local/share}/pki/nssdb`, using the legacy database when it takes precedence. Import once when both browsers resolve to the same database. For Firefox, import into each detected initialized profile in scope. Use `C,,` for TLS server CA trust. | NSS `certutil` (`libnss3-tools` on Debian/Ubuntu, `nss-tools` on Fedora). Installing the package may require a package administrator. Updating a writable user DB requires no elevation and may require DB credentials. |
| macOS | Try current-user SSL trust in the login keychain first for Safari, Chrome, Edge, and Firefox with OS-root trust enabled. Confirm whether each browser honors the user trust settings. | Built-in `security` and Keychain Access. Test `security add-trusted-cert -r trustRoot -p ssl -k "$login_keychain" root-ca.crt` in a graphical session using the disposable user's login keychain path. Per-user trust changes can prompt for authentication. System keychain changes require administrator authorization. |
| Windows | Try the current user's Trusted Root Certification Authorities store (`Cert:\CurrentUser\Root`) for Chrome, Edge, and Firefox with OS-root trust enabled. Verify Windows policy and Firefox behavior for current-user roots. | Built-in Windows `certutil.exe -user -addstore Root root-ca.crt` or PowerShell `Import-Certificate`. User import can prompt or be restricted by policy. Local Machine trust requires elevation. |

Chromium documents its NSS path change in milestone 146 and legacy database preference. Microsoft documents Edge's use of locally installed platform roots on macOS and Windows. Mozilla documents OS-root integration on macOS and Windows and per-profile NSS or p11-kit integration on Linux. Apple's published 398-day policy exempts user- and administrator-added roots. The published policies guide the probes and the native browser outcomes determine compatibility. [Chromium Linux certificate management](https://chromium.googlesource.com/chromium/src/+/main/docs/linux/cert_management.md) · [Edge certificate verification](https://learn.microsoft.com/en-us/deployedge/microsoft-edge-security-cert-verification) · [Firefox enterprise CA setup](https://support.mozilla.org/en-US/kb/setting-certificate-authorities-firefox) · [Apple TLS lifetime policy](https://support.apple.com/en-ie/102028) · [macOS security manual](https://github.com/apple-oss-distributions/Security/blob/main/SecurityTool/macOS/security.1) · [Windows certutil manual](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/certutil)

This proposal describes the installer developed for #40. The [local HTTPS trust guide](../certificate-trust.md) covers the current manual workflow.

### Browser detection

- On Linux, look for vendor executables and desktop application entries for Chrome, Edge, and Firefox, including ESR. Detect each browser's actual data location using its package and profile metadata. Resolve Firefox relative and absolute profile paths from `profiles.ini` and confirm which profiles are initialized. Report identified confined packages as outside the initial scope.
- On macOS, look for Safari in system Applications and Chrome, Edge, and Firefox app bundles in system-wide and user Applications. Check bundle identifiers to identify the installed browser. On Windows, check per-user and machine registrations (App Paths or registered browser clients) and known install locations, including per-user installs. On both platforms, confirm Firefox's OS-root setting and effective policy for the selected profile before assuming coverage.
- Record detected browser/version and each store path and scope. Report browsers that are absent, stores that could not be resolved or changed, and profiles that have yet to be initialized. Rerun after installing a browser or creating a profile. Avoid treating the presence of a tool, a profile directory, or an import success message as evidence of browser acceptance.

## Reproduce and clean up

Use a disposable VM or account with fresh browser profiles. On Linux, isolate both the browser data and the home/XDG paths so the NSS Shared DB is disposable too. Obtain approval before changing any host trust store, including a real user's trust store. Use no certificate-error bypass, browser exception, or existing trusted copy of the test root.

From the repo root, the following POSIX-shell example creates the fixture. The same TOML and APC command work on Windows with a temporary path and the native APC executable. Use OpenSSL to inspect and serve the files. Import only the public root certificate into a trust store.

```sh
umask 077
probe=$(mktemp -d)
go build -o "$probe/apc" ./cmd/apc
cat >"$probe/apc.toml" <<'TOML'
version = 1

[pod]
name = 'tls-probe'

[services.web]
image = 'docker.io/library/busybox:1.37.0'

[certificates.web]
san = ['web.localhost']
TOML
"$probe/apc" certificates --config "$probe/apc.toml"
certs="$probe/certificates"
for cert in "$certs/root-ca.crt" "$certs/leaf-web.crt"; do
    openssl x509 -in "$cert" -noout -dates -fingerprint -sha256 -text
done
openssl verify -x509_strict -check_ss_sig -purpose sslserver -verify_hostname localhost \
    -CAfile "$certs/root-ca.crt" "$certs/leaf-web.crt"
openssl s_server -accept 127.0.0.1:8443 -www \
    -cert "$certs/leaf-web.crt" -key "$certs/leaf-web.key"
```

With the server running, open `https://localhost:8443/` in each browser and record the trust error and browser version. Close the browser before adding trust. On Linux, start the browser once under its disposable home to initialize the NSS store. With the browser closed, use the discovered Chrome DB path or Firefox profile directory for `$db`. Run the following in a shell that has the fixture variables set.

```sh
certutil -d "sql:$db" -A -t 'C,,' -n 'APC issue 38' -i "$certs/root-ca.crt"
certutil -d "sql:$db" -L
certutil -d "sql:$db" -L -n 'APC issue 38' -a | openssl x509 -noout -fingerprint -sha256
```

For the native macOS and Windows probes, use the candidate commands above in the disposable login session. Locate the imported root by fingerprint in Keychain Access or the current-user certificate manager (`certmgr.msc`). Restart the browser and verify that the page loads without an interstitial and that the browser's security information reports a valid connection with the expected certificate chain. Repeat for the IP and custom SAN URLs where the probe can resolve them. Record OS version and architecture, browser build, store and scope, authorization prompts, and navigation result. For a lifetime error, record the browser error and validate the store entry and SAN. If necessary, compare against a short-lived diagnostic leaf using the same CA, key, usages, and SANs. A supported browser rejecting the specified lifetimes is a release blocker.

Close the browser again. In the disposable NSS database, delete the root with `certutil -d "sql:$db" -D -n 'APC issue 38'`. On macOS, remove the user trust setting with `security remove-trusted-cert root-ca.crt` and delete the matching certificate from the login keychain by fingerprint. On Windows, remove the matching current-user store entry with `certutil.exe -user -delstore Root <thumbprint>` using its Windows certificate thumbprint. Confirm the test root is gone and the browser rejects the page again. Stop the HTTPS server and discard the temporary profiles, project, and keys or revert the VM snapshot.

## Issue #40 installer verification

On Debian 12 arm64, APC started a rootless Podman 6.2.1 Nginx Service
mounting the README demo's generated 90-day leaf and key. The sandbox
lacked `/dev/net/tun` and subordinate ID mappings. The run used an
isolated VFS store, host networking, and an Nginx worker bound to
`127.0.0.1:28443` using the single mapped user. The README demo uses
normal Podman port publishing.

Headless Chrome 159.0.8154.58 and Firefox 162.0 (WebDriver with
`acceptInsecureCerts: false`) rejected the root before installation.
Running `apc certs --install` installed the same public root in Chrome's
shared NSS database and the registered Firefox profile. The run passed
with the Firefox profile registered in either the legacy or XDG layout. A repeat command
succeeded, and the NSS listings showed one root with the expected SHA-256
fingerprint and `C,,` trust flags in each store. Both browsers loaded
the expected `APC HTTPS` response at `https://127.0.0.1:28443/`,
`https://localhost:28443/`, and `https://web.localhost:28443/`.
Both browsers rejected all three URLs after the root was removed from
the disposable databases. A separate curl check passed using the
public CA explicitly. No regular user or system trust store was modified.

## Remaining native checks

| Platform | Pending browser combinations and evidence |
| --- | --- |
| Linux | Verify the manual NSS import in Edge with the 90-day leaf. Physical x86-64, Wayland desktop sessions, and other distributions were outside the test matrix. |
| macOS | Safari accepted the APC-issued 90-day leaf after a manual login-keychain import. Check authorization prompts and verify Chrome, Edge, and Firefox, including Firefox with OS-root integration disabled. |
| Windows | Deferred until a native host is available. Verify the manual import into Current User Root, prompts, and policy restrictions with a standard account in Chrome, Edge, and Firefox. For Firefox, verify behavior with OS-root integration disabled. |

Missing native evidence is tracked in the [implementation open decisions](../implementation.md#open-decisions).
