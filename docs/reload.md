---
title: NATS reload
description: How iofog-nats starts nats-server, which paths it watches, and how it checks each config change and chooses between a reload, a restart and leaving the running config in place.
audience: operator
---

# NATS reload

This page describes how `iofog-nats` starts `nats-server`, which files it watches, and how it applies a change in `server` mode and in `leaf` mode.

## Startup

1. Read the `NATS_*` settings from the environment. See [NATS configuration](configuration.md).
2. Wait until `NATS_CONF` exists. The wrapper checks once a second, up to 30 times, which covers a volume that isn't visible yet when the process starts. If the file is still missing, the process exits.
3. Hash every file in the directory of `NATS_CONF`, and `NATS_ACCOUNTS` if it lives elsewhere, with SHA-256. Later changes are compared with this hash.
4. Prepare `NATS_JWT_DIR` from `NATS_JWT_MOUNT_DIR`. See [Before nats-server starts](accounts.md#before-nats-server-starts). An error is logged and startup continues. This step runs before every start of `nats-server`, not only the first.
5. Copy the config directory to a private snapshot, move the JetStream store aside if the server mode or JetStream domain changed (see [Change the server mode or JetStream domain](operations.md#change-the-server-mode-or-jetstream-domain)), repair encryption key files that a power cut left empty (see [Repair after a power cut](operations.md#repair-after-a-power-cut)), then start `nats-server`. The snapshot is the config the running server loaded. It is copied again at each start and after each confirmed reload.
6. After 3 seconds, run the JetStream account purge check, then every 10 minutes. See [JetStream account purge](accounts.md#jetstream-account-purge).
7. Start the watchers. After 3 seconds, send the account claims of the mount (see [While nats-server runs](accounts.md#while-nats-server-runs)).

Each watcher runs under a supervisor. A watcher whose path doesn't exist yet starts when the path appears, checked every 2 seconds. A watcher that stops (its directory was removed or replaced, or `fsnotify` failed or lost events) is started again after 1 second, then after up to 30 seconds when it keeps failing. Events can be lost while no watcher runs, so each such start also runs a resync.

Every minute the wrapper also runs a resync, so a change that no watcher reported is still applied:

- `config`, when the content of `NATS_CONF` or `NATS_ACCOUNTS` changed. Other files in the config directory don't count here, so logs or data there never cause a check;
- `tls`, when the content of `NATS_TLS_DIR` changed since the last TLS change the wrapper handled;
- a claims sync, which sends only what `nats-server` hasn't answered yet.

## Watched paths

The wrapper watches with `fsnotify`. Each watcher debounces events for 500 milliseconds, then reports a cause. The wrapper collects causes for another 500 milliseconds, so it handles a burst of writes about one second after the last event.

| Cause | Path | Watcher | Events that count |
| --- | --- | --- | --- |
| `config` | `NATS_CONF` | The parent directory. Events for `NATS_CONF` and for the `..data` link in that directory count; others are ignored. | Create, Write |
| `accounts` | `NATS_ACCOUNTS` | The same file watcher | Create, Write |
| `tls` | `NATS_TLS_DIR` | The directory and the folders directly under it | Create, Write, Remove, Rename |
| `jwt` | `NATS_JWT_MOUNT_DIR` | The same directory watcher | Create, Write, Remove, Rename |
| `creds` | `NATS_CREDS_DIR` | The same directory watcher | Create, Write, Remove, Rename |

The directory watcher doesn't go deeper than one level of folders. A folder created directly under the watched directory while the process runs is added to the watch. Chmod events don't count. When the watched directory itself is removed or renamed, the watcher stops and its supervisor watches the path again once it is back.

Kubernetes updates a ConfigMap volume by swapping the `..data` link, so `server.conf` itself gets no event. The file watcher also counts a Create on `..data` in the same directory. The content hash then decides whether `server.conf` or `NATS_ACCOUNTS` really changed (see below).

This needs `NATS_CONF` at the root of the volume, because `..data` sits there. Kubernetes never updates a ConfigMap mounted with `subPath`, so no event arrives; restart the pod instead.

The Controller and the operator don't mount `accounts.conf`. Account state lives in the JWT resolver directory. The accounts watcher is for a deployment that puts that file next to the server config.

### Config content hash

When `config` or `accounts` is one of the causes, the wrapper hashes the config again: the names and content of every file in the directory of `NATS_CONF` and its folders, except names that start with a dot, plus `NATS_ACCOUNTS` if it lives elsewhere.

- Same hash as last time: both causes are dropped for this round.
- Different hash: the wrapper stores the new hash and keeps the causes.
- The config can't be read: the causes stay.

A ConfigMap written again with identical bytes therefore changes nothing, and a ConfigMap update that changes only an included file still counts. Outside a ConfigMap volume, writing an included file alone sends no event; the change is picked up with the next event on `NATS_CONF`.

## How a change is applied

All watchers report to one collector. Causes that arrive within its 500-millisecond window are merged, and one handler runs for the set. The handler:

1. Applies the config hash rule.
2. Checks a config change, then reloads, restarts the child or does nothing, from the table that follows.
3. If `jwt` is a cause, starts a claims sync in the background (see [While nats-server runs](accounts.md#while-nats-server-runs)). After a change the JWT watcher reported, it then waits 3 seconds and runs the JetStream account purge. This doesn't hold up the next change.

The wrapper reads `NATS_SERVER_MODE` again at this point. `leaf` selects the leaf rules. Any other value selects the server rules.

The first row that matches applies:

| Mode | Causes | What the wrapper does |
| --- | --- | --- |
| Both | `config` or `accounts` | Runs the [config check](#config-check) and applies its result. A reload or restart also loads new TLS files. |
| Both | `tls` | Sends `SIGHUP`. `nats-server` reloads the TLS files in place. |
| Both | `jwt` only | Sends no signal. The claims sync sends the changes to the running server. A leaf restarts only in the cases listed in [When a leaf still restarts](accounts.md#when-a-leaf-still-restarts). |
| Both | `creds` only | Sends no signal. `nats-server` reads a credentials file each time it connects, so a leaf remote uses new credentials at its next connection. |

### Config check

The wrapper asks the `nats-server` binary whether the running server can reload the new config, comparing it with the snapshot of the loaded config:

```text
nats-server -c <snapshot>/server.conf -m <NATS_MONITOR_PORT> -t --test_reload <NATS_CONF>
```

| Check result | What the wrapper does |
| --- | --- |
| Exit `0` and `can be reloaded` | Reloads (see below). |
| Exit `3`: restart needed | Restarts `nats-server`. |
| Exit `1` | Validates the new config alone (`nats-server -c <NATS_CONF> -t`). If it is invalid, the wrapper logs an error and changes nothing: `nats-server` keeps running with the loaded config, and the next change is checked against the same snapshot. If it is valid, the snapshot no longer loads (for example a certificate file that the same update removed), and the change is applied as unchecked. |
| No result (no snapshot, the check didn't run, or a `nats-server` without `--test_reload`, which prints its usage) | Validates the new config alone the same way, then applies it as unchecked. |

To reload, the wrapper sends `$SYS.REQ.SERVER.<id>.RELOAD` with the system user. The server returns the reload result:

- Success: the wrapper logs `Config reloaded` and saves the snapshot.
- The change needs a restart: the wrapper restarts `nats-server`.
- Another error, such as a missing certificate file: the wrapper logs an error and `nats-server` keeps the loaded config.
- No answer, or `NATS_SYS_USER_CRED_PATH` is unset: for an unchecked change on a leaf, the wrapper restarts. Otherwise it sends `SIGHUP`, then waits up to 5 seconds for `config_load_time` in `/varz` to move. Only then does it save the snapshot; if it doesn't move, it logs an error. Without the monitoring port the reload can't be confirmed, and the snapshot stays as it was.

`NATS_CLIENT_URL` must reach the local server. When the monitoring port is on, the wrapper compares the server ID with `/varz` and doesn't ask another server.

### Restart while the config is invalid

Before each start, the wrapper validates `NATS_CONF`. If it is invalid and a snapshot exists (for example the watchdog restarts the server after an invalid config arrived), the wrapper starts `nats-server` from the snapshot, with the config directory as its working directory, and logs an error. The next valid config change restarts `nats-server` from `NATS_CONF` again.

Since nats-server v2.14, a leaf reloads added, removed and changed leaf remotes; a changed remote is removed and added again. Changes that still need a restart include `server_name`, ports, `system_account`, the JetStream store directory, domain and encryption, the resolver type and directory, and leaf node listener settings. The check covers the config file and the files it includes from the same directory; it skips what depends on the running server, which is why the reload request still reports its result.

The handler sends nothing once the wrapper is shutting down. See [Child process](configuration.md#child-process).

Signals go to the child process, not to the wrapper. A failed signal is logged and the wrapper keeps running.

For a restart, the wrapper sets a flag, sends `SIGINT` and waits for the child to exit. When the exit arrives with the flag set, it starts `nats-server` again and keeps running. A child exit without the flag ends the wrapper. See [Child process](configuration.md#child-process).

## Source map

| Behaviour | File |
| --- | --- |
| Startup, collector, signal choice, purge trigger | `cmd/iofog-nats/main.go` |
| Config check, snapshot, reload request | `internal/reload/reload.go` |
| Environment defaults | `internal/config/env.go` |
| File watcher | `internal/watch/config.go` |
| Directory watcher | `internal/watch/dir.go` |
| Watcher supervisor | `internal/watch/supervise.go` |
| Claims sync | `internal/claimsync/claimsync.go` |
| Child process, `SIGHUP`, `SIGINT` | `internal/nats/nats.go`, `internal/exec/exec.go` |
