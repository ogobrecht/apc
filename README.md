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
