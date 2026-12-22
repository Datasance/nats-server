---
title: NATS configuration
description: Environment variables the iofog-nats wrapper reads, their defaults, the directories the image creates, and the published container images.
audience: operator
---

# NATS configuration

This page lists the environment variables `iofog-nats` reads, the directories the image creates and what the published images contain. For the values the Controller and the Kubernetes operator set, see [NATS deployment](deployment.md).

## Environment variables

The wrapper reads only these variables. Unset means the default. There is no product-specific runtime switch.

| Variable | Default | Effect |
| --- | --- | --- |
| `NATS_CONF` | `/etc/nats/config/server.conf` | Passed to `nats-server` as `-c`. Watched and hashed. |
| `NATS_ACCOUNTS` | `/etc/nats/config/accounts.conf` | Watched when the file exists at startup. |
| `NATS_TLS_DIR` | `/etc/nats/certs` | Watched when the directory exists at startup. Takes precedence over `NATS_SSL_DIR`. |
| `NATS_SSL_DIR` | None | Deprecated. Used only when `NATS_TLS_DIR` is unset, with one warning in the log. |
| `NATS_JWT_DIR` | `/home/runner/nats/jwt` | Writable resolver directory. The wrapper writes it only before `nats-server` starts. Not watched. The server config must set `resolver.dir` to this path. |
| `NATS_JWT_MOUNT_DIR` | `/tmp/nats/jwt` | Read-only source of `*.jwt` account JWTs and `*.delete-claim` delete claims. Watched; see [NATS accounts](accounts.md). |
| `NATS_SERVER_MODE` | `server` | `leaf` selects the leaf rules. Any other value, after trimming and lower-casing, selects the server rules. |
| `NATS_CREDS_DIR` | `/etc/nats/creds/` | Watched. Also the base for a relative `NATS_SYS_USER_CRED_PATH`. |
| `NATS_SERVER_BIN` | `/home/runner/bin/nats-server` | The child binary. Override it for local runs. |
| `NATS_MONITOR_PORT` | `8222` | Passed as `-m` when it is between `1` and `65535`. `0` leaves out `-m`. A value that isn't a number in `0` to `65535` falls back to `8222`. |
| `NATS_SYS_USER_CRED_PATH` | None | System account user credentials. Required for the JetStream purge and for sending account JWTs and delete claims to the running server. Empty skips both; account changes then reach `nats-server` at its next start. A relative path is joined to `NATS_CREDS_DIR`. |
| `NATS_CLIENT_URL` | `nats://127.0.0.1:4222`; `tls://127.0.0.1:4222` when a CA is known (`NATS_CA_PATH`) | Where the wrapper connects for the purge, the claims, the reload request and the watchdog. |
| `NATS_CA_PATH` | `<NATS_TLS_DIR>/<NATS_MQTT_CERT_NAME>/ca.crt` when `NATS_MQTT_CERT_NAME` is set, else none | PEM file with the CA certificates that sign the server certificate of the client port. Turns TLS on for the wrapper's own connections; see [TLS for the wrapper's own connections](#tls-for-the-wrappers-own-connections). A relative path is joined to `NATS_TLS_DIR`. |
| `NATS_MQTT_CERT_NAME` | None | Folder of the MQTT certificate under `NATS_TLS_DIR`. Used only for the default of `NATS_CA_PATH`. |
| `NATS_JETSTREAM_STORE_DIR` | From `/varz`, else parsed from the server config | Overrides `jetstream.store_dir` for the account purge. The [mode and domain check](operations.md#change-the-server-mode-or-jetstream-domain) uses it only when the server config has no readable `store_dir`. It doesn't change the server's store path. A relative path is joined to the directory of `NATS_CONF`. |
| `NATS_WATCHDOG_INTERVAL` | `30s` | Time between watchdog probes, as a Go duration such as `30s` or `1m`. `0` turns the watchdog off. An invalid or negative value falls back to `30s`. See [Watchdog](operations.md#watchdog). |
| `NATS_WATCHDOG_TIMEOUT` | `10s` | Time limit for one probe. An invalid, zero or negative value falls back to `10s`. |
| `NATS_WATCHDOG_FAILURES` | `3` | Failed probes in a row after which the watchdog restarts `nats-server`. A value below `1` falls back to `3`. |
| `NATS_WATCHDOG_MAX_RESTARTS` | `3` | Watchdog restarts allowed within `NATS_WATCHDOG_RESTART_WINDOW`. Past that, the watchdog logs an error and leaves `nats-server` running. `0` means no limit. A negative or invalid value falls back to `3`. |
| `NATS_WATCHDOG_RESTART_WINDOW` | `30m` | Sliding window for `NATS_WATCHDOG_MAX_RESTARTS`. An invalid, zero or negative value falls back to `30m`. |
| `NATS_SHUTDOWN_TIMEOUT` | `8s` | On SIGTERM or SIGINT, how long the wrapper waits for `nats-server` to exit before it sends SIGKILL. Keep it below the container stop timeout (Docker default `10s`). An invalid, zero or negative value falls back to `8s`. |
| `NATS_SHUTDOWN_LAME_DUCK` | `false` | `true` stops `nats-server` with lame duck mode (SIGUSR2) instead of SIGTERM. Set `NATS_SHUTDOWN_TIMEOUT` above the server's `lame_duck_duration`. An invalid value falls back to `false`. |
| `NATS_JETSTREAM_PURGE` | `true` | `false` turns the JetStream account purge off. An invalid value falls back to `true`. |
| `NATS_JETSTREAM_PURGE_GRACE` | `1h` | Time an account must stay missing from the resolver before its JetStream data is purged. `0` purges at once. An invalid or negative value falls back to `1h`. |

The wrapper passes its whole environment to `nats-server`. Other variables, such as `SELFNAME`, `SERVER_NAME`, `JETSTREAM_KEY` and the port variables, reach `nats-server` without the wrapper reading them. A `$NAME` left in the server config is expanded by `nats-server` from that environment.

### When variables are read

Most variables are read once, at startup. These are read again when the wrapper handles a change:

- `NATS_SERVER_MODE`, when the wrapper handles a change
- `NATS_JETSTREAM_STORE_DIR` and `NATS_MONITOR_PORT`, for each purge check
- `NATS_SERVER_BIN` and `NATS_MONITOR_PORT`, for each config check and each restart of `nats-server`
- `NATS_SYS_USER_CRED_PATH`, `NATS_CLIENT_URL` and `NATS_CA_PATH`, for each reload request

## TLS for the wrapper's own connections

The wrapper is a client of the `nats-server` it runs. When the client port has a `tls` block, the wrapper needs the CA of the server certificate. By default it uses `ca.crt` in the MQTT certificate folder, which fits a client port that uses the MQTT certificate. Set `NATS_CA_PATH` for any other CA. The certificate must list `127.0.0.1`, the address the wrapper dials. The wrapper sends no client certificate, so the `tls` block of the client port can't use `verify: true`.

| `NATS_CLIENT_URL` | CA | Server has no TLS | Server has a `tls` block |
| --- | --- | --- | --- |
| Unset | None | Plain | TLS, checked against the system CAs |
| Unset | Known | Plain, logged once | TLS |
| `tls://...` | Any | Error | TLS |
| `nats://...` | Any | Plain | TLS |

Without a CA, TLS connections trust the system CAs, so a server certificate from a private CA fails. The wrapper connects without TLS only when the server offers none. A certificate it can't verify, or a CA file it can't read, is an error: claims, purge and the watchdog don't work until it is fixed, and a config change is applied with `SIGHUP` instead of the reload request.

The CA file is read again at each connection, so a rotated CA needs no restart. The wrapper connects only to the server in the URL, never to a cluster peer it advertises.

Adding or removing the `tls` block is a reload, and the container keeps running. Connections that are already open stay as they are until they close; the claims and watchdog clients keep one each. New connections follow the server.

Don't set `allow_non_tls` in the server config. It applies to the whole server, so the MQTT port accepts plain connections too, and `nats-server` can't reload it.

## Child process

The wrapper starts `nats-server` with:

```text
nats-server -c <NATS_CONF> -m <NATS_MONITOR_PORT>
```

The working directory is the directory of the server config, so a relative `include` resolves next to that file. Standard output and standard error of `nats-server` go to the wrapper log. The wrapper reads both to the end before it handles the exit, so output written just before the child exits, such as a goroutine dump, is logged in full.

If the child exits and neither a leaf restart nor the watchdog asked for a restart, the wrapper exits too: with status `1` when the child failed and `0` when it exited cleanly.

On SIGTERM or SIGINT the wrapper stops starting and probing `nats-server`, sends it SIGTERM (SIGUSR2 with `NATS_SHUTDOWN_LAME_DUCK=true`) and exits with its exit status. If the child is still running after `NATS_SHUTDOWN_TIMEOUT`, or a second signal arrives, the wrapper sends SIGKILL and exits with status `1`.

## Image file system

These directories exist in the image before any volume is mounted. A mount hides the image directory at the same path.

| Path | Purpose |
| --- | --- |
| `/home/runner/bin` | `iofog-nats` and `nats-server` |
| `/home/runner/nats/jwt` | Default writable JWT directory |
| `/home/runner/data` | JetStream store when the platform mounts it here |
| `/home/runner/run` | Holds `nats.pid`, the `pid_file` in the Controller templates |

`/etc/nats/config`, `/etc/nats/certs`, `/etc/nats/creds` and `/tmp/nats/jwt` aren't in the image. The platform's mounts create them.

## Container images

| Platform | Dockerfile | Base |
| --- | --- | --- |
| `linux/amd64`, `linux/arm64` | `Dockerfile` | UBI 9 micro |
| `linux/arm/v7`, `linux/riscv64` | `Dockerfile.edge` | Alpine, copied into a scratch image |

Published images run as `runner` (user ID `10000`). They include `curl` and `grep` for health checks and don't include `nats-cli`. Only the edge image has a shell. `Dockerfile.dev` adds `nats-cli` for local debugging and isn't published.

Release tags are created on a `v*` git tag, on one multi-platform manifest. The version tag is always created. `latest` and `main` move only for a final tag: `vX.Y.Z`, or `vX.Y.Z-N` for a wrapper-only release. A pre-release such as `vX.Y.Z-rc.1` leaves them where they are.
