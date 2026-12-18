---
title: NATS reload
description: How iofog-nats starts nats-server, which paths it watches, and how it chooses between SIGHUP, a restart and a JWT sync for each change.
audience: operator
---

# NATS reload

This page describes how `iofog-nats` starts `nats-server`, which files it watches, and how it applies a change in `server` mode and in `leaf` mode.

## Startup

1. Read the `NATS_*` settings from the environment. See [NATS configuration](configuration.md).
2. Wait until `NATS_CONF` exists. The wrapper checks once a second, up to 30 times, which covers a volume that isn't visible yet when the process starts. If the file is still missing, the process exits.
3. Hash `NATS_CONF` with SHA-256. Later config changes are compared with this hash.
4. If `NATS_JWT_MOUNT_DIR` is a directory, copy its `*.jwt` files into `NATS_JWT_DIR`. See [JWT sync](accounts.md#jwt-sync). A sync error is logged and startup continues.
5. Start `nats-server`.
6. After 3 seconds, run the JetStream account purge check, then every 10 minutes. See [JetStream account purge](accounts.md#jetstream-account-purge).
7. Start the watchers for the paths that exist at this point.

A watcher doesn't start later if its path appears after startup. `NATS_ACCOUNTS`, `NATS_TLS_DIR`, `NATS_JWT_MOUNT_DIR` and `NATS_CREDS_DIR` are watched only when they exist at startup. The server config is always watched, because the wrapper waits for it.

## Watched paths

The wrapper watches with `fsnotify`. Each watcher debounces events for 500 milliseconds, then reports a cause. The wrapper collects causes for another 500 milliseconds, so it handles a burst of writes about one second after the last event.

| Cause | Path | Watcher | Events that count |
| --- | --- | --- | --- |
| `config` | `NATS_CONF` | The parent directory. Events for `NATS_CONF` and for the `..data` link in that directory count; others are ignored. | Create, Write |
| `accounts` | `NATS_ACCOUNTS` | The same file watcher, only when the file exists at startup | Create, Write |
| `tls` | `NATS_TLS_DIR` | The directory and the folders directly under it | Create, Write, Remove |
| `jwt` | `NATS_JWT_MOUNT_DIR` | The same directory watcher | Create, Write, Remove |
| `creds` | `NATS_CREDS_DIR` | The same directory watcher | Create, Write, Remove |

The directory watcher doesn't go deeper than one level of folders. A folder created directly under the watched directory while the process runs is added to the watch. Rename and chmod events don't count.

Kubernetes updates a ConfigMap volume by swapping the `..data` link, so `server.conf` itself gets no event. The file watcher also counts a Create on `..data` in the same directory. In leaf mode, the content hash then decides whether `server.conf` really changed (see below). The accounts watcher also counts `..data` and has no hash check, so a leaf whose `NATS_ACCOUNTS` file is in the same ConfigMap volume restarts on every update of that ConfigMap.

This needs `NATS_CONF` at the root of the volume, because `..data` sits there. Kubernetes never updates a ConfigMap mounted with `subPath`, so no event arrives; restart the pod instead.

The Controller and the operator don't mount `accounts.conf`. Account state lives in the JWT resolver directory. The accounts watcher is for a deployment that puts that file next to the server config.

### Config content hash

When `config` is one of the causes, the wrapper hashes `NATS_CONF` again:

- Same hash as last time: `config` is dropped for this round.
- Different hash: the wrapper stores the new hash and keeps `config`.
- The file can't be read: `config` stays.

This only changes what a leaf does. In `server` mode the wrapper still sends `SIGHUP`, even when the only cause was a config file with the same content. The hash keeps a leaf from restarting when a ConfigMap is written again with identical bytes.

## How a change is applied

All watchers report to one collector. Causes that arrive within its 500-millisecond window are merged, and one handler runs for the set. The handler:

1. Applies the config hash rule.
2. If `jwt` is a cause, syncs the mount into `NATS_JWT_DIR` before any signal.
3. Sends `SIGHUP`, restarts the child or does nothing, from the table that follows.
4. If `jwt` is a cause, waits 3 seconds in the background, then runs the JetStream account purge and pushes the account claims. This doesn't hold up the next change.

The wrapper reads `NATS_SERVER_MODE` again at this point. `leaf` selects the leaf rules. Any other value selects the server rules.

| Mode | Causes | What the wrapper does |
| --- | --- | --- |
| `server` | Any, including only an unchanged config file | Sends `SIGHUP`. `nats-server` reloads the config, the TLS files and the resolver directory. |
| `leaf` | `config`, `accounts` or `creds`, with or without other causes | Sends `SIGINT`, waits for `nats-server` to exit, then starts it again with the same config path. The restart also loads new TLS files. |
| `leaf` | `jwt`, and an account left the mount | Restarts `nats-server` the same way, because it keeps a removed account loaded until it restarts. |
| `leaf` | `tls`, with no restart from the rows above | Sends `SIGHUP`. A leaf reloads TLS certificates in place. |
| `leaf` | `jwt` only, no account removed | Sends no signal. The JWT files are already copied, and the claims push 3 seconds later tells the running server about them. |

The handler sends nothing once the wrapper is shutting down. See [Child process](configuration.md#child-process).

Signals go to the child process, not to the wrapper. A failed signal is logged and the wrapper keeps running.

For a restart, the wrapper sets a flag, sends `SIGINT` and waits for the child to exit. When the exit arrives with the flag set, it starts `nats-server` again and keeps running. A child exit without the flag ends the wrapper. See [Child process](configuration.md#child-process).

## Source map

| Behaviour | File |
| --- | --- |
| Startup, collector, signal choice, purge trigger | `cmd/iofog-nats/main.go` |
| Environment defaults | `internal/config/env.go` |
| File watcher | `internal/watch/config.go` |
| Directory watcher | `internal/watch/dir.go` |
| Child process, `SIGHUP`, `SIGINT` | `internal/nats/nats.go`, `internal/exec/exec.go` |
