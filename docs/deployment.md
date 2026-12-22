---
title: NATS deployment
description: Where the NATS image runs, on the Kubernetes hub and on Edgelet nodes, and the files, variables and volumes the operator and the Controller give it.
audience: operator
---

# NATS deployment

The same NATS image runs on a Kubernetes control plane and on Edgelet nodes. This page lists what the Kubernetes operator and the Controller give the container in each case: environment variables, mounts and health checks. The wrapper only sees files and variables, so this is the contract it works with.

```text
Kubernetes control plane                         Edgelet node
(operator StatefulSet "nats")                    (Controller system microservice "nats")
        |                                                |
        | ConfigMaps and Secrets                         | Controller volume mounts
        | mounted by kubelet                             | catalog item "NATS"
        v                                                v
   /etc/nats/config/server.conf                 /etc/nats/config/server.conf
   /tmp/nats/jwt/*.jwt                          /tmp/nats/jwt/*.jwt
   /etc/nats/certs/...                          /etc/nats/certs/...
   /etc/nats/creds/...                          /etc/nats/creds/...
   /home/runner/data  (PVC js-data)             /home/runner/data  (node volume)
        |                                                |
        +------------------+-----------------------------+
                           v
                    iofog-nats
                           |
                    nats-server (child)
```

Both use the image named `nats`. On an Edgelet node, Edgelet labels the container `edgelet.iofog.org/role=nats`.

## Kubernetes hub

The operator creates the StatefulSet `nats`, with at least two replicas when NATS is enabled. Its pods always run in `server` mode, never as a leaf.

| Variable | Value the operator sets |
| --- | --- |
| `NATS_SERVER_MODE` | `server` |
| `NATS_CONF` | `/etc/nats/config/server.conf` |
| `NATS_JWT_DIR` | `/home/runner/nats/jwt` |
| `NATS_JWT_MOUNT_DIR` | `/tmp/nats/jwt` |
| `NATS_TLS_DIR` | `/etc/nats/certs` |
| `NATS_CREDS_DIR` | `/etc/nats/creds` |
| `NATS_SYS_USER_CRED_PATH` | `/etc/nats/creds/admin-hub.creds` |
| `NATS_JETSTREAM_STORE_DIR` | `/home/runner/data` |
| `NATS_MONITOR_PORT` | `8222` |
| `SELFNAME` | The pod name (`metadata.name`) |

| Kubernetes object | Mount path |
| --- | --- |
| ConfigMap `iofog-nats-config` (key `server.conf`) | `/etc/nats/config` |
| ConfigMap `iofog-nats-jwt-bundle` | `/tmp/nats/jwt` |
| Secret `nats-site-server` | `/etc/nats/certs/nats-site-server` |
| Secret `nats-mqtt-server` | `/etc/nats/certs/nats-mqtt-server` |
| Secret `nats-creds-sys-admin-hub` (key projected as `admin-hub.creds`) | `/etc/nats/creds` |
| Secret `nats-jetstream-key-<controlplane>` | `/etc/nats/jetstream` (read-only) |
| PVC `js-data` | `/home/runner/data` |

The operator rewrites `server.conf` on each NATS reconcile so the cluster routes stay current. It leaves `$SELFNAME` in the file, and `nats-server` expands it from the `SELFNAME` variable, so `nats-0` and `nats-1` get different server names from one ConfigMap. The resolver block points at `/home/runner/nats/jwt` with `type: full`. The JWT ConfigMap is the read-only source, and the wrapper copies its files into the writable resolver directory before `nats-server` starts.

Readiness and liveness probes are HTTP GET requests to `/healthz?js-enabled-only=true` on port `8222`. That is the monitor port the wrapper passes to `nats-server` as `-m`. The wrapper itself serves no HTTP.

On a Kubernetes control plane this StatefulSet is the hub. The Controller still creates a NATS microservice on each Edgelet node.

## Edgelet node

The Controller creates a system microservice named `nats` from the catalog item `NATS`. Edgelet starts the image and mounts the Controller's volume mappings into the container.

The node's `natsConfig.mode` sets the mode:

| `natsConfig.mode` | Result |
| --- | --- |
| Not set | `leaf` |
| `leaf` | A leaf node |
| `server` | A clustered server |
| `none` | The Controller doesn't deploy NATS on the node |

