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
| `NATS_CLIENT_URL` | `nats://127.0.0.1:4222` | Where the wrapper connects for the purge and the claims. |
| `NATS_JETSTREAM_STORE_DIR` | From `/varz`, else parsed from the server config | Overrides `jetstream.store_dir` for the account purge only. It doesn't change the server's store path. A relative path is joined to the directory of `NATS_CONF`. |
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
- `NATS_SYS_USER_CRED_PATH` and `NATS_CLIENT_URL`, for each reload request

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

Release tags are created on a `v*` git tag: the version, `latest` and `main`, all on one multi-platform manifest.
