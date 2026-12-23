---
title: Operate NATS
description: Common NATS changes from end to end, certificate rotation, config edits, account changes and leaf upstreams, with the log lines that show each step.
audience: operator
---

# Operate NATS

This page follows common changes through `iofog-nats` from end to end, and lists the log lines that show each step. For the rules behind them, see [NATS reload](reload.md) and [NATS accounts](accounts.md).

## Rotate a server certificate

This applies to the Kubernetes hub and to servers on Edgelet nodes.

1. The operator or the Controller updates the TLS secret.
2. Kubelet or Edgelet updates the files under `/etc/nats/certs/<cert-name>/`.
3. The directory watcher reports `tls`.
4. After the debounce, the wrapper sends `SIGHUP`, in `server` and in `leaf` mode.
5. `nats-server` reloads the certificates. The process keeps running.

## Change the server config

1. The Controller or the operator writes a new `server.conf` into the ConfigMap.
2. The file watcher sees a Create or Write event on that path, or a Create on the volume's `..data` link when Kubernetes swaps it.
3. The content hash differs, so `config` stays a cause.
4. The wrapper checks the new file against the loaded config with `nats-server -t --test_reload`, in `server` and in `leaf` mode.
5. If it can reload, the wrapper sends a reload request and logs `Config reloaded`. If it needs a restart, the wrapper sends `SIGINT` and starts `nats-server` again. If it is invalid, the wrapper logs an error and `nats-server` keeps running with the loaded config.

## Add or remove an account

1. The Controller updates the JWT bundle ConfigMap: `iofog-nats-jwt-bundle` on the hub and on Edgelet servers, `nats-jwt-bundle-<node>` on a leaf.
2. The JWT directory watcher reports `jwt`.
3. The wrapper copies `*.jwt` into `/home/runner/nats/jwt` and deletes the files that are no longer in the mount.
4. In `server` mode the wrapper sends `SIGHUP`. A leaf restarts `nats-server` when an account left the mount since the last sync, because `nats-server` keeps a removed account loaded until it restarts; otherwise it gets no signal.
5. Three seconds later the wrapper checks for JetStream data of accounts that are on disk but no longer in the resolver, then pushes every remaining account JWT on `$SYS.REQ.CLAIMS.UPDATE`.
6. An account that `nats-server` doesn't hold either starts its grace period (`NATS_JETSTREAM_PURGE_GRACE`, default `1h`). The first check after the grace period purges its data. Checks run after each JWT change and every 10 minutes. If the account comes back first, its data stays.

An empty bundle during an update doesn't delete resolver files.

## Change a leaf's upstream servers

1. The Controller writes `leaf.conf` with a new `remotes` list and updates the ConfigMap.
2. The config watcher reports `config`.
3. The check reports that the change can be reloaded (nats-server v2.14 or later), and the wrapper sends a reload request. `nats-server` closes the old remote connections and opens the new ones. The process keeps running, and so do client connections and the other remotes.

A change that also touches a setting that can't be reloaded, such as `server_name`, restarts `nats-server` instead.

## Change the server mode or JetStream domain

A JetStream store belongs to the server that wrote it. A leaf has its own JetStream domain; a clustered server shares the domain and the metadata of its cluster. A store from the other role would bring back streams and cluster state that don't belong there.

Before each start of `nats-server`, the wrapper compares `NATS_SERVER_MODE` and the `domain` of the `jetstream` block with `.iofog-nats-store.json` in the store directory. If the mode or the domain differs:

1. It renames `<store_dir>/jetstream` to `<store_dir>/jetstream.prev-<old mode>-<date>`. The date is UTC, as `YYYYMMDD-HHMMSS`. The copy stays in the store directory, because that is usually a mount point.
2. It writes the new mode and domain to the marker file.
3. It starts `nats-server`, which creates an empty store.
4. It deletes the copy of an earlier change in the background. Only the latest copy stays, and it uses disk space until you delete it.

A store without any stream isn't kept: the wrapper deletes it, and an earlier copy stays. A role change can reach the node in two steps, first the config and then the mode. The empty store made in between therefore doesn't replace the copy with your data.

