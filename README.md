# APC (work in progress, do not use it until released)

APC is a CLI for managing a Podman pod for local development and prototyping.

Run these commands from the repository root with Go 1.26 or later.

```sh
go run ./cmd/apc --version
go run ./cmd/apc
```

`--version` prints the APC version without reading project configuration or
state. Bare `apc` and `apc --help` list built-in commands and show configured
custom commands after loading the project and publishing `apc.json`. Use
`apc --config path/to/project.toml --help` to select a project explicitly.
If loading or publication fails, APC still prints built-in help and explains
the problem on stderr. Help and version work without Podman.

Run `apc validate` from a project directory to check its `apc.toml` and
publish `apc.json` beside it. APC also searches immediate subdirectories.
Use `apc validate --config path/to/project.toml` to select a file explicitly.
Validation requires neither Podman nor project state. The generated JSON
mirrors the TOML, including environment values and relative paths. See the
[configuration reference](docs/configuration.md) for the v1 schema.

Run `apc inspect --pod` to print the Podman inspection JSON for an existing
project pod. APC validates the configuration and checks the pod's ownership
labels against the saved project identity before printing the JSON.
