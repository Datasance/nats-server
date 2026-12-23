---
title: NATS accounts
description: How iofog-nats prepares the resolver directory, sends account JWTs and delete claims to nats-server, and purges JetStream data of removed accounts.
audience: operator
---

# NATS accounts

Account state in a NATS deployment lives in JWT files. This page describes what `iofog-nats` does with them: it hands account JWTs and delete claims to `nats-server`, and it purges JetStream data of removed accounts.

## The JWT mount

`NATS_JWT_MOUNT_DIR` is the platform's mount: a ConfigMap volume on Kubernetes, a Controller volume mapping on an Edgelet node. It holds two kinds of files, directly in the mount:

| File | Content |
| --- | --- |
| `<account>.jwt` | The account JWT, signed by the operator. |
| `<account>.delete-claim` | An operator-signed delete claim for that account: a generic JWT whose subject is the operator and whose `nats.accounts` list names the account. It is the request that `nsc push --prune` sends. A claim whose list doesn't name the account in its file name is logged and ignored. A claim deletes every account it lists, and counts only while it is valid (`nbf`, `exp`). |

Other files, folders and names that start with `.` are ignored. A mount that is missing, unreadable or holds no `*.jwt` file changes nothing, so a ConfigMap that is briefly empty during an update doesn't remove every account.

`nats-server` uses `NATS_JWT_DIR` (`/home/runner/nats/jwt`) as `resolver.dir`. That is a normal directory in the image, owned by `runner`.

## Before nats-server starts

Before each start of `nats-server` (the first start, a restart after a config change, a watchdog restart), the wrapper makes `NATS_JWT_DIR` match the mount, with the rules `nats-server` uses itself:

1. If the two paths are the same, or the mount changes nothing (see above), do nothing.
2. Write each account JWT of the mount, flushed to disk, unless:
   - a delete claim in the mount, or a tombstone `<account>.jwt.deleted` in `NATS_JWT_DIR`, was issued at or after the JWT (`iat`). The account was deleted, and its JWT file is removed instead;
   - `NATS_JWT_DIR` holds a newer JWT for the account. The newer one stays, and the wrapper logs it.
3. Remove the `*.jwt` files of accounts that aren't in the mount. Tombstones (`*.jwt.deleted`) stay.

The wrapper writes file content only and never renames the directory, so `NATS_JWT_DIR` can itself be a volume.

## While nats-server runs

Once `nats-server` runs, the wrapper never writes to `NATS_JWT_DIR`. It sends the changes to the server as the system user, like `nsc push`, and checks every answer:

| Change in the mount | Request | Answer |
| --- | --- | --- |
| A new or changed `<account>.jwt` | `$SYS.REQ.CLAIMS.UPDATE` with the JWT | Success is logged. A refusal is logged as an error and not sent again until the file changes; for example `nats-server` refuses a JWT older than the one it holds, or one issued before the account was deleted. |
| A new or changed `<account>.delete-claim` | `$SYS.REQ.CLAIMS.DELETE` with the claim | Success: `nats-server` disconnects the account's clients and leaf connections, stops its JetStream, and keeps a tombstone `<account>.jwt.deleted`. A JWT issued later re-creates the account; the wrapper logs that the delete was ignored. |

A JWT that a delete claim in the mount covers is not sent. A request without an answer (the server is restarting, a timeout) is sent again at the next sync; after the first such request the rest of the sync waits too.

The wrapper syncs 3 seconds after startup (this sends the delete claims of the mount), after each change the JWT watcher reports, and every minute. Syncs never overlap. Each needs `NATS_SYS_USER_CRED_PATH`; without it, changes reach `nats-server` only at its next start.

Native deletion needs `resolver { allow_delete: true }` in the server config. Don't set `hard_delete: true`: without the tombstone, an old JWT pushed again brings the deleted account back. `allow_delete` can't be changed by a reload; `nats-server -t --test_reload` asks for a restart, and the wrapper restarts `nats-server`.

### An account that leaves the mount

An account JWT that leaves the mount with no delete claim was not deleted; for example, its last workload moved off this node while the account still exists elsewhere. The wrapper logs it and sends nothing. `nats-server` keeps the account until its next start, when the resolver directory is prepared without it. Its upstream leaf remote is removed by the config change that comes with it.

### When a leaf still restarts

