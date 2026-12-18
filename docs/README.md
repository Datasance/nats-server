---
title: NATS server reference
description: Reference for the NATS image, the iofog-nats wrapper that runs nats-server on the control plane and on Edgelet nodes and applies mounted changes.
audience: operator
---

# NATS server reference

The NATS image runs the upstream `nats-server` for the messaging layer, on the control plane and on Edgelet nodes. These pages describe the wrapper process, `iofog-nats`, and how it turns file changes into reloads, restarts and account updates. They are for operators who run the image and for contributors who work on the wrapper.

`iofog-nats` is the container entrypoint. It starts `nats-server` as a child process, watches the files the platform mounts into the container, and applies changes with a reload, a restart or claims sent to the server. The same binary runs everywhere. It has no platform-specific code path: the platforms differ only in who writes the files.

## How a change is applied

| Change | Result, in `server` and `leaf` mode |
| --- | --- |
| Server config or accounts file | Checked with `nats-server -t --test_reload` against the loaded config, then reloaded, restarted or, when invalid, not applied. |
| TLS certificates | `SIGHUP` |
| Credentials | No signal. `nats-server` reads them at each connect. |
| Account JWTs | Sent to the server on `$SYS.REQ.CLAIMS.UPDATE`. |
| Delete claims | Sent to the server on `$SYS.REQ.CLAIMS.DELETE`; the account is locked out without a restart. |

A leaf restarts for an account change only when the server would otherwise keep a removed account. After an account JWT change, both modes also purge JetStream data of removed accounts after a grace period. [Reload](reload.md) and [Accounts](accounts.md) have the full rules.

## Pages

- [NATS deployment](deployment.md): where the image runs, and the files and variables the Controller and the Kubernetes operator give it.
- [NATS configuration](configuration.md): the environment variables, the image file system and the published images.
- [NATS reload](reload.md): startup, the watched paths and how each change is applied.
- [NATS accounts](accounts.md): the resolver directory, account JWTs and delete claims, and the JetStream account purge.
- [Operate NATS](operations.md): common changes from end to end, the log lines for each step, and what the wrapper doesn't do.

## Versions

The image tag is the embedded `nats-server` version. A wrapper-only release adds a suffix, for example `-1`. NATS has its own version line, separate from the platform release. The [release notes](https://docs.datasance.com/release-notes/whats-new) list the NATS version that ships with each platform release, and `CHANGELOG.md` records the upstream changes in each image.

The image runs as user `runner` (ID `10000`) on `linux/amd64`, `linux/arm64`, `linux/arm/v7` and `linux/riscv64`.