On a control plane that isn't on Kubernetes, the first system node in `server` mode becomes the hub. On Kubernetes no Edgelet node is the hub.

The Controller sets these variables on the microservice. The values are the contract, not a sample node.

| Variable | Value |
| --- | --- |
| `NATS_SERVER_MODE` | `server` or `leaf` |
| `NATS_CONF` | `/etc/nats/config/server.conf` |
| `NATS_JWT_DIR` | `/home/runner/nats/jwt` |
| `NATS_JWT_MOUNT_DIR` | `/tmp/nats/jwt` |
| `NATS_TLS_DIR` | `/etc/nats/certs` |
| `NATS_CREDS_DIR` | `/etc/nats/creds` |
| `NATS_SYS_USER_CRED_PATH` | `/etc/nats/creds/<account>/<user>.creds` |
| `NATS_JETSTREAM_STORE_DIR` | `/home/runner/data` |
| `NATS_MONITOR_PORT` | The instance HTTP port (default `8222`) |
| `NATS_SERVER_PORT`, `NATS_LEAF_PORT`, `NATS_CLUSTER_PORT`, `NATS_MQTT_PORT`, `NATS_HTTP_PORT` | Listener ports. The wrapper doesn't read them. A config file can still reference them. |
| `NATS_CERT_NAME`, `NATS_MQTT_CERT_NAME` | Certificate folder names under `NATS_TLS_DIR`, used when the Controller renders `server.conf`. The wrapper reads only `NATS_MQTT_CERT_NAME`, for the default of [`NATS_CA_PATH`](configuration.md#tls-for-the-wrappers-own-connections). |
| `JETSTREAM_KEY`, `JETSTREAM_PREV_KEY` | JetStream encryption key material, read by `nats-server` through the config. The wrapper doesn't read them. |

| Source | Container path | Access |
| --- | --- | --- |
| ConfigMap `nats-server-conf-<node>` (key `server.conf`) | `/etc/nats/config` | Read-only |
| JWT bundle ConfigMap | `/tmp/nats/jwt` | Read-write mapping |
| Server certificate secret | `/etc/nats/certs/<cert-name>` | Read-only |
| MQTT certificate secret | `/etc/nats/certs/<mqtt-cert-name>` | Read-only |
| System user credentials secret (server mode) | `/etc/nats/creds` | Read-only |
| Volume `<node-name>-nats-jetstream` | `/home/runner/data` | Read-write, local disk |

A leaf doesn't mount the server's system user secret. The leaf credentials it uses to dial upstream servers come from the leaf credentials ConfigMap, at the same `/etc/nats/creds` path. `NATS_SYS_USER_CRED_PATH` still points at a file in that folder. If the file is missing, purge and claims push are skipped.

### Config templates

| Instance | Template | Resolver bundle |
| --- | --- | --- |
| Server, with more than one cluster route | `server.conf` (client, cluster, leaf listener, MQTT, full resolver) | Hub bundle `iofog-nats-jwt-bundle` |
| Server, with exactly one cluster route | `server-no-cluster.conf` (no `cluster` block) | Hub bundle |
| Leaf | `leaf.conf` (leaf `remotes`, no `cluster` block, full resolver) | Per-node bundle `nats-jwt-bundle-<node>` |

The Controller fills in placeholders such as `$NATS_SERVER_PORT` and `$OPERATOR_JWT` before it stores the file in the ConfigMap. Anything still written as `$NAME` is expanded later by `nats-server` from the container environment.

The JetStream domain is the Controller namespace for a server and the node name for a leaf. The store directory is `/home/runner/data` in both cases.

### Health check

The Controller sets this health check on the microservice:

```text
curl -f http://localhost:8222/healthz | grep -q 'status.*ok'
```

Interval 30 seconds, timeout 10 seconds, start period 60 seconds, 3 retries. The command needs a shell, `curl` and `grep`. Both images have them: the `linux/amd64` and `linux/arm64` image, based on UBI 9 micro, has `/bin/sh` from the base image and gets `curl` and `grep` from the build stage. The `linux/arm/v7` and `linux/riscv64` image has the Alpine shell, `curl` and `grep`. On Kubernetes the operator uses HTTP GET probes instead.

A new volume mapping sets `rebuild` on the microservice, so Edgelet recreates the container. A config or JWT change that only updates an existing mount doesn't need a new container. The wrapper notices the file change.
