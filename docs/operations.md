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
2. The file watcher sees a Create or Write event on that path.
3. The content hash differs, so `config` stays a cause.
4. In `server` mode, the wrapper sends `SIGHUP`.
5. In `leaf` mode, the wrapper sends `SIGINT` and starts `nats-server` again, unless the same window also had a TLS change.

<!-- TODO(verify): step 2 depends on how the ConfigMap volume is updated. See the TODO in reload.md. -->

## Add or remove an account

1. The Controller updates the JWT bundle ConfigMap: `iofog-nats-jwt-bundle` on the hub and on Edgelet servers, `nats-jwt-bundle-<node>` on a leaf.
2. The JWT directory watcher reports `jwt`.
3. The wrapper copies `*.jwt` into `/home/runner/nats/jwt` and deletes the files that are no longer in the mount.
4. In `server` mode the wrapper sends `SIGHUP`. A leaf with no other cause gets no signal.
5. Three seconds later the wrapper purges JetStream data of accounts that are on disk but no longer in the resolver, then pushes every remaining account JWT on `$SYS.REQ.CLAIMS.UPDATE`.

An empty bundle during an update doesn't delete resolver files.

## Change a leaf's upstream servers

1. The Controller writes `leaf.conf` with a new `remotes` list and updates the ConfigMap.
2. The config watcher reports `config`.
3. The wrapper stops `nats-server` with `SIGINT` and starts it again, so it loads the new remotes.

A TLS-only change on the same leaf still uses `SIGHUP` and keeps the process.

## Log lines

| Log text | Meaning |
| --- | --- |
| `Waiting for NATS config at ...` | The config volume isn't visible yet. The process exits after 30 attempts. |
| `JWT sync at startup: copied=N removed=M` | The resolver directory was filled before `nats-server` started. |
| `NATS server started with config ...` | `nats-server` is running. |
| `Sent SIGHUP to nats-server for config reload` | `server` mode, or a TLS change on a leaf. |
| `Sent SIGINT to nats-server for graceful stop (restart)` | A leaf restart for a change other than TLS. |
| `NATS server stopped for restart, starting again` | `nats-server` exited and the wrapper is starting it again. |
| `JWT sync after change: copied=N removed=M` | The mount was copied after a JWT change. |
| `JetStream account reconciliation: store_dir=... to_purge=N` | The purge pass listed the accounts. |
| `NATS_SYS_USER_CRED_PATH unset, skipping purge API calls` | The purge listed the accounts and made no API calls. |
| `JetStream account purge initiated for <account>` | The purge request succeeded. |
| `Claims update: pushed N account JWTs` | The claims push finished. |
| `NATS_SSL_DIR is deprecated; use NATS_TLS_DIR instead` | The container uses the old TLS directory variable. |

## What the wrapper doesn't do

- It doesn't render `server.conf` or sign JWTs. The Controller and the operator do that.
- It doesn't watch the Kubernetes API or the Controller API. It only watches files in the container.
- It doesn't create the microservice, the StatefulSet or the volume mounts.
- It doesn't change listener ports. Ports come from the config file, and `NATS_MONITOR_PORT` sets `-m`.
- It doesn't restart itself when a `NATS_*` variable changes. See [When variables are read](configuration.md#when-variables-are-read).
