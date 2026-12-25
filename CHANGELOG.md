# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Watchdog**: the wrapper restarts `nats-server` when it stays up but stops routing messages. Every `NATS_WATCHDOG_INTERVAL` (default `30s`) it publishes to its own subscription and requests `$SYS.REQ.SERVER.<id>.CONNZ`, each within `NATS_WATCHDOG_TIMEOUT` (default `10s`). Failures count only after one probe has passed since the start. After `NATS_WATCHDOG_FAILURES` (default `3`) failed probes in a row it sends `SIGQUIT`, so `nats-server` logs every goroutine stack before it exits (`SIGKILL` 15 seconds later if it hasn't), and starts it again. At most `NATS_WATCHDOG_MAX_RESTARTS` (default `3`) watchdog restarts happen within `NATS_WATCHDOG_RESTART_WINDOW` (default `30m`); past that it logs an error and stops restarting. Needs `NATS_SYS_USER_CRED_PATH`; `NATS_WATCHDOG_INTERVAL=0` turns it off.

- **Clean shutdown**: the wrapper handles SIGTERM and SIGINT. It stops the watchdog and restarts, sends SIGTERM to `nats-server` (SIGUSR2 for lame duck mode with `NATS_SHUTDOWN_LAME_DUCK=true`) and exits with its exit status. After `NATS_SHUTDOWN_TIMEOUT` (default `8s`), or on a second signal, it sends SIGKILL. Before, the wrapper was killed and `nats-server` got no shutdown.

- **Native account deletion**: an operator-signed delete claim in the JWT mount, named `<account>.delete-claim`, is sent to the running server on `$SYS.REQ.CLAIMS.DELETE`. With `resolver { allow_delete: true }`, nats-server locks the account out at once (clients and leaf connections closed, JetStream stopped) without a restart, and keeps a `<account>.jwt.deleted` tombstone that refuses older JWTs for the account. `hard_delete` is not recommended: it drops the tombstone, so an old JWT can bring the account back. Changing `allow_delete` needs a restart, which the config check does on its own.

- **Supervised watchers and resync**: a watcher whose path is missing at startup starts when the path appears; a watcher that fails, loses events or whose directory is removed or replaced is started again (backoff up to 30s). Every minute, and after each such start, the wrapper applies what changed in `NATS_CONF`, `NATS_ACCOUNTS`, `NATS_TLS_DIR` and the JWT mount but was not reported. Before, a watcher started only if its path existed at startup and stopped for good on an error.

- **TLS for the wrapper's own connections**: `NATS_CA_PATH` names the CA of the client port's server certificate (relative paths are joined to `NATS_TLS_DIR`; the default is `ca.crt` in the MQTT certificate folder `NATS_MQTT_CERT_NAME`). When a CA is known, the claims, purge, reload and watchdog clients connect to `tls://127.0.0.1:4222`. They connect without TLS only when the local server offers none; a certificate that can't be verified is an error. The certificate must list `127.0.0.1`. An explicit `NATS_CLIENT_URL` is used as it is. These clients now connect only to the server in the URL; before, they could reconnect to a cluster peer.

- **JetStream store is moved aside on a mode or domain change**: the wrapper records `NATS_SERVER_MODE` and the JetStream domain in `.iofog-nats-store.json` in the store directory. When one of them differs at a start of `nats-server`, it renames the `jetstream` folder to `jetstream.prev-<old mode>-<date>` in the same directory and `nats-server` starts with an empty store. Only the latest copy is kept, and a store without streams is deleted instead. A store without a marker (the first start after the upgrade) is kept as it is. Before, a node that changed between leaf and server kept the streams and cluster state of its old role.

- **Signed images with SBOM and provenance**: the release workflow attaches a BuildKit SBOM and SLSA provenance attestation to each pushed image and signs the published manifest with keyless cosign. Verify with `cosign verify <image>@<digest> --certificate-identity-regexp '^https://github.com/<owner>/nats-server/' --certificate-oidc-issuer https://token.actions.githubusercontent.com`.

### Changed

