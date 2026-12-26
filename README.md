# APC

APC is a small wrapper around [Podman](https://podman.io) that manages a pod
from an `apc.toml` configuration. It is meant for local development and
prototyping.

## Key features

- **Shared localhost networking.** Services and clients in the pod reach each
  other at `localhost:<port>`. Publish matching ports for host access at the
  same address.
- **Service lifecycle and logs.** Start, stop, or restart the whole project or
  selected services. Follow their logs or inspect their containers as JSON.
- **Custom commands.** Define project-specific `apc` commands that run on the
  host, in a running service, or in a temporary client container inside the pod.
- **Interactive dashboard.** Browse services, images, ports, certificates,
  downloads, and custom commands with `apc dashboard`.
- **Local HTTPS.** Generate a Project CA and issue certificates for configured
  services.
- **Images and downloads.** Use `apc pull` to fetch service and client images,
  stage project files from URLs or local paths, and extract configured archives.

## Why a pod?

Services in a pod share a network namespace, so they reach each other at
`localhost:<port>`. Published ports are reachable at the same address from your
browser.

This helps when you test OpenID Connect flows. The issuer and redirect URLs must
be identical for the services inside the pod and for the browser outside it.
With Docker or Podman Compose, services reach each other by service name
(`<service>:<container-port>`), while the browser has to use
`localhost:<host-port>`. The two sides then disagree about the issuer URL, and
the flow breaks. In an APC pod, services share a network namespace, so
`localhost:<port>` works on both sides as long as you publish each port on the
host under the same number.

> [!WARNING]
> **APC is insecure by design. Use it only for local development.**
>
> - APC does not redact values from `apc.toml` during processing. Configured
>   values can appear in CLI output, errors, and the dashboard.
> - The generated `.apc/config.json` contains the original configuration and
>   resolved environment values in plaintext.
>
> Keep credentials that need protection out of `apc.toml`. Use
> [Podman secrets](https://docs.podman.io/en/latest/markdown/podman-secret.1.html)
> for workloads that need them.

## Name

APC stands for "a pod CLI". It also fits "a playground commander" and "another
Podman compose", and many other expansions work as well.

## Quickstart

Install commands for npm and Homebrew are coming soon. See the
[distribution plan](docs/versioning.md#planned-npm-and-homebrew-distribution).

Install [Podman](https://podman.io/) and Go 1.26 or later. If your setup uses a
Podman machine, start it first. Install APC from a checkout with Go.

```sh
go install ./cmd/apc
```

With Go's binary directory on your `PATH`, save this as `apc.toml` in your
project.

```toml
version = 1

[pod]
name = "localdemo"

[services.web]
image = "docker.io/library/busybox:1.37.0"
ports = ["127.0.0.1:8080:8080"]
command = ["/bin/sh", "-ec", '''
printf 'Hello from web\n' > /tmp/index.html
exec httpd -f -v -p 8080 -h /tmp
''']

[services.status]
image = "docker.io/library/busybox:1.37.0"
command = ["/bin/sh", "-ec", '''
printf 'Status is OK\n' > /tmp/index.html
exec httpd -f -p 127.0.0.1:8081 -h /tmp
''']

[clients.curl]
image = "docker.io/curlimages/curl:8.12.1"

[[commands]]
name = "check"
description = "Fetch a URL from inside the pod"
client = "curl"
command = ["--fail", "--silent", "--show-error"]
arguments = ["<url>", "[--include]"]
```

Run these commands from the project directory.

```sh
apc validate
apc start
apc help check
apc check http://localhost:8080/
apc check http://localhost:8081/ --include
```

Each `apc check` invocation runs curl in a temporary client container in the
pod. The URL is required. Add `--include` to print the response headers along
with the body. The published `web` service is also available in your browser at
`http://localhost:8080/`. The `status` service is reachable on port 8081 from
inside the pod.

Use `apc logs web` to see the service logs and `apc stop` when you are done.
Ignore the generated `.apc/` directory in Git.

## Local HTTPS

Run `apc certificates` to create or refresh the Project CA and configured
Service certificates. Use the [local HTTPS trust guide](docs/certificate-trust.md)
to import the public Project CA certificate on macOS, Windows, or Linux.

## Docs

- [Configuration reference](docs/configuration.md)
- [CLI commands](docs/cli-contract.md)
- [CLI versioning](docs/versioning.md)
- [Implementation and safety](docs/implementation.md#safety)
- [Multi-service example which uses any feature (Oracle APEX Playground)](https://github.com/ogobrecht/apc-apex-playground/blob/main/apc.toml)
