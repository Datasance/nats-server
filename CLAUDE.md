# NATS server wrapper

The NATS image for Eclipse ioFog and Datasance PoT. The wrapper binary `iofog-nats` runs upstream nats-server as a child process and adds config watch, account claims (JWT updates and native deletes), JetStream reconcile and purge, and a watchdog. The module path is `github.com/eclipse-iofog/nats-server`. Both mirrors share the code; CI variables select the registry and labels.

## Layout

```
cmd/iofog-nats/   wrapper entry point
internal/         claimsync, config, exec, jspurge, jsstore, nats, natsclient, reload, watch, watchdog
Dockerfile, Dockerfile.dev, Dockerfile.edge
docs/, test/ (including test/fixtures/ci), scripts/
```

## Build and test

- Go version: the one in `go.mod`.
- Gates before a pull request: `make fmt-check`, `make lint`, `make test`, `make security-code`, `make vulncheck`.
- CI also runs a Docker smoke test on all four platforms (start with `test/fixtures/ci/server.conf`, check `/healthz`).

## Rules

- Branch from `develop` (feature branches `nats-server/<plan>-<slug>`); pull requests target `develop`.
- Keep the integration contracts in the README: nats-server runs as a child process; a config change is checked with `nats-server -t --test_reload` against the loaded config, then reloaded (RELOAD request, else SIGHUP), restarted (SIGINT) or, when invalid, not applied, in both modes; TLS uses SIGHUP; account JWTs (`<account>.jwt`) and delete claims (`<account>.delete-claim`) in the mount go to the running server on `$SYS.REQ.CLAIMS.UPDATE` and `$SYS.REQ.CLAIMS.DELETE`, and the resolver directory is written only before nats-server starts; an account that leaves the mount without a delete claim is kept until the next start; a leaf restarts only when a delete claim can't be applied (allow_delete false, or no system credentials); SIGTERM and SIGINT to the wrapper shut nats-server down cleanly; the JetStream store is moved aside when the server mode or JetStream domain changed (`.iofog-nats-store.json` in the store directory); in an encrypted store, `meta.key` files that are too short are moved aside before each start, never deleted, and messages are not touched; JetStream purge, and the `NATS_*` environment variables.
- No product-specific runtime variables in Go code (`IOFOG_*`, `POT_*`, `NATS_DISTRIBUTION`).
- Don't rename the wrapper binary `iofog-nats`. Edgelet marks the NATS container with the label `edgelet.iofog.org/role=nats`; the old `iofog-nats` label is gone, so don't document it as a contract.
- Base images are pinned by digest; the embedded nats-server version is pinned. Update them deliberately and record it in the changelog.
- After changing `go.mod`, `go.sum` or the embedded nats-server version, update `sbom.json` if needed, run `make sbom` and commit the four SBOM files; CI runs `make sbom-check`.
- User-facing changes get a `CHANGELOG.md` entry under `[Unreleased]`.

## Security

Report vulnerabilities through the Eclipse Foundation process. Never commit operator seeds, account JWTs, credentials or keys, including in fixtures.
