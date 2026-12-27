# APC

APC is a small wrapper around [Podman](https://podman.io) that manages a pod
from an `apc.toml` configuration. It is meant for local development and
prototyping.

## Why a pod?

Services and clients in a Podman pod share a network namespace. They reach each
other at `localhost:<port>`. When you publish a port under the same number on
the host, your browser can use that URL too.

For example, when testing OpenID Connect, you can configure one issuer URL that
works for both your browser and the services in the pod.

## Key features

- **Service lifecycle and logs.** Start, stop, or restart the whole project or
  selected services. Follow their logs or inspect their containers as JSON.
- **Custom commands.** Define project-specific `apc` commands that run on the
  host, in a running service, or in a temporary client container inside the pod.
- **Interactive dashboard.** Browse services, images, ports, certificates,
  downloads, and custom commands with `apc dashboard`.
- **Local HTTPS.** Use `apc certificates` to create or refresh the Project CA
  and configured service certificates. To trust them on your host, follow the
  [local HTTPS trust guide](docs/certificate-trust.md).
- **Images and downloads.** Use `apc pull` to fetch service and client images,
  stage project files from URLs or local paths, and extract configured archives.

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

## Quickstart

### Install APC

Install [Podman](https://podman.io/). If your setup uses a Podman machine,
start it first.

Use Homebrew on macOS or Linux.

```sh
brew install ogobrecht/tap/apc
```

Use npm with Node.js 22 or later on macOS, Linux, or Windows. Keep npm optional
dependencies enabled.

```sh
npm install -g @ogobrecht/apc
```

Native Windows Podman workflows and interactive npm console behavior are still
awaiting manual verification. Report installation or runtime issues with your
OS, architecture, Podman version, and reproduction steps. [GitHub Issues](https://github.com/ogobrecht/apc/issues)

To install from an APC checkout, use Go 1.26 or later.

```sh
go install ./cmd/apc
```

### Run the example

With `apc` on your `PATH`, save this as `apc.toml` in your project. The example
runs two HTTP services, `web` and `status`, and defines `apc check` to query them.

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

## Docs

- [Configuration reference](docs/configuration.md)
- [CLI commands](docs/cli-contract.md)
- [CLI versioning](docs/versioning.md)
- [Implementation and safety](docs/implementation.md#safety)
- [Oracle APEX Playground configuration example](https://github.com/ogobrecht/apc-apex-playground/blob/main/apc.toml)

## Name

APC stands for "a pod CLI". It also fits "a playground commander" and "another
Podman compose", and many other expansions work as well.