- **`:latest` and `:main` move only for final tags**: `vX.Y.Z` and the wrapper-only `vX.Y.Z-N`. A pre-release tag such as `vX.Y.Z-rc.1` publishes only its own image tag.
- **Config changes are checked before they are applied**: on each change to the server or account config, the wrapper runs `nats-server -t --test_reload` against a snapshot of the loaded config, in `server` and `leaf` mode. A reloadable change is applied with a `$SYS.REQ.SERVER.<id>.RELOAD` request, which returns the result (SIGHUP when the request can't reach the server or `NATS_SYS_USER_CRED_PATH` is unset). A change that needs a restart restarts `nats-server`. An invalid config is logged and not applied, and `nats-server` keeps running with the loaded config; a restart while the mounted config is invalid (by the watchdog, for example) starts from the snapshot. A SIGHUP reload counts as done only once `config_load_time` in `/varz` moves. A leaf therefore reloads leaf remote changes instead of restarting (nats-server v2.14 or later). With a `nats-server` that has no `--test_reload`, the earlier rules apply.
- **Credentials changes send no signal**: `nats-server` reads credentials files at each connect. Before, a leaf restarted and a server got SIGHUP.
- **Base images**: digest pins refreshed for `golang:1.27.5-alpine` (`Dockerfile`, `Dockerfile.edge`) and UBI 9 minimal (`user-stage`, `runtime-staging`). UBI 9 micro and `alpine:3.22` are already current.
- The content hash now covers every file in the config directory, so a ConfigMap update with identical content triggers nothing (before, the accounts file had no hash check), and an update that changes only an included file still counts.
- **JetStream account purge waits for a grace period**: an account's JetStream data is purged only after the account has been missing from the resolver for `NATS_JETSTREAM_PURGE_GRACE` (default `1h`; `0` keeps the old immediate purge), and only when the running `nats-server`'s resolver doesn't list it either (`$SYS.REQ.CLAIMS.LIST`). The missing time is counted between checks, at most 20 minutes per gap, and kept in `.iofog-nats-purge-pending.json` in the JetStream store directory, so downtime or a wall clock that jumps never shortens the grace period. The check also runs every 10 minutes. `NATS_JETSTREAM_PURGE=false` turns the purge off. Before, a JWT that was missing for one sync, or a resolver directory that differed from `NATS_JWT_DIR`, purged the account's streams at once.
- **Account claims work like `nsc push`**: while `nats-server` runs, the wrapper no longer writes into `NATS_JWT_DIR`. It sends only new or changed account JWTs to `$SYS.REQ.CLAIMS.UPDATE`, checks each answer, logs a refusal (for example a JWT older than the one the server holds) and retries a request that got no answer. Before, it copied the mount into the live resolver directory, which bypassed nats-server's checks so a stale bundle could undo a revocation, deleted files there, and pushed every JWT while ignoring the answer. `NATS_JWT_DIR` is now prepared from the mount before each start of `nats-server` (also a restart), with the same rules: a newer JWT on disk stays, and a delete claim or tombstone keeps a deleted account out.
- **Leaf restarts only when a delete claim can't be applied**: in `leaf` mode `nats-server` restarts for an account change only when a delete claim was refused (`allow_delete: false`) or could not be sent (`NATS_SYS_USER_CRED_PATH` unset), once per claim. An account JWT that leaves the mount without a delete claim was not deleted (for example its last workload moved to another node); nats-server keeps it until its next start. `server` mode no longer sends SIGHUP for JWT changes, which did not load them. When a leaf change includes both a TLS change and a config change, the reload or restart of the config change also loads the new TLS files.
- **JetStream store directory from the running server**: the purge reads the store directory from `/varz` (`jetstream.config.store_dir`) when `NATS_JETSTREAM_STORE_DIR` is unset, and falls back to the server config. The config parser now also reads the one-line `jetstream { store_dir: ... }` form, `=` or a space as separator and `//` comments.

### Fixed

- **Start after a power cut with an encrypted JetStream store**: a power cut shortly after a stream or consumer was created can leave its encryption key file (`meta.key`) empty. A clustered `nats-server` 2.15.4 then crashes at every start; a standalone one crashes when the stream is created again. Before each start, the wrapper now moves a `meta.key` that is too short to be valid aside, together with the index or consumer state that only this key can read. Messages stay in place and nothing is deleted. A stream whose messages the configured key can't open is left as it is. In a cluster the stream is back at once, also with one replica. On a standalone server, create the stream again with the same settings to get its messages back. See [Repair after a power cut](docs/operations.md#repair-after-a-power-cut).
- **Repeated purge of deleted accounts without data**: when the last stream of an account was deleted before the account, a clustered `nats-server` kept the account's empty directory, and the wrapper sent and logged a purge request every 10 minutes. The wrapper now removes the empty directory after the purge request.
- The server config parser no longer takes a value for a key, for example in `domain: key`.
- The wrapper logs all `nats-server` output before it handles the child's exit. Before, the pipes could close first and cut off the last lines, such as a goroutine dump. A line longer than 1 MiB is cut at 1 MiB.

- `make vulncheck` installs **govulncheck v1.11.0** (from v1.1.4) every run, so it is always built with the Go version in use. v1.1.4 cannot analyse Go 1.27 code, and a govulncheck binary built with an older Go fails to load Go 1.27 packages.
- `make security-code` installs **gosec v2.30.0** (was unpinned `@latest`) every run, and `make lint` reinstalls golangci-lint when the binary is not v2.16.0.

## [2.15.4] - 2026-12-17

### Fixed

- **Config reload on Kubernetes**: a ConfigMap update of the server config now triggers a reload. Kubernetes swaps the volume's `..data` link and sends no event for `server.conf` itself, so the watcher missed the change and the running server kept the old config. The config and accounts watchers now also react to a Create on `..data` in their directory. In leaf mode the content hash check still skips a restart when `server.conf` did not change.

### Added

- **SBOM**: `make sbom` writes `SBOM.md`, `LICENSE-3RD-PARTY.md`, `sbom.cdx.json` (CycloneDX 1.6) and `sbom.spdx.json` (SPDX 2.3) from `sbom.json` with license-gen v1.0.0. They cover the wrapper's Go modules and the embedded nats-server release. CI runs `make sbom-check`, which fails when the files are stale.

### Changed

- Embedded **nats-server v2.15.4** (from v2.15.3) in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`; see [nats-server compare v2.15.3...v2.15.4](https://github.com/nats-io/nats-server/compare/v2.15.3...v2.15.4) and the upstream [v2.15.4 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.4).
- Go toolchain **1.27.5** (from 1.26.11) in `go.mod`, CI workflows (`ci.yml`, `govulncheck.yml`, `release.yml`), and Docker builder stages.
- **`golang:1.27.5-alpine`** builder digest pin in `Dockerfile` and `Dockerfile.edge`. `Dockerfile.dev` tracks the same tag.
- **`Dockerfile`** — refresh the **UBI 9 minimal** (`user-stage`, `runtime-staging`) and **UBI 9 micro** (final stage) digest pins. The **alpine 3.22** pin in `Dockerfile.edge` is already current.
- **`github.com/klauspost/compress`** v1.20.2 (from v1.20.0, indirect).
- **golangci-lint v2.16.0** (from v2.12.2) in the `Makefile`, `ci.yml` and `release.yml`; v2.12.2 cannot load Go 1.27 packages.
- Docs (`README.md`, `CONTRIBUTING.md`) — references updated to **Go 1.27.5** and **nats-server v2.15.4** (image tag examples change at release).

### Security

- Rebuild the wrapper and the embedded `nats-server` with **Go 1.27.5**, which fixes standard-library advisories [GO-2026-7037](https://pkg.go.dev/vuln/GO-2026-7037) (CVE-2026-97048), [GO-2026-7039](https://pkg.go.dev/vuln/GO-2026-7039) (CVE-2026-97049), [GO-2026-7049](https://pkg.go.dev/vuln/GO-2026-7049) (CVE-2026-97053), [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051) (CVE-2026-97044) and [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052) (CVE-2026-97047).
- **`github.com/klauspost/compress`** v1.20.2 fixes [GO-2026-6865](https://pkg.go.dev/vuln/GO-2026-6865) (CVE-2026-116591, GHSA-fpmh-frq8-7rj8). The wrapper does not call the affected code; the bump clears the govulncheck module finding.

### Notes

- No wrapper code or `NATS_*` env contract changes. Server behavior changes for this bump are in the upstream [v2.15.4 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.4).

### Documentation

- `docs/` is now the component reference: an overview (`docs/README.md`) and pages for deployment, configuration, reload, accounts and operations, listed in `docs/docs.yaml`. They replace `docs/nats-wrapper.md`.
- Corrected against the code: `NATS_SERVER_BIN` and `NATS_MONITOR_PORT` are read again on each leaf restart, and the claims push uses one connection for all accounts.
- README: a leaf sends no signal for a JWT-only change (it said SIGINT and restart for any non-TLS change).

## [2.15.3] - 2026-11-19

### Changed

- Embedded **nats-server v2.15.3** (from v2.15.2) in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`; see [nats-server compare v2.15.2...v2.15.3](https://github.com/nats-io/nats-server/compare/v2.15.2...v2.15.3) and the upstream [v2.15.3 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.3).
- Embedded `nats-server` is installed with `-trimpath -ldflags="-s -w"`, the same strip flags as `iofog-nats`.
- Docs (`README.md`, `CONTRIBUTING.md`, `docs/nats-wrapper.md`) — version references updated to **nats-server v2.15.3**.

### Notes

- Go toolchain stays **1.26.11**. Upstream release binaries use Go 1.27.4. This image compiles `nats-server` with the image toolchain. No wrapper code or `NATS_*` env contract changes.
- Server behavior changes for this bump are in the upstream [v2.15.3 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.3).

## [2.15.2] - 2026-10-26

### Changed

- Embedded **nats-server v2.15.2** (from v2.15.1) in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`; see [nats-server compare v2.15.1...v2.15.2](https://github.com/nats-io/nats-server/compare/v2.15.1...v2.15.2) and the upstream [v2.15.2 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.2).
- **`golang:1.26.10-alpine`** builder digest pin refreshed in `Dockerfile` and `Dockerfile.edge`. `Dockerfile.dev` still tracks the tag.
- **`Dockerfile`** — refresh the **UBI 9 minimal** digest pin (`user-stage`, `runtime-staging`). UBI 9 micro was already current.
- **`Dockerfile.edge`** — refresh the **alpine 3.22** digest pin (`runtime-staging`).
- Docs (`README.md`, `CONTRIBUTING.md`, `docs/nats-wrapper.md`) — version references updated to **nats-server v2.15.2**.

### Security

- Upstream v2.15.2 fixes auth-callout allowed connection types, a queue-subscription weight amplification in the sublist, OCSP responses bound to the wrong certificate serial, leafnode ACLs implicitly allowing `$MQTT.>`, and MQTT OCSP ignoring `ocsp_peer`.

### Notes

- Go toolchain stays **1.26.10**. Upstream release binaries use Go 1.27.3 for the same `crypto/x509` distrust ([GO-2026-6809](https://pkg.go.dev/vuln/GO-2026-6809)); this image already has that fix from 2.15.1-1. No wrapper code or `NATS_*` env contract changes.
- Leafnode ACLs no longer override allow/deny lists to allow `$MQTT.>`. Fleets that relied on that implicit allow need an explicit MQTT permission.

## [2.15.1-1] - 2026-10-21

Wrapper-only release; embedded upstream server unchanged.

### Changed

- Go toolchain **1.26.10** (from 1.26.9) in `go.mod`, CI workflows (`ci.yml`, `govulncheck.yml`, `release.yml`), and Docker builder stages.
- **`golang:1.26.10-alpine`** builder digest pin in `Dockerfile` and `Dockerfile.edge`. `Dockerfile.dev` tracks the same tag.
- **`Dockerfile`** — refresh digest pins for **UBI 9 minimal** (`user-stage`, `runtime-staging`) and **UBI 9 micro** (final runtime image).
- Docs (`README.md`, `CONTRIBUTING.md`) — Go toolchain references updated to **1.26.10**. Image tag examples updated to **2.15.1-1**.

### Security

- Rebuild the wrapper and the embedded **nats-server v2.15.1** with **Go 1.26.10** so `crypto/x509` `Certificate.Verify` distrusts the compromised intermediates in [GO-2026-6809](https://pkg.go.dev/vuln/GO-2026-6809) ([CVE-2026-111943](https://pkg.go.dev/vuln/GO-2026-6809)). Fixed in Go before 1.26.10.

### Embedded server

- **nats-server v2.15.1** (unchanged). No wrapper code or `NATS_*` env contract changes.

## [2.15.1] - 2026-10-10

### Added

- `docs/nats-wrapper.md` — how `iofog-nats` starts `nats-server`, watches mounts, and applies config, TLS, and JWT changes on a Kubernetes hub and on an edge node. Linked from `README.md`.

### Changed

- Embedded **nats-server v2.15.1** (from v2.15.0) in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`; see [nats-server compare v2.15.0...v2.15.1](https://github.com/nats-io/nats-server/compare/v2.15.0...v2.15.1) and the upstream [v2.15.1 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.1).
- Go toolchain **1.26.9** (from 1.26.6) in `go.mod`, CI workflows (`ci.yml`, `govulncheck.yml`, `release.yml`), and Docker builder stages.
- **`golang:1.26.9-alpine`** builder digest pin in `Dockerfile` and `Dockerfile.edge`. `Dockerfile.dev` tracks the same tag.
- **`Dockerfile`** — refresh the **UBI 9 minimal** digest pin (`user-stage`, `runtime-staging`). UBI 9 micro and Alpine 3.22 pins were already current.
- Docs (`README.md`, `CONTRIBUTING.md`) — version references updated to **nats-server v2.15.1** and **Go 1.26.9**.

### Security

- Rebuild the wrapper and the embedded `nats-server` with **Go 1.26.9**. That clears the reachable `net/http` findings reported by [govulncheck #20](https://github.com/eclipse-iofog/nats-server/actions/runs/38041695913/job/114183055503) (`jspurge.PurgeAccount` calling `nats.Connect`). Go 1.26.9 is the 8 October 2026 security release; details are in the [release announcement](https://www.openwall.com/lists/oss-security/2026/10/08/9).

### Notes

- On top of the 2.15.0 upgrade guide: `max_ha_assets` is now enforced during stream and consumer placement, scale, and move; the legacy `$GR.` gateway reply prefix used by servers before v2.1.2 is gone; auth-callout `auth_users` bypass issues are fixed. No wrapper code or `NATS_*` env contract changes.

## [2.15.0] - 2026-09-26

### Changed

- Embedded **nats-server v2.15.0** (from v2.14.7) in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`; see [nats-server compare v2.14.7...v2.15.0](https://github.com/nats-io/nats-server/compare/v2.14.7...v2.15.0) and the upstream [v2.15.0 release notes](https://github.com/nats-io/nats-server/releases/tag/v2.15.0).
- Wrapper dependency **`github.com/nats-io/nats.go` v1.54.0** (from v1.53.1) for claims push and JetStream account purge.
- Docs (`README.md`, `CONTRIBUTING.md`) — version references updated to **v2.15.0**.

### Notes

- Cluster operators should read the upstream [Upgrade to NATS 2.15](https://docs.nats.io/release-notes/upgrade-to-2.15) guide (desired-state metalayer, default per-stream consumer limit of 1000, leaf/sync behavior). No wrapper code or env contract changes are required.


## [2.14.7] - 2026-09-26

### Changed

- Embedded **nats-server v2.14.7** (from v2.14.5) in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`; includes upstream [v2.14.6](https://github.com/nats-io/nats-server/releases/tag/v2.14.6) and [v2.14.7](https://github.com/nats-io/nats-server/releases/tag/v2.14.7) fixes.
- **`Dockerfile`** (linux/amd64, linux/arm64) — refresh digest pins for **UBI 9 minimal** (`user-stage`, `runtime-staging`) and **UBI 9 micro** (final runtime image).
- **`Dockerfile.edge`** (linux/armv7, linux/riscv64) — refresh digest pins for **alpine 3.22** (`runtime-staging`).
- Docs (`README.md`, `CONTRIBUTING.md`) — version references updated to **v2.14.7**.

### Fixed

- **`scripts/check-dockerfile-digests.sh`** — parse digest-pinned `FROM` lines that use BuildKit flags (e.g. `--platform=$BUILDPLATFORM`) so builder-stage pins are checked and update suggestions preserve the flag.

### Security

- Upstream JetStream stability and correctness fixes in v2.14.6 and v2.14.7, including filestore sync/compaction, Raft catchup signalling, consumer state races, and metalayer stall fixes; see [nats-server compare v2.14.5...v2.14.7](https://github.com/nats-io/nats-server/compare/v2.14.5...v2.14.7) for the full upstream changelog.

## [2.14.5] - 2026-08-20

### Changed

- Embedded **nats-server v2.14.5** (from v2.14.3); includes upstream [v2.14.4](https://github.com/nats-io/nats-server/releases/tag/v2.14.4) and [v2.14.5](https://github.com/nats-io/nats-server/releases/tag/v2.14.5) fixes.
- Go toolchain **1.26.6** (from 1.26.5) in `go.mod`, CI workflows, and Docker builder stages.
- **`golang:1.26.6-alpine`** builder image digest pin in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`.
- **`Dockerfile`** (linux/amd64, linux/arm64) — refresh digest pins for **UBI 9 minimal** and **UBI 9 micro**.
- Wrapper dependency **`github.com/nats-io/nats.go` v1.53.1** (from v1.51.0).

### Security

- Upstream [v2.14.4](https://github.com/nats-io/nats-server/releases/tag/v2.14.4) auth and permission fixes, including TLS `verify_and_map` blank-password bypass, `no_auth_user` with auth callouts, and MQTT `$MQTT.>` subscription bypass; see [nats-server compare v2.14.3...v2.14.5](https://github.com/nats-io/nats-server/compare/v2.14.3...v2.14.5) for the full upstream changelog (JetStream stability, monitoring, and leafnode `dial_timeout` in v2.14.5).

## [2.14.3-2] - 2026-07-25

Wrapper-only release; embedded upstream server unchanged.

### Changed

- **`Dockerfile`** (linux/amd64, linux/arm64) — refresh digest pins for **UBI 9 minimal** (`user-stage`, `runtime-staging`) and **UBI 9 micro** (final runtime image).

### Embedded server

- **nats-server v2.14.3** (unchanged).

## [2.14.3-1] - 2026-07-10

Wrapper-only release; embedded upstream server unchanged.

### Changed

- Go toolchain **1.26.5** (from 1.26.4) in `go.mod`, CI workflows, and Docker builder stages.
- **`golang:1.26.5-alpine`** builder image digest pin in `Dockerfile`, `Dockerfile.dev`, and `Dockerfile.edge`.
- Release workflow (`.github/workflows/release.yml`) — disable setup-go module cache and Docker Buildx GHA layer cache for reproducible cold release builds.

### Embedded server

- **nats-server v2.14.3** (unchanged).

## [2.14.3] - 2026-07-04

### Changed

- Embedded **nats-server v2.14.3** (from v2.14.2).

### Security

- Upstream patch for [GHSA-hmmp-q8cx-v964](https://github.com/nats-io/nats-server/security/advisories/GHSA-hmmp-q8cx-v964) (`no_auth_user` connection restriction bypass); see [nats-server v2.14.3](https://github.com/nats-io/nats-server/releases/tag/v2.14.3) for full upstream fixes (JWT claim updates, JetStream/Raft stability, leaf/service import fixes).

## [2.14.2] - 2026-06-15

### Added

- Root `NOTICE` (EPL-2.0); per-file copyright blocks removed from Go sources.
- golangci-lint v2, unit tests, and Makefile quality targets (`lint`, `fmt-check`, `vulncheck`, `security-code`).
- CI workflow (`.github/workflows/ci.yml`) — lint, test, and Docker runtime smoke on `develop` (all four platforms).
- Weekly `govulncheck` workflow (`.github/workflows/govulncheck.yml`).
- `.github/actions/set-build-env` composite action for dual-mirror registry and OCI label variables.
- Release workflow (`.github/workflows/release.yml`) — multi-arch GHCR publish on `v*` tags only.
- `Dockerfile.edge` for **linux/arm/v7** and **linux/riscv64** (Alpine 3.22 runtime).
- Multi-arch manifest merge (`:2.14.2`, `:latest`, `:main` on each release).
- **`curl`** and **`grep`** in production images on all platforms for in-container healthchecks.
- CI runtime smoke test: `test/fixtures/ci/server.conf` and `scripts/docker-smoke.sh` verify `/healthz` from the runner and in-container `curl`.
- Public docs: README badges, `CONTRIBUTING.md` dual-mirror workflow.

### Changed

- Embedded **nats-server v2.14.2** (from v2.12.x lineage).
- Go toolchain **1.26.4** (`go.mod`, builder stages, CI).
- **`NATS_TLS_DIR`** is the primary TLS directory env var; **`NATS_SSL_DIR`** remains as a deprecated fallback when `NATS_TLS_DIR` is unset.
- UBI production image: static `CGO_ENABLED=0` binaries; runtime adds `ca-certificates`, `tzdata`, `curl-minimal`, and `grep`.
- Renamed `Dockerfile-dev` → `Dockerfile.dev` (local debug image with nats-cli; not published).
- Replaced legacy push-on-every-branch CI with develop checks + tag-only release publish.

### Removed

- **nats-cli** from production container images.
- Legacy `.github/workflows/push.yaml`.

### Security

- SHA-pinned GitHub Actions and Docker base images.
- `govulncheck` and `gosec` integrated into CI and Makefile.
