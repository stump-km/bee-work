# Local development

This repository contains three independent Go modules and one Python worker. Run commands from the repository root unless a command explicitly changes directory.

## Prerequisites

- Go versions declared by each module's `go.mod` (use the module-specific version; do not force one toolchain across all modules).
- Python 3.12 or newer.
- Make.

## Build and validation

```sh
make install-python
make fmt-check
make test
make vet
make build
make python-check
# or run the complete baseline:
make check
```

The three Go modules are tested and built independently. Go dependency versions are pinned in each `go.mod` and verified by its corresponding `go.sum`. The Python worker dependency is pinned in `deepseek-worker/requirements.txt`.

## Runtime state and secrets

Never place runtime state in source directories or commit it. Keep SQLite databases, tokens, OAuth state, client registries, provider credentials, and logs in deployment-specific data directories outside the repository. Do not copy real deployment credentials into local development or CI.

The CI workflow performs build, test, vet, formatting, and Python syntax checks only. It does not contact an external model provider and does not require deployment secrets.

For local HTTP-only Chat Gateway testing, set `COOKIE_SECURE=false` explicitly; the default is `true` and should remain enabled behind HTTPS in deployed environments.

## Current scope

This document establishes the P0 build/test baseline. It does not claim that the services can be safely deployed together from a clean checkout yet. Runtime startup configuration and isolated integration fixtures will be documented as their contracts are verified in the P0/P1 work.
