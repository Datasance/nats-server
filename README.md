# NATS Server for Eclipse ioFog

[![CI](https://github.com/eclipse-iofog/nats-server/actions/workflows/ci.yml/badge.svg)](https://github.com/eclipse-iofog/nats-server/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/eclipse-iofog/nats-server?include_prereleases)](https://github.com/eclipse-iofog/nats-server/releases)
[![Go](https://img.shields.io/badge/Go-1.27.5-blue.svg)](https://go.dev/)
[![License](https://img.shields.io/badge/License-EPL--2.0-blue.svg)](LICENSE)
[![govulncheck](https://github.com/eclipse-iofog/nats-server/actions/workflows/govulncheck.yml/badge.svg)](https://github.com/eclipse-iofog/nats-server/actions/workflows/govulncheck.yml)

**Upstream:** [eclipse-iofog/nats-server](https://github.com/eclipse-iofog/nats-server) · **Datasance distribution:** [Datasance/nats-server](https://github.com/Datasance/nats-server)

NATS server image for use on **Eclipse ioFog**  and **Datasance PoT** (Kubernetes or edge with Edgelet). Config, account config, and TLS certs are provided via **volume mounts**; the wrapper starts [nats-server](https://github.com/nats-io/nats-server) v2.15.4 and watches for file changes, triggering reload (SIGHUP) or restart (leaf mode, non-TLS changes) as appropriate.

Both **Kubernetes** (ioFog-controller mounting ConfigMaps/Secrets) and **Edgelet** (Edgelet binding config) use the same contract: mount the server config, account config, and TLS directory at the paths below (or override with env vars).

How the wrapper starts `nats-server`, watches those mounts, and applies changes on a Kubernetes hub and on an Edgelet node is described in the reference, starting at [docs/README.md](docs/README.md). The same pages publish at [docs.datasance.com/reference/nats-server](https://docs.datasance.com/reference/nats-server/).

## Environment variables

| Variable            | Default                   | Description                                                                 |
| ------------------- | ------------------------- | --------------------------------------------------------------------------- |
| `NATS_CONF`         | `/etc/nats/config/server.conf`   | Server config file path (passed to nats-server as `-c`).                    |
| `NATS_ACCOUNTS`     | `/etc/nats/config/accounts.conf` | Account config file; watched for changes, which are checked and applied like a server config change. |
| `NATS_TLS_DIR`      | `/etc/nats/certs`           | Directory for TLS material; watched for changes and triggers reload.        |
| `NATS_SSL_DIR`      | (deprecated fallback)     | Deprecated; used only when `NATS_TLS_DIR` is unset.                         |
| `NATS_JWT_DIR`      | `/home/runner/nats/jwt`     | Writable resolver directory of nats-server (server config must point here). The wrapper prepares it from `NATS_JWT_MOUNT_DIR` before each start of nats-server and never writes it while nats-server runs. |
| `NATS_JWT_MOUNT_DIR`| `/tmp/nats/jwt`             | Read-only mount (e.g. K8s/ioFog) with account JWTs (`<account>.jwt`) and operator-signed delete claims (`<account>.delete-claim`). Watched; changes go to the running server as claims (see below). |
| `NATS_SERVER_MODE`  | `server`                   | `server` or `leaf`. Config changes, TLS, creds and account claims are handled the same way in both. `leaf` also restarts nats-server when a delete claim can't be applied (see below). |
| `NATS_CREDS_DIR`    | `/etc/nats/creds/`          | Directory for creds files; watched. A change sends no signal: nats-server reads credentials files at each connect. |
| `NATS_SERVER_BIN`   | `/home/runner/bin/nats-server` | Path to the nats-server binary (override for local dev, e.g. `nats-server`). |
| `NATS_MONITOR_PORT` | `8222`                    | HTTP monitoring port (nats-server `-m`). Set to `0` to disable.             |
| `NATS_SYS_USER_CRED_PATH` | (none)              | Path to system account user credentials file. If not absolute, resolved relative to `NATS_CREDS_DIR`. When set, the wrapper sends account JWTs and delete claims to the running server, calls the JetStream Account Purge API for accounts removed from the resolver (see below), applies reloadable config changes with a `$SYS.REQ.SERVER.<id>.RELOAD` request, and runs the watchdog. Unset: reloads use SIGHUP, and account changes reach nats-server at its next start. |
| `NATS_CLIENT_URL`   | `nats://127.0.0.1:4222`, or `tls://127.0.0.1:4222` when a CA is known (`NATS_CA_PATH`) | URL the wrapper uses for the purge, the account claims, the reload request and the watchdog. It must reach the local server, not a cluster address. |
| `NATS_CA_PATH`      | `$NATS_TLS_DIR/$NATS_MQTT_CERT_NAME/ca.crt` when `NATS_MQTT_CERT_NAME` is set, else none | CA certificate (PEM) the wrapper trusts for its own connections to nats-server. If not absolute, resolved relative to `NATS_TLS_DIR`. When a CA is known, the wrapper connects with TLS (see below). |
| `NATS_JETSTREAM_STORE_DIR` | (none)            | JetStream store directory (same as `jetstream.store_dir` in server config). If unset, the wrapper reads it from the running server's `/varz`, then tries to parse it from the server config file. |
| `NATS_WATCHDOG_INTERVAL` | `30s`               | Time between watchdog probes (a Go duration). `0` turns the watchdog off. The watchdog also needs `NATS_SYS_USER_CRED_PATH`. |
| `NATS_WATCHDOG_TIMEOUT` | `10s`                | Time limit for one watchdog probe. |
| `NATS_WATCHDOG_FAILURES` | `3`                 | Failed probes in a row after which the watchdog restarts nats-server. |
| `NATS_WATCHDOG_MAX_RESTARTS` | `3`             | Watchdog restarts allowed within `NATS_WATCHDOG_RESTART_WINDOW`. Past that, the watchdog logs an error and stops restarting. `0` means no limit. |
| `NATS_WATCHDOG_RESTART_WINDOW` | `30m`         | Sliding window for `NATS_WATCHDOG_MAX_RESTARTS`. |
| `NATS_SHUTDOWN_TIMEOUT` | `8s`                 | On SIGTERM or SIGINT, how long the wrapper waits for nats-server to exit before it sends SIGKILL. Keep it below the container stop timeout (Docker default `10s`, Kubernetes default `30s`). |
| `NATS_SHUTDOWN_LAME_DUCK` | `false`            | `true` stops nats-server with lame duck mode (SIGUSR2) instead of SIGTERM. Raise `NATS_SHUTDOWN_TIMEOUT` above `lame_duck_duration` (nats-server default `2m`). |
| `NATS_JETSTREAM_PURGE` | `true`                | `false` turns the JetStream account purge off; the wrapper then only logs accounts that have data but no JWT. |
| `NATS_JETSTREAM_PURGE_GRACE` | `1h`            | How long an account must stay missing from the resolver before its JetStream data is purged. `0` purges at once. |

The server config file may use **environment variable placeholders** (e.g. `$SERVER_NAME`, `$HUB_NAME`). NATS resolves these from the process environment; the wrapper preserves the container environment when starting nats-server so K8s/ioFog-injected vars are available.

## Volume mounts

- **Server config**: Mount the NATS server config file at `NATS_CONF`. It may `include` the account file and reference cert paths under `NATS_TLS_DIR`.
- **Account config**: Mount at `NATS_ACCOUNTS` (or include it from the server config via a relative path).
- **JetStream store**: a volume at `store_dir`. The wrapper keeps a marker file there (see below).
- **TLS certs**: Mount TLS material (e.g. `ca.crt`, `tls.crt`, `tls.key`) under `NATS_TLS_DIR` (or subdirs). Paths in the server config should match the mount location.

## Reload behaviour

The wrapper watches `NATS_CONF`, `NATS_ACCOUNTS`, `NATS_TLS_DIR`, `NATS_JWT_MOUNT_DIR` and `NATS_CREDS_DIR`. A watcher starts when its path appears and is started again when it fails or its directory is replaced, and every minute the wrapper compares the watched files with what it last applied, so a missed event is still handled. Each change to `NATS_CONF` or `NATS_ACCOUNTS` is checked against the config the running server loaded, with `nats-server -t --test_reload`, in **server** and **leaf** mode. A change that can be reloaded is applied with a reload request (`$SYS.REQ.SERVER.<id>.RELOAD`, falling back to **SIGHUP**), so leaf remote changes no longer restart the server. A change that needs a restart gets **SIGINT** and a restart. An invalid config is logged and not applied; nats-server keeps running with the loaded config. TLS changes send **SIGHUP**. Creds changes send nothing, because nats-server reads credentials files at each connect. See [docs/reload.md](docs/reload.md).

## TLS on the client port

When the client port of nats-server has a `tls` block, the wrapper needs its CA: `NATS_CA_PATH`, or by default the `ca.crt` next to the MQTT certificate (`NATS_MQTT_CERT_NAME`). It then connects to `tls://127.0.0.1:4222` and checks the server certificate against that CA, so the certificate must list `127.0.0.1`. If the local server offers no TLS at all, the wrapper connects without it and logs that once; a certificate it can't verify is an error and never falls back. With an explicit `NATS_CLIENT_URL`, the wrapper uses that URL and never falls back. See [docs/configuration.md](docs/configuration.md#tls-for-the-wrappers-own-connections).

## Accounts

Before each start of nats-server, the wrapper prepares `NATS_JWT_DIR` from the mount: it writes each account JWT unless the directory holds a newer one or a delete claim or tombstone covers it, and removes the JWTs of accounts that left the mount. While nats-server runs, the wrapper never writes to `NATS_JWT_DIR`. Like `nsc push`, it sends new or changed account JWTs to `$SYS.REQ.CLAIMS.UPDATE` and new delete claims (`<account>.delete-claim`, an operator-signed generic JWT listing the account) to `$SYS.REQ.CLAIMS.DELETE`, as the system user, and logs every refusal. A deleted account is locked out without a restart, and nats-server keeps a tombstone that refuses older JWTs for it. This needs `resolver { allow_delete: true }`; don't set `hard_delete`, which drops the tombstone. An account JWT that leaves the mount without a delete claim was not deleted (for example its last workload moved to another node); nats-server keeps it until its next start. A **leaf** restarts nats-server only when a delete claim can't be applied: the server refused it (`allow_delete: false`) or could not get it (`NATS_SYS_USER_CRED_PATH` unset). See [docs/accounts.md](docs/accounts.md).

## Watchdog

When `NATS_SYS_USER_CRED_PATH` is set, the wrapper checks every `NATS_WATCHDOG_INTERVAL` that nats-server still routes messages. A probe publishes to the probe connection's own subscription and waits for the message, then requests `$SYS.REQ.SERVER.<id>.CONNZ`. Failures count only after one probe has passed since nats-server started. After `NATS_WATCHDOG_FAILURES` failed probes in a row, the wrapper sends `SIGQUIT` to nats-server, which prints every goroutine stack to the log and exits, and starts it again. See [docs/operations.md](docs/operations.md#watchdog).

## Shutdown

The wrapper handles SIGTERM and SIGINT, for example from `docker stop` or a Kubernetes pod deletion. It stops the watchdog and any restart, sends SIGTERM to nats-server (or SIGUSR2 for lame duck mode when `NATS_SHUTDOWN_LAME_DUCK=true`), and exits with nats-server's exit status. If nats-server is still running after `NATS_SHUTDOWN_TIMEOUT`, or a second signal arrives, the wrapper sends SIGKILL and exits with status `1`.

## JetStream store on a mode or domain change

A JetStream store belongs to the server mode (`NATS_SERVER_MODE`) and JetStream domain that wrote it. The wrapper records both in `.iofog-nats-store.json` in the store directory. When one of them differs at a start of nats-server, the wrapper renames `<store_dir>/jetstream` to `<store_dir>/jetstream.prev-<old mode>-<date>` and nats-server starts with an empty store. Only the latest such copy is kept, and a store without streams is deleted instead. See [docs/operations.md](docs/operations.md#change-the-server-mode-or-jetstream-domain).

## Encryption key repair after a power cut

When the `jetstream` block sets an encryption key, the wrapper checks the `meta.key` file of each stream, consumer and cluster group before each start of nats-server. A power cut can leave this file empty, and a clustered nats-server crashes on it at every start. The wrapper renames a file that is too short to be valid to `meta.key.bad-<date>`, together with the index or consumer state that only this key can read. Messages stay in place and nothing is deleted. A stream whose messages the configured key can't open is left as it is. [Repair after a power cut](docs/operations.md#repair-after-a-power-cut) says what to do next.

## JetStream account purge (reconcile on account removal)

When an account is removed from the JWT resolver directory, NATS no longer accepts that account but JetStream may still hold its data. The wrapper compares the accounts that have JetStream data on disk (subdirectories under the JetStream store directory) with the resolver accounts (`NATS_JWT_DIR`). It purges an account through the JetStream Account Purge API (`$JS.API.ACCOUNT.PURGE.{account}`), with the system account credentials, only when:

- the account has a JetStream directory but no JWT file in `NATS_JWT_DIR`;
- the running nats-server's resolver doesn't list it either (`$SYS.REQ.CLAIMS.LIST`), so a wrong `NATS_JWT_DIR` never causes a purge;
- the account has been missing for at least `NATS_JETSTREAM_PURGE_GRACE` (default `1h`). The missing time is counted between checks and kept in `.iofog-nats-purge-pending.json` in the JetStream store directory, so it survives restarts. A gap between two checks adds at most 20 minutes, so downtime or a wall clock that jumps forward never shortens the grace period. An account that comes back within the grace period keeps its data.

A removed account can stay loaded in a `server`-mode nats-server, which reloads with SIGHUP. Its streams are still purged after the grace period.

After the purge request, the wrapper removes the account's directory from the store when it holds no files.

The check runs once after startup, after each JWT change, and every 10 minutes. Any doubt skips the purge and logs an error: no answer from nats-server, or an unreadable state file (delete the file to start the grace period again). `$SYS.REQ.CLAIMS.LIST` needs the `full` or `cache` resolver. Set `NATS_SYS_USER_CRED_PATH` (and optionally `NATS_JETSTREAM_STORE_DIR`, or rely on parsing from the server config) to enable the purge; `NATS_JETSTREAM_PURGE=false` turns it off.

## Container image

| Platform | Dockerfile | Base | Registry example |
|----------|------------|------|------------------|
| linux/amd64, linux/arm64 | `Dockerfile` | UBI 9 micro (Red Hat certified) | `ghcr.io/datasance/nats:2.15.4` |
| linux/arm/v7, linux/riscv64 | `Dockerfile.edge` | Alpine 3.22 | same manifest tag |

- **User**: non-root `runner` (uid 10000).
- **Production binaries**: `iofog-nats` (entrypoint), `nats-server` v2.15.4, **`curl`**, and **`grep`** for in-container healthchecks. **No nats-cli** in published images.
- **Healthcheck**: UBI has no shell — use exec form, e.g. `["CMD", "/usr/bin/curl", "-f", "http://127.0.0.1:8222/healthz"]`. Edge images include `/bin/sh` for `CMD-SHELL` (e.g. `curl … | grep -q`).
- **Release tags** (on `v*` git tag only): `:semver` (e.g. `:2.15.4`). A final tag, `vX.Y.Z` or the wrapper-only `vX.Y.Z-N`, also moves `:latest` and `:main` to the same digest; a pre-release such as `vX.Y.Z-rc.1` does not.

Use **`Dockerfile.dev`** locally when you need nats-cli for debugging; it is not published to GHCR.

## CI

| Workflow | Purpose |
|----------|---------|
| [`.github/workflows/ci.yml`](.github/workflows/ci.yml) | Lint, test, Docker runtime smoke per arch (`/healthz` via host and in-container `curl`) |
| [`.github/workflows/govulncheck.yml`](.github/workflows/govulncheck.yml) | Weekly dependency vulnerability scan |
| [`.github/workflows/release.yml`](.github/workflows/release.yml) | Multi-arch GHCR publish on `v*` tag push |

## Build

```bash
make build
# or
go build -o bin/iofog-nats ./cmd/iofog-nats
```

Other targets: `make test`, `make lint`, `make clean`, `make docker-build` (image name via `IMAGE=...`).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

See [LICENSE](LICENSE) and [NOTICE](NOTICE).
