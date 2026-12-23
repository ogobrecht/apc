# APC (work in progress, do not use it until released)

APC is a CLI for managing a Podman pod for local development and prototyping.

Run these commands from the repository root with Go 1.26 or later.

```sh
go run ./cmd/apc --version
go run ./cmd/apc
```

`--version` prints the APC version without reading project configuration or
state. Bare `apc` and `apc --help` list built-in commands and show configured
custom commands after loading the project and publishing `.apc/config.json`. Use
`apc --config path/to/project.toml --help` to select a project explicitly.
If loading or publication fails, APC still prints built-in help and explains
the problem on stderr. Help and version work without Podman.

Run `apc <name>` to execute a custom command. Host commands run from the
configuration file's directory. A command with `service = 'name'` runs inside
that verified Service if it is already running. Service execution uses local
rootless Linux Podman or a verified Podman machine, with API 4.8 or later.
A command with `client = 'name'` starts a temporary container in the running
project pod using the configured Client image and its entrypoint. APC attempts
to remove that container by its verified ID when the command ends.
APC passes arguments after the command name literally and returns the
workload's exit status. Service and Client commands pass through stdin and
allocate a TTY when stdin and stdout are both terminals. See the
[custom command contract](docs/cli-contract.md#custom-command-execution) and
[host custom command demo](docs/experiments/host-custom-command.md).

Run `apc validate` from a project directory to check its `apc.toml` and
publish `.apc/config.json` under the config directory. APC also searches immediate
subdirectories.
Use `apc validate --config path/to/project.toml` to select a file explicitly.
Validation requires neither Podman nor project state. The generated JSON
preserves the TOML and adds a top-level `env` object with resolved environment
values for each service and client. Use `{{env.db.ORACLE_PWD}}` in TOML string
values to reuse the value assigned by the `db` service. See the
[configuration reference](docs/configuration.md#environment-references).

Run `apc pull` to fetch all Service and Client images and process all
configured Downloads. Use `apc pull --config path/to/project.toml` to select
a file explicitly. APC asks Podman to refresh each distinct image reference
on every run. Recreate existing containers when you want them to use the
updated images.

APC reuses existing download targets and extraction directories. If an
extraction directory already exists and its archive is missing, APC warns
and skips fetching the archive. With `fetch_always = true`, `apc pull`
fetches the source and replaces both the target file and any configured
extraction directory. APC rejects replacements that would remove a configured
local source and preserves backups it cannot verify. Both `apc pull` and
`apc start` update one line per file transfer on terminal stderr and print
start and outcome lines when stderr is redirected. APC reports each image
and download result, continues after individual failures, and exits nonzero
if any fail. For path safety and recovery details, see the
[download workflow](docs/implementation.md#downloads-and-pull).

Run `apc certs` to create the project CA and issue TLS certificates for
Services listed in `[certificates]`. You can run it before creating the
project pod. APC issues 90-day leaves and renews them when you run `apc certs`
with 30 days or less remaining. It also refreshes invalid or missing leaf files
and reissues leaves when their SANs, key algorithm, or output paths change.
On macOS and Linux, APC tightens an existing valid project CA key to `0600`
if it grants group or other permissions, then continues with the same CA.
To reset the CA, follow the [CA recovery procedure](docs/implementation.md#manual-ca-recovery). Run `apc certs` to create the replacement and reissue the configured leaves, then run `apc certs-install-root` where you need to trust the new root.
Rerun the command after an interruption. APC reports file changes and former
certificate paths that are no longer configured. Affected Services may need a
reload or restart if running.

Set `key_algorithm = "rsa"` for Services that require an RSA leaf key, such as
ORDS standalone. [ORDS HTTPS example](docs/configuration.md#ords-standalone-https)

Run `apc certs-install-root` to install an existing public project CA in supported
current-user trust stores. It verifies the root certificate and matching private
key without changing the project's certificate files or publication state.
Run `apc certs` first if the pair is missing. APC reports each store and any
failures. Rerun after installing a browser or launching it to initialize its
profile. On Linux, install the NSS `certutil` tool for supported browsers.
See [trust installation and recovery](docs/implementation.md#trust-installation-and-recovery).

This example gives Nginx access to the leaf files in `tls/` and keeps the CA
material in `certificates/` on the host.

```toml
version = 1

[pod]
name = "localdemo"

[services.web]
image = "docker.io/library/nginx:alpine"
ports = ["127.0.0.1:8443:8443"]
volumes = [
  "./tls/web.crt:/tls/web.crt:ro",
  "./tls/web.key:/tls/web.key:ro",
  "./nginx.conf:/etc/nginx/conf.d/default.conf:ro",
]

[certificates.web]
san = ["web.localhost"]
cert_path = "tls/web.crt"
key_path = "tls/web.key"
```

Save this as `nginx.conf` beside `apc.toml`.

```nginx
server {
    listen 8443 ssl;
    ssl_certificate /tls/web.crt;
    ssl_certificate_key /tls/web.key;
    location / { return 200 "APC HTTPS\n"; }
}
```

Run `apc certs`, `apc certs-install-root`, and `apc start` in that order. Restart the browser
after installing trust, then open `https://127.0.0.1:8443/` in a browser
whose store APC updated. The URL matches a generated IP SAN and the page
displays `APC HTTPS` over a trusted connection. On Linux, a client that
uses the system store can check the same Service with
`curl --fail --cacert certificates/root-ca.crt https://127.0.0.1:8443/`.

Ignore `certificates/` and any custom private-key outputs in version control.
See the [certificate requirements and CA recovery steps](docs/implementation.md#certificates).

Run `apc start` to start all configured Services, or use
`apc start web db` to select Services. APC creates the project pod and any
missing selected containers, then starts the selected containers that are
stopped. Pod ports come from all configured Services and Clients. Before
startup, APC checks configuration drift, prepares missing selected images,
project Downloads, and configured certificates, and checks the host bind sources
needed for startup. Verified running Services stay running. If startup
fails after another Service has started, APC reports both results and
exits unsuccessfully. Confirmed drift calls for explicit removal and
recreation. This includes a configured mount missing from a complete Podman
mount list. APC warns when it cannot verify a configuration setting.

On Podman machines, APC starts each verified Service through the guest's
local Podman CLI after checking the machine, guest account, and container
store against the selected SSH connection.

Run `apc stop` to stop all configured Services, or use `apc stop web db`
to stop selected Services. APC checks the project pod and every selected
container's name and pod membership before stopping any Service. APC
reports a result for each Service, including successful no-ops for missing
or already-stopped containers. The project pod stays available for
`apc start`.

Run `apc restart web db` to restart selected Services. Every selected
container must exist. Restart starts any selected container that is stopped.
Run `apc remove web db` to remove selected Service containers. Missing
containers are successful no-ops, and named volumes remain available.
Both commands check the entire selection before making changes and report
a result for each Service. If a mutation fails, completed changes remain
in place and APC exits unsuccessfully.

APC selects a pod by `pod.name` and the `managed_by=apc` label in the selected
Podman store. Config copies using the same name can work with the same pod.
Use a different pod name to run a separate playground in that store.

With no Service names, `apc restart` starts or restarts the entire pod.
`apc remove` stops and removes the pod, including manually added containers
and active Clients, while preserving named volumes. Restart reports active,
leftover, or unresolved Clients and stops before mutation. While either
command runs, avoid changing the pod or its members directly with Podman.

The shared lifecycle lock is `~/.apc/<pod.name>/pod.lock`. For cleanup of
that lock, see [lifecycle coordination](docs/implementation.md#lifecycle-coordination).

Certificate and download recovery uses `.apc/state.lock` and `.apc/state.json`
under the config directory. Ignore the project's `.apc/` directory in git.
When upgrading from a pre-release build that stored project files beside
`apc.toml`, APC starts with fresh project state and leaves the top-level
`apc.json`, `apc.lock`, and `apc.state.json` files in place. If an earlier
operation was interrupted, consult the existing recovery records before
removing those files.

Run `apc inspect` to print an indented JSON array of the project's Service
containers, or pass names with `apc inspect web db` to inspect a selection.
APC verifies each container's name and pod membership in the project pod.
With no names, APC reports missing containers on stderr and succeeds if at
least one Service can be inspected and no inspection fails. A named selection
requires every selected container to exist. Use `apc inspect --pod` to print
the verified pod's inspection as a JSON object.

Run `apc dashboard` in a terminal to inspect Services, images, ports,
certificates, Downloads, and custom commands. Switch views with `Tab` or
`Shift+Tab`, select a row with the arrow keys or `j`/`k`, and open details with
`Enter`. Press `/` to filter the current view, `Enter` to apply the filter, and
`Esc` to clear it or return from details. Press `r` to refresh, `?` for help,
and `q` or `Ctrl+C` to quit. The dashboard marks the affected observations
as stale while they refresh or if a refresh fails.
See the [HTTPS dashboard demo](docs/implementation.md#dashboard-demo).

Run `apc logs` to read logs from all configured Service containers, or use
`apc logs web db` to select Services. Use `apc logs -f web` or
`apc logs --follow web` to keep streaming until the stream ends or you press
`Ctrl+C` for a quiet exit. Each line starts with a right-aligned `[service]` and a ` | `
separator. APC gives each bracketed name a consistent color on terminal
output and preserves Podman's stdout and stderr streams. Logs use
the same container verification and missing-Service rules as inspection. If
logging fails, APC reports the affected Service and exits unsuccessfully.
Output already written remains available.

Run the [two-Service Podman demo](docs/experiments/two-service-localhost.md)
to see a Service serve a downloaded file to another Service over
`localhost` and verify the workflow with the opt-in integration check.
