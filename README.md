# APC

APC runs a Podman pod for local development and prototyping. Services in the
pod reach each other at `localhost:<port>`.

**APC is insecure by design. Use it only for local development.** APC does not
redact values from `apc.toml` during processing. Configured values can appear
in CLI output, errors, and the dashboard. The generated `.apc/config.json`
contains the original configuration and resolved environment values in
plaintext. Keep credentials that need protection out of `apc.toml` and use
[Podman's secret handling](https://docs.podman.io/en/latest/markdown/podman-secret.1.html)
for workloads that need them.

## Quickstart

Install [Podman](https://podman.io/) and Go 1.26 or later. If your setup uses a
Podman machine, start it first. From the APC checkout, run:

```sh
go install ./cmd/apc
```

With Go's binary directory on your `PATH`, create an `apc.toml` in your project:

```toml
version = 1

[pod]
name = "localdemo"

[services.web]
image = "docker.io/library/nginx:alpine"
ports = ["127.0.0.1:8080:80"]
```

Run these commands from the project directory:

```sh
apc validate
apc start
curl http://127.0.0.1:8080/
```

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
- [Two-service localhost example](docs/experiments/two-service-localhost.md)