In `leaf` mode the wrapper restarts `nats-server` only when a delete claim can't be applied: `nats-server` refused it (for example the resolver has `allow_delete: false`, or the claim isn't signed by a trusted operator), or `NATS_SYS_USER_CRED_PATH` is empty so it can't be sent. A claim refused as not valid yet is sent again at each sync instead.

The restart prepares `NATS_JWT_DIR` first (see above), so the account is gone after it. The wrapper asks for one restart per claim. In `server` mode the wrapper logs an error instead; a server must run with `allow_delete: true` to unload a deleted account without a restart.

## JetStream account purge

Removing an account's JWT stops new traffic for that account, but its JetStream data stays on disk. The wrapper deletes that data through the JetStream API, after a grace period. The purge can't be undone, so the wrapper skips it whenever it is in doubt.

The wrapper finds the store directory in this order:

1. `NATS_JETSTREAM_STORE_DIR`, if set. A relative path is joined to the directory of the server config.
2. Otherwise the store directory the running server reports in `/varz` (`jetstream.config.store_dir`, without the `jetstream` folder that `nats-server` adds), on `NATS_MONITOR_PORT`.
3. Otherwise `store_dir` at the top level of a `jetstream { ... }` block in the server config. Block and one-line forms, `:`, `=` or a space as separator, quoted values and `#` or `//` comments work. Include files and `$VARIABLES` aren't followed. A relative value is joined to the directory of the server config.

If none of these gives a value, the wrapper logs an error and skips the purge.

| List | Source |
| --- | --- |
| Accounts with data | The folder names directly under `<store_dir>/jetstream`. A missing folder gives an empty list. |
| Resolver accounts | The `*.jwt` file names in `NATS_JWT_DIR`, without the suffix. Tombstones (`*.jwt.deleted`) don't count, so the data of a natively deleted account is purged after the grace period. |

An account with data that isn't in the resolver is missing. For missing accounts the wrapper:

1. Asks the running server which accounts its resolver lists, on `$SYS.REQ.CLAIMS.LIST`. The server reads its own resolver directory to answer. An account it still lists isn't purged, and the wrapper logs an error: `NATS_JWT_DIR` isn't the server's `resolver.dir`. Without an answer nothing is purged. The full and cache resolvers answer this request; others don't.
2. Counts how long each account has been missing, in `.iofog-nats-purge-pending.json` in the store directory. Each check adds the time since the previous check, at most 20 minutes, so downtime or a wall clock that jumps never shortens the grace period. An account that comes back is dropped from the file, and its grace period starts again if it goes missing later. If the file can't be read, nothing is purged until it is deleted.
3. Purges the accounts missing for at least `NATS_JETSTREAM_PURGE_GRACE` (default `1h`). With `0`, it purges at once and keeps no file.

To purge, the wrapper connects to `NATS_CLIENT_URL` with `NATS_SYS_USER_CRED_PATH`, opens a new connection, and sends a request with the body `{}` to:

```text
$JS.API.ACCOUNT.PURGE.<account>
```

The request times out after 10 seconds. A response without an `error` object counts as success. The account stays in the state file until its data folder is gone, so a purge that didn't finish is sent again on the next check. A clustered `nats-server` keeps the folder of an account that had no streams left; after the purge request, the wrapper removes a folder that holds no files.

If `NATS_SYS_USER_CRED_PATH` is empty, the wrapper still lists the accounts and logs the count, then skips the purge. `NATS_JETSTREAM_PURGE=false` turns the purge off; the wrapper then logs the missing accounts.

The check runs 3 seconds after startup, 3 seconds after each change that included the JWT mount, and every 10 minutes. A periodic check logs only when an account is missing. Checks never overlap.

## Source map

| Behaviour | File |
| --- | --- |
| Resolver directory before start, claims while running | `internal/claimsync/claimsync.go` |
| `$SYS.REQ.CLAIMS.UPDATE` and `$SYS.REQ.CLAIMS.DELETE` | `internal/claimsync/client.go` |
| JetStream account purge | `internal/jspurge/jspurge.go`, `internal/jspurge/reconcile.go` |
| Store moved aside on a mode or domain change | `internal/jsstore/jsstore.go` |
| Repair of encryption key files | `internal/jsstore/repair.go`, `internal/jsstore/blockkey.go` |
| TLS for the wrapper's own connections | `internal/natsclient/natsclient.go` |
| Purge grace period and state file | `internal/jspurge/pending.go` |
| Store directory lookup | `cmd/iofog-nats/main.go` (`jetStreamStoreDir`), `internal/config/env.go` |