The streams aren't migrated. Changing the mode back doesn't restore the copy either: the current store is moved aside in turn, and the older copy is deleted. Save a copy you need before you change the mode again.

To go back to a copy, first restore the old mode and domain. Then stop the container, replace the `jetstream` folder with the copy, and start the container.

The wrapper leaves the store as it is when:

- there is no marker file yet, for example at the first start after an upgrade from a version without this check. The store is taken as belonging to the current mode and domain;
- the server config has no top-level `jetstream { ... }` block. An include file isn't followed;
- the domain can't be read, because it is a `$VARIABLE` that isn't in the environment. The mode is still compared;
- the marker file can't be read or the store can't be renamed. The wrapper logs an error.

## Repair after a power cut

This applies to an encrypted store, where the `jetstream` block sets `key`, `ek` or `encryption_key`. Each stream, consumer and cluster group has a `meta.key` file. `nats-server` writes it without waiting for the disk, so a power cut shortly after the stream or consumer was created can leave it empty. A clustered `nats-server` 2.15.4 then crashes at every start.

Before each start of `nats-server`, the wrapper looks for `meta.key` files that are too short to be valid. It renames each one to `meta.key.bad-<date>`, and also renames the file that only the lost key can read:

- for a stream or cluster group, the message index `msgs/index.db`. `nats-server` rebuilds it;
- for a consumer, its state `o.dat`.

Messages stay in place, because each message block has its own key file. The wrapper deletes nothing. It logs `the encryption key file in <folder> was empty or cut short`. What happens next depends on the server:

| Server | Stream | Consumer |
| --- | --- | --- |
| Clustered | Back after the start, also with one replica. | Back after the start. With one replica it starts from its first message again, so messages can be delivered twice. |
| Standalone | Not loaded, because its settings can't be read without the key. Create it again with the same settings: its messages are back. Different limits can remove messages. | Create it again. It starts from its first message. |

The repair can't bring back messages that weren't on disk yet when the power was cut, or messages whose block key file is empty too. A stream with three replicas gets them from the other servers. A stream with one replica loses them. To lower the risk, use three replicas, or set `sync_interval: always` in the `jetstream` block, which makes each write slower.

The renamed files are small. Delete them once the streams are complete; `nats-server` ignores them.

The wrapper repairs a stream only when the configured key, or `prev_key`, opens its messages. Without `meta.key`, `nats-server` would delete messages it can't decrypt. With another key it logs an error with `not repaired` and changes nothing: set the right key and start the container again. The same happens when the key is a `$VARIABLE` that isn't in the environment.

The wrapper doesn't look for broken key files when it can't find the key setting: the `jetstream` block is in an include file, or the name of the setting is in quotes.

## Log lines

