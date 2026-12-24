# Local HTTPS trust

Run `apc certificates` to generate the Project CA and configured Service
certificates. For the commands below, work from the directory containing the
selected configuration file. Import only the public `certificates/root-ca.crt`
on the machine running the browser or client. Keep `certificates/root-ca.key`
private and use this CA only for local development.

Configure the Service to serve its generated leaf certificate and key. After
importing the root, restart the browser and open the HTTPS URL using a hostname
or IP address covered by the leaf certificate.

## macOS

Run this in your graphical login session. macOS can prompt you to authenticate.

```sh
/usr/bin/security add-trusted-cert -r trustRoot -p ssl -k "$HOME/Library/Keychains/login.keychain-db" "certificates/root-ca.crt"
```

If the keychain path differs or the terminal command fails, use Keychain Access.
Import `root-ca.crt` into the **login** keychain, open the imported certificate,
and set **Secure Sockets Layer (SSL)** to **Always Trust** under **Trust**.
[Apple Keychain Access guide](https://support.apple.com/en-euro/guide/keychain-access/kyca11871/mac)

To remove trust, run `/usr/bin/security remove-trusted-cert "certificates/root-ca.crt"`
and use Keychain Access to delete the matching certificate from the login keychain.
[macOS security manual](https://github.com/apple-oss-distributions/Security/blob/main/SecurityTool/macOS/security.1)

## Windows

Run this as the user who will use the browser. Windows can prompt for approval or
restrict imports through policy.

```powershell
certutil.exe -user -addstore Root ".\certificates\root-ca.crt"
```

The target is **Current User → Trusted Root Certification Authorities**. To
remove trust, open `certmgr.msc`, open that store’s **Certificates** folder, and
delete the certificate whose thumbprint matches the saved public root.
[Microsoft certutil reference](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/certutil)

If Firefox on macOS or Windows still rejects the certificate, check its
third-party root setting in **Settings → Privacy & Security** and its active
policies at `about:policies`. You can also import the public root directly into
the selected Firefox profile under **View Certificates → Authorities** and
trust it to identify websites. Remove it from **Authorities** when retiring a
root imported this way.
[Mozilla CA setup guide](https://support.mozilla.org/en-US/kb/setting-certificate-authorities-firefox)

## Linux

Use the NSS `certutil` tool (`libnss3-tools` on Debian or Ubuntu, `nss-tools`
on Fedora). Launch the browser or profile once to initialize its store, then
close it before modifying the database.

- **Chrome and Edge:** Use the browser’s initialized NSS Shared DB. Use
  `$HOME/.pki/nssdb` if the legacy database exists and the browser uses it.
  Otherwise check `${XDG_DATA_HOME:-$HOME/.local/share}/pki/nssdb`. Import once
  if both browsers use the same database.
  [Chromium certificate management](https://chromium.googlesource.com/chromium/src/+/main/docs/linux/cert_management.md)
- **Firefox:** Open `about:profiles` and use the **Root Directory** of the
  profile you want to configure. Repeat for each profile you use.

Set `db` to the directory containing the store’s `cert9.db` and choose a unique
nickname for the project root.

```sh
db="$HOME/.local/share/pki/nssdb" # Replace with the browser's database directory.
nickname="APC project CA (my-project)"
certutil -d "sql:$db" -A -t 'C,,' -n "$nickname" -i "certificates/root-ca.crt"
```

For browsers packaged with Snap or Flatpak, use the browser’s certificate
settings or its package-specific instructions. Those packages may use different
stores.

To remove trust, list the certificates in the same store and find the
nickname. Compare the entry’s SHA-256 fingerprint with the saved public root
before deleting it. An older APC installer may have used a nickname containing
the fingerprint.

```sh
certutil -d "sql:$db" -L
certutil -d "sql:$db" -L -n "$nickname" -a | openssl x509 -noout -fingerprint -sha256
openssl x509 -in "certificates/root-ca.crt" -noout -fingerprint -sha256
```

When the fingerprints match, run `certutil -d "sql:$db" -D -n "$nickname"`.
For individual curl requests, you can pass the public root explicitly with
`curl --cacert certificates/root-ca.crt https://localhost:8443/`. Use the
published HTTPS port for your Service.

## Replacing a Project CA

Keep the old public root available until you have removed its trust entries.
After [CA recovery](implementation.md#manual-ca-recovery), import the new
public root in each store you use and restart the affected browsers.
