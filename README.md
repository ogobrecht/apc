# APC

APC is a CLI for managing a Podman pod for local development and prototyping.

Run these commands from the repository root with Go 1.26 or later.

```sh
go run ./cmd/apc --version
go run ./cmd/apc
```

`--version` prints the APC version without reading project configuration or
state. Running APC without arguments prints help. Both commands work without
Podman.

Run `apc validate` from a project directory to check its `apc.toml` and
publish `apc.json` beside it. APC also searches immediate subdirectories.
Use `apc validate --config path/to/project.toml` to select a file explicitly.
Validation requires neither Podman nor project state. The generated JSON
mirrors the TOML, including environment values and relative paths. See the
[configuration reference](docs/configuration.md) for the v1 schema.