| Log text | Meaning |
| --- | --- |
| `Waiting for NATS config at ...` | The config volume isn't visible yet. The process exits after 30 attempts. |
| `Claims: prepared <jwt dir> from <mount> before start: written=N kept_newer=K removed=M` | The resolver directory was prepared before `nats-server` started (at every start). |
| `NATS server started with config ...` | `nats-server` is running. |
| `Config change check: reload|restart|invalid|unknown (...)` | The result of `nats-server -t --test_reload`, with its output. |
| `Config reloaded` | The reload request succeeded. |
| `ERROR: the new config is invalid, nats-server keeps running with the loaded config` | Fix the config; nothing was applied. |
| `ERROR: config reload failed, nats-server keeps running with the loaded config: ...` | The server refused the reload, for example a missing certificate file. |
| `Reload request failed (...), sending SIGHUP` | The reload request didn't reach the server. |
| `Credentials changed: nats-server reads them at the next connect, no reload needed` | A creds file changed. |
| `Sent SIGHUP to nats-server for config reload` | A TLS change, or a reload without the reload request. |
| `WARNING: JetStream store: the encryption key file in <folder> was empty or cut short, ...` | See [Repair after a power cut](#repair-after-a-power-cut). |
| `ERROR: JetStream store: repairing encryption key files: ...` | A file could not be checked or renamed, or the configured key doesn't open the messages (`not repaired`). `nats-server` starts anyway. |
| `Restarting nats-server: <reason>` | A restart: the config change needs one, a leaf could not apply a delete claim (`delete claim not applied: <accounts>`), or the check had no result on a leaf. |
| `Sent SIGINT to nats-server for graceful stop (restart)` | A restart. |
| `NATS server stopped for restart, starting again` | `nats-server` exited and the wrapper is starting it again. |
| `Claims: account <account> updated` | `nats-server` accepted a new or changed account JWT. |
| `Claims: account <account> deleted` | `nats-server` applied a delete claim: the account is locked out. |
| `Claims: account <account> was re-issued after its delete claim, delete ignored` | The account has a newer JWT than the delete claim. |
| `ERROR: Claims: nats-server refused the JWT of account <account>: ...` | For example an older JWT than the server holds, or one issued before the account was deleted. Not sent again until the file changes. |
| `ERROR: Claims: nats-server refused the delete of account <account>: ...` | With `delete must be enabled`, set `allow_delete: true` in the resolver config; a leaf restarts instead. |
| `Claims: update of account <account> not sent, will retry: ...` | No answer from `nats-server`; the next sync sends it again. |
| `Claims: account <accounts> left <mount> without a delete claim; ...` | The account is no longer used on this node; the server keeps it until a delete claim arrives or it restarts. |
| `Watch <name>: waiting for <path>` | The watched path doesn't exist yet; the watcher starts when it appears. |
| `Watch <name>: <path> is gone, watching again when it is back` | The watched directory was removed or replaced. |
| `ERROR: Watch <name>: watcher stopped (...), starting it again in <time>` | The watcher failed; it is started again. |
| `The local nats-server offers no TLS on ..., connecting without it` | The wrapper has a CA for the client port, but the port has no `tls` block. |
| `JetStream store: changed from ..., starting with an empty store; the old one is kept in ...` | The server mode or the JetStream domain changed. |
| `JetStream store: changed from ..., starting with an empty store; the old one had no streams and is deleted` | As above, with nothing to keep. |
| `JetStream store: deleted ...` | The copy of an earlier change, or a store without streams, was deleted. |
| `ERROR: JetStream store: checking ... for a mode or domain change: ...` | `nats-server` starts with the store as it is. If the marker file is unreadable, delete it. |
| `JetStream purge: enabled=..., grace=...` | The purge settings at startup. |
| `NATS_SYS_USER_CRED_PATH unset, JetStream data of removed accounts will not be purged` | The purge has no system user. |
| `JetStream account reconciliation: store_dir=... without_jwt=N` | The purge check listed the accounts. A periodic check logs only when N isn't 0. |
| `JetStream account <account> has no JWT, purging its data in <grace> unless it comes back` | The grace period started for this account. |
| `JetStream account purge initiated for <account>` | The purge request succeeded. |
| `JetStream account <account> has no data left, removed its empty directory` | The account had no streams any more. |
| `JetStream purge is off: not purging ...` | `NATS_JETSTREAM_PURGE=false`. |
| `ERROR: JetStream purge skipped, nats-server did not list its accounts: ...` | `$SYS.REQ.CLAIMS.LIST` failed. Nothing is purged until it answers. |
| `ERROR: the nats-server resolver lists ..., but ... has no JWT file for it; not purging ...` | The resolver directory of `nats-server` isn't `NATS_JWT_DIR`. |
| `ERROR: JetStream purge skipped, cannot use its state file: ...` | `.iofog-nats-purge-pending.json` is unreadable. Delete it to start the grace period again. |
| `Received terminated, stopping nats-server (timeout ...)` | The wrapper got SIGTERM (or `interrupt` for SIGINT) and is shutting down. |
| `Sent SIGTERM to nats-server for shutdown` | Shutdown signal sent (`SIGUSR2 (lame duck mode)` with `NATS_SHUTDOWN_LAME_DUCK=true`). |
| `ERROR: nats-server still running ... after the shutdown signal, killing it` | `nats-server` didn't exit within `NATS_SHUTDOWN_TIMEOUT`. |
| `NATS server stopped, wrapper exiting with status N` | Shutdown finished. |
| `NATS_SSL_DIR is deprecated; use NATS_TLS_DIR instead` | The container uses the old TLS directory variable. |
| `Watchdog: probing ... every ...` | The watchdog is on, with these settings. |
| `Watchdog: off, ...` | The watchdog is off: `NATS_WATCHDOG_INTERVAL` is `0` or `NATS_SYS_USER_CRED_PATH` is unset. |
| `Watchdog: first probe passed, watching nats-server` | Failures count from now on. |
| `Watchdog: probe failed before any probe passed, not counting it ...` | The probe has never passed since the start. Check the system user credentials, `NATS_CLIENT_URL` and `NATS_CA_PATH`. |
| `Watchdog: probe N/M failed: ...` | One probe failed. |
| `Watchdog: nats-server responds again after N failed probe(s)` | A probe passed after failures; the count starts again. |
| `Watchdog: nats-server not responding after N probes ...` | The watchdog restarts `nats-server`. A goroutine dump starting with `SIGQUIT: quit` follows. |
| `Sent SIGQUIT to nats-server for a goroutine dump and restart` | The watchdog stopped `nats-server`. |
| `Watchdog: nats-server did not exit 15s after SIGQUIT` | The watchdog sends `SIGKILL` next. |
| `Sent SIGKILL to nats-server` | The process was killed after the watchdog or shutdown timeout. |
| `ERROR: Watchdog: ... not restarting it again` | The restart limit was reached. `nats-server` still isn't responding and needs an operator. |

## Watchdog

The watchdog restarts `nats-server` when it stays connected but stops routing messages, and logs the goroutine dump that shows where it was stuck.

It runs when `NATS_WATCHDOG_INTERVAL` is not `0` and `NATS_SYS_USER_CRED_PATH` is set. It keeps one client connection to `NATS_CLIENT_URL` with the system user. Every interval it runs one probe, limited to `NATS_WATCHDOG_TIMEOUT`:

1. Publish to a subscription of its own and wait for the message. This goes through a client read loop, the subscription index and delivery.
2. Request `$SYS.REQ.SERVER.<server-id>.CONNZ` with `limit: 1`. The server gathers every client connection to answer it.

A probe fails when a step doesn't finish in time or the connection is down. Failures count only after one probe has passed since `nats-server` started, so wrong credentials or a wrong `NATS_CLIENT_URL` never restart a healthy server; the wrapper logs the first such failure once. After `NATS_WATCHDOG_FAILURES` counted failures in a row, the wrapper:

1. Logs `Watchdog: nats-server not responding ...`.
2. Sends `SIGQUIT` to `nats-server`. `nats-server` doesn't handle that signal, so the Go runtime prints every goroutine stack to standard error and exits. The wrapper logs all of it.
3. Sends `SIGKILL` if the same process is still running 15 seconds later.
4. Starts `nats-server` again, as for a leaf restart.

The watchdog restarts `nats-server` at most `NATS_WATCHDOG_MAX_RESTARTS` times (default `3`) within `NATS_WATCHDOG_RESTART_WINDOW` (default `30m`). Past that limit it logs `ERROR: Watchdog: ... not restarting it again` and leaves the process as it is, so a fault that keeps coming back is raised as an incident instead of a server that restarts every few minutes.

The watchdog doesn't probe in the first 30 seconds after `nats-server` starts, while a restart is in progress or while the child isn't running. A skipped probe resets the count. With the defaults, a stall is restarted after about 90 to 120 seconds.

The probes use the system account only. A stall that blocks one application account and leaves the system account and the client list working isn't detected.

To capture a dump by hand, run `kill -QUIT <nats-server pid>` in the container. The watchdog didn't ask for it, so the wrapper exits after the dump and the container restarts.

## What the wrapper doesn't do

- It doesn't render `server.conf` or sign JWTs. The Controller and the operator do that.
- It doesn't watch the Kubernetes API or the Controller API. It only watches files in the container.
- It doesn't create the microservice, the StatefulSet or the volume mounts.
- It doesn't change listener ports. Ports come from the config file, and `NATS_MONITOR_PORT` sets `-m`.
- It doesn't restart itself when a `NATS_*` variable changes. See [When variables are read](configuration.md#when-variables-are-read).
