---
title: NATS accounts
description: How iofog-nats copies account JWTs into the resolver directory, purges JetStream data of removed accounts and pushes account claims to nats-server.
audience: operator
---

# NATS accounts

Account state in a NATS deployment lives in JWT files. This page describes the three things `iofog-nats` does with them: it copies them into the resolver directory, purges JetStream data of removed accounts and pushes the claims to the running server.

## JWT sync

`NATS_JWT_MOUNT_DIR` is the platform's mount: a ConfigMap volume on Kubernetes, a Controller volume mapping on an Edgelet node. `nats-server` uses `NATS_JWT_DIR` (`/home/runner/nats/jwt`) as `resolver.dir`. That is a normal directory in the image, owned by `runner`. The sync makes the writable directory match the mount:

1. If the two paths are the same, do nothing.
2. If the mount directory is missing, do nothing.
3. List the `*.jwt` files directly in the mount. Skip folders, and skip names that end in `.delete` (the `*.jwt.delete` marker of a resolver with `allow_delete`).
4. If the list is empty, do nothing. Files already in `NATS_JWT_DIR` stay. A ConfigMap that is briefly empty during an update doesn't delete every account.
5. Otherwise, create `NATS_JWT_DIR` (mode `0755`) if needed, and copy each `*.jwt` file over the target, flushed to disk. Then delete the `*.jwt` files in the target that aren't in the mount. `*.jwt.delete` files in the target stay.

The sync copies file content only and never renames the directory, so `NATS_JWT_DIR` can itself be a volume.

The sync runs once at startup, before `nats-server` starts, so the resolver directory is full when the server first listens. After that it runs only when the JWT watcher reports a change, and before the wrapper sends a signal. See [NATS reload](reload.md#how-a-change-is-applied).

## JetStream account purge

Removing an account's JWT stops new traffic for that account, but its JetStream data stays on disk. The wrapper deletes that data through the JetStream API. It keeps no list of earlier accounts: it compares the disk with the current resolver each time, so the result is the same after a reboot.

The wrapper finds the store directory in this order:

1. `NATS_JETSTREAM_STORE_DIR`, if set. A relative path is joined to the directory of the server config.
2. Otherwise `store_dir` from the server config: the first `store_dir:` line inside a `jetstream { ... }` block. A relative value is joined the same way. Comment lines are skipped. The parser reads line by line and expects the `store_dir:` form.

If neither gives a value, the wrapper logs an error and skips the purge.

| List | Source |
| --- | --- |
| Accounts with data | The folder names directly under `<store_dir>/jetstream`. A missing folder gives an empty list. |
| Resolver accounts | The `*.jwt` file names in `NATS_JWT_DIR`, without the suffix. `*.jwt.delete` is ignored. |

An account is purged when it has data and isn't in the resolver. For each one, the wrapper connects to `NATS_CLIENT_URL` with `NATS_SYS_USER_CRED_PATH`, opens a new connection, and sends a request with the body `{}` to:

```text
$JS.API.ACCOUNT.PURGE.<account>
```

The request times out after 10 seconds. A response without an `error` object counts as success.

If `NATS_SYS_USER_CRED_PATH` is empty, the wrapper still lists the accounts and logs the count to purge, then skips the API calls.

The purge runs 3 seconds after startup, and 3 seconds after each change that included the JWT mount.

## Claims push

After the same 3-second delay that follows a JWT change, the wrapper sends each account JWT to the local server on:

```text
$SYS.REQ.CLAIMS.UPDATE
```

The payload is the raw content of `<NATS_JWT_DIR>/<account>.jwt`. The wrapper opens one connection, with the same client URL and credentials as the purge, and sends one request per account with a 10-second timeout. A failure is logged for that account and the push continues. The push is skipped when `NATS_SYS_USER_CRED_PATH` is empty.

`server` and `leaf` mode both push claims. Leaf configs use `resolver.type: full`, like server configs.

## Source map

| Behaviour | File |
| --- | --- |
| JWT copy and orphan delete | `internal/jwtcopy/jwtcopy.go` |
| JetStream account purge | `internal/jspurge/jspurge.go` |
| `$SYS.REQ.CLAIMS.UPDATE` | `internal/claimspush/claimspush.go` |
| Store directory lookup | `internal/config/env.go` |
