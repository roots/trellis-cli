# Layer 2: Apps, Releases, Multi-Host Topology, and Standard Providers (`apps/v1`)

Status: Draft (Normative).

## 1. Scope

`apps/v1` specifies runtime-agnostic application hosting, zero-downtime atomic
releases, small multi-host topologies, and standard stateful providers on top
of `core/v1` and `overlay/v1`.

This layer is optional. Bare infrastructure hosts require only Layers 0 and 1.
Language packs (such as PHP, Rails, or Node) and local development VMs live
above `apps/v1`.

`apps/v1` defines:
1. App directory layout, unprivileged runtime identity, and `systemd` app
   sandbox.
2. Multi-process apps (`web`, `workers`, `jobs`) sharing one release.
3. Small multi-host topologies (`hosts` and `roles`) with offline cross-host
   wiring.
4. Atomic Release and Rollback agent extension modes (`release/deploy`,
   `release/rollback`) supporting `reload`, `restart`, and `blue-green`
   activation, plus the `apps` status probe.
5. Runtime-agnostic composable capabilities (`ingress`, `database`, `cache`,
   `runtime`, `env`).
6. Single-pass standard `core/v1` Providers (`acme`, `mariadb`, `postgres`).

---

## 2. App Layout and Runtime Identity

### 2.1 Directory layout
Apps live under a configurable `app_root` (default `/srv/apps`; Layer 3
products MAY configure another root such as `/srv/www`). Compilers MUST
register `<app_root>/` as a denied prefix in `overlay/v1`.

For each app `<app>` matching `^[a-zA-Z0-9][a-zA-Z0-9._-]*$`:

```
<app_root>/<app>/
  releases/<id>/    immutable deployed release directories
  current           symlink to releases/<id>
  slots/            blue and green release symlinks (when blue-green is enabled)
  shared/           data kept across releases (.env, SQLite files, uploads)
  logs/             rotated access logs (when ingress is used)
```

Compilers create these directories via `overlay/v1` Host Builder `Sysuser` and
`Tmpfile` primitives.

### 2.2 Runtime and deploy user
Apps execute and deploy as a dedicated unprivileged user (default `app`, or
configurable by Layer 3), never as `root`.

- Deploy keys authenticate as this user.
- Root actions are restricted strictly to exact commands declared via
  `AllowSudo`: unit reloads/restarts and, when `blue-green` is used, switching
  an immutable root-owned ingress upstream symlink between `blue` and `green`.
- Deploys MUST NOT write arbitrary ingress configuration or modify
  `/etc/sudoers.d/`. Only root `apply` modifies system configuration.

---

## 3. Systemd App Sandbox Contract

Processes running application code (web servers, background workers, scheduled
jobs, and interactive admin `exec` via `systemd-run`) SHOULD apply the
following `systemd` sandbox drop-in:

```ini
ProtectHome=yes
InaccessiblePaths=-/var/lib/<ns>
ProtectSystem=full
NoNewPrivileges=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
RestrictSUIDSGID=yes
RestrictRealtime=yes
LockPersonality=yes
```

Here `<ns>` is the Layer 0 state namespace. Application code cannot read user
home directories (SSH keys), read host convergence state or locks, write system
directories, or gain privileges, while `<app_root>` and `/tmp` remain
accessible.

---

## 4. Multi-Process App Model

An app consists of one release driving zero or more processes that share
`current`, `shared/`, `shared/.env`, and the app sandbox:

- **`web` (0 or 1):** HTTP process (or static document root) behind `ingress`.
- **`workers` (0 or more):** Long-running background processes (such as queue
  consumers). Each compiles to a sandboxed `.service` unit gated by a `.path`
  unit on `current` so fresh hosts do not start an undeployed app.
- **`jobs` (0 or more):** Scheduled tasks compiled to sandboxed `.service` and
  `.timer` unit pairs (`OnCalendar=`).

Units referencing `EnvironmentFile=<app_root>/<app>/shared/.env` restart
automatically when environment variables or secrets change during `apply`
(per `overlay/v1` Section 5.9).

---

## 5. Small Multi-Host Topologies

`core/v1` always converges a single host. `apps/v1` supports small multi-host
environments (for example stateless web hosts, a worker host, and a database
host) without a distributed cluster daemon.

### 5.1 Hosts and roles
An environment defines one or more named hosts. A single-host environment is
the default case where one host holds all roles.

Each host declares:
- `host`: SSH address (IP address or hostname).
- `private_ip` (OPTIONAL): private, VPC, or WireGuard IP used for inter-host
  traffic.
- `roles`: roles assigned to this host (for example `web`, `worker`, `db`,
  `cache`, `edge`).

### 5.2 Offline cross-host wiring
Because compilation inspects all hosts in an environment offline, each host
compiles to an independent `core/v1` Manifest with static cross-host wiring:
- Backing services (`db`, `cache`) bind to their `private_ip` (or `127.0.0.1`
  on a single host) and register `AllowPort` rules restricting access to the
  consumer hosts' `private_ip` addresses.
- Consumer hosts receive resolved connection strings (`DATABASE_URL`,
  `REDIS_URL`) targeting the backing host's `private_ip`.
- Processes and jobs may declare role placement. Scheduled `jobs` default to
  the designated primary host so tasks do not run multiple times.

### 5.3 Multi-host execution order
- **`plan` and `status`:** Execute across all hosts in parallel.
- **`apply`:** Execute backing roles (`db`, `cache`) first, then application
  roles (`worker`, `web`, optionally serial across stateless hosts), then
  `edge` last.
- **`deploy`:**
  1. Build the artifact once (locally or in CI).
  2. Upload, unpack, and link `shared/` on target hosts.
  3. Run `before` commands (such as database migrations) once on a single
     designated primary host.
  4. Activate hosts one at a time. If a host fails health verification, roll
     that host back and stop before activating remaining hosts.
  5. Run `after` and `done` hooks once all hosts are active.

---

## 6. Atomic Release and Rollback Protocol

`apps/v1` registers two Layer 0 Agent extension modes (`release/deploy`,
`release/rollback`), one Status Probe (`apps`), and one secondary lock:

- **Secondary lock:** `/var/lib/<ns>/locks/release.lock` (mutually exclusive
  with root `apply`).
- **Privilege requirement:** Both modes MUST run as the unprivileged runtime
  user (`euid != 0`), opening `release.lock` read-only and acquiring
  `flock(LOCK_EX | LOCK_NB)`.

### 6.1 Activation strategies
A release activates units using one of three native `systemd` strategies:

1. **`reload`:** Graceful reload (`sudo -n /usr/bin/systemctl reload <unit>`)
   for processes that support zero-downtime reloads.
2. **`restart`:** Stop and start (`sudo -n /usr/bin/systemctl restart <unit>`)
   for workers or non-HTTP processes.
3. **`blue-green`:** Zero-downtime HTTP activation using a `systemd` template
   unit (`app-<name>@blue.service` and `app-<name>@green.service`), two local
   ports (`port` and `port + 1`), and two root-owned immutable ingress upstream
   files (`<app>-blue.conf` and `<app>-green.conf`):
   - Select the inactive slot (`green` if `blue` is active, else `blue`).
   - Point `<app_root>/<app>/slots/<inactive>` at `releases/<id>`.
   - Start `app-<name>@<inactive>.service`.
   - Run `health` against `<inactive>` before switching traffic. If health
     fails, stop `app-<name>@<inactive>.service`, remove `releases/<id>`, and
     fail the deploy with no traffic impact.
   - Run the scoped root-owned slot-switch command (which validates `blue` or
     `green`, atomically swaps the ingress upstream symlink, and reloads
     ingress to drain in-flight requests on the previous slot).
   - Atomically switch `current -> releases/<id>`.
   - Stop `app-<name>@<previous>.service`.

### 6.2 `release/deploy` request payload (`ReleaseSpec`)

```json
{
  "app": "api",
  "root": "/srv/apps",
  "id": "20261204182135-d548e11",
  "artifact": "/tmp/api-20261204182135-d548e11.tar.gz",
  "shared": [
    { "path": ".env", "target": "shared/.env" }
  ],
  "before": [
    { "name": "migrate", "script": "bin/api migrate" }
  ],
  "upkeep": [],
  "blue_green": {
    "unit_template": "app-api@.service",
    "slots": {
      "blue":  { "port": 8080 },
      "green": { "port": 8081 }
    },
    "switch_command": ["sudo", "-n", "/usr/local/lib/core/switch-slot", "api"],
    "health": {
      "path": "/up",
      "timeout_seconds": 15,
      "interval_ms": 250
    }
  },
  "units": [
    { "name": "app-api-worker.service", "action": "restart" }
  ],
  "health": null,
  "after": [],
  "env": ["APP_ENV=production"],
  "keep": 5
}
```

#### Validation rules
The agent MUST reject invalid specs before modifying disk:
- `app` and `id` MUST be non-empty and MUST NOT contain `/`, `\`, or equal `.`
  or `..`.
- `root` MUST be a clean absolute path (default `/srv/apps`).
- `artifact` MUST be an absolute path.
- Every `shared` entry's `path` and `target` MUST be non-empty relative paths
  without `..` traversal.
- Every command in `before`, `upkeep`, and `after` MUST set exactly one of
  `argv` (`string[]`) or `script` (`string`). Scripts starting with `#!` run
  through a temporary `0700` file; all others run through `/bin/sh -ec`.
- Every `units` entry MUST set `action` to `"reload"` or `"restart"` and a
  unit name without `/` or spaces.

#### Execution order (`Steps(spec)`)
Let `app_dir = <root>/<app>`, `rel_dir = <app_dir>/releases/<id>`, and
`current = <app_dir>/current`. Every command receives `APP_NAME`,
`APP_RELEASE`, and `APP_CURRENT` in addition to `spec.env`.

1. `mkdir -m 0755 <rel_dir>` (fails if `id` already exists).
2. Unpack `tar -xzf <artifact> -C <rel_dir>`.
3. Link every `shared` entry into `<rel_dir>`.
4. Run `before` commands in `<rel_dir>`. In multi-host deploys, the client
   populates `before` only on the primary host.
   - On failure in steps 1 through 4: remove `<rel_dir>` (if step 1 created it)
     and fail the deploy. The live app is unchanged.
5. Activate the release:
   - If `blue_green` is set: start inactive slot, verify `blue_green.health`
     (on failure, stop inactive slot, remove `<rel_dir>`, and fail), execute
     `switch_command <slot>`, atomically switch `current`, and stop the
     previous slot.
   - Otherwise: atomically switch `current`
     (`ln -sfn "releases/<id>" current.new && mv -T current.new current`).
6. Run `upkeep` commands in `<current>`.
7. Reload or restart `units` (`sudo -n /usr/bin/systemctl <action> <unit>`).
8. If top-level `health` is set (non-`blue_green`): poll `health`. On failure,
   switch `current` back to the previous release, re-run `units`, remove
   `<rel_dir>`, and fail the deploy.
9. Run `after` commands in `<current>`.
10. Prune (warning-only): keep the newest `keep` (default 5) releases; remove
    `<artifact>` and stale `*.tar.gz` files older than 60 minutes.

Result message: `{"from": "<prev_id>", "to": "<id>"}`.

### 6.3 `release/rollback` request payload (`RollbackSpec`)

```json
{
  "app": "api",
  "root": "/srv/apps",
  "blue_green": { ... },
  "units": [
    { "name": "app-api-worker.service", "action": "restart" }
  ]
}
```

Selects the immediate predecessor (`to`) of `current` (`from`) in
`<app_dir>/releases` sorted lexicographically:
- If `blue_green` is set: activates `to` in the inactive slot, verifies
  `blue_green.health`, runs `switch_command`, switches `current`, and stops
  the old slot.
- Otherwise: atomically switches `current` to `to` and runs `units`.

### 6.4 Status probe (`apps`)
Registers a Layer 0 Status Probe returning `extensions.apps`:
- Checks disk usage on `<app_root>`.
- For each requested app, reports:
  ```json
  { "name": "api", "current": "20261204182135-d548e11", "slot": "green", "mounted": false, "releases": 5 }
  ```

### 6.5 Client-side build contract
Deploy clients run builds outside target servers (locally or in CI):
- Connect and probe target OS and CPU architecture before building, exposing
  `TARGET_OS` and `TARGET_ARCH` (`amd64` or `arm64`) to build commands.
- Run explicit per-app hooks only (`build`, `release`, `after`, `done`). Do
  not discover hooks implicitly from directories.
- Before upload, inspect executables, `.so`, and `.node` files in the artifact
  and reject binaries compiled for a different OS or CPU architecture.

---

## 7. Runtime-Agnostic Composable Capabilities

Apps compose only the capabilities they require onto the Layer 1 Host Builder:

| Capability | Contributes to Manifest | Optional |
|---|---|---|
| `ingress` | Reverse proxy (`nginx` reference implementation; swappable with e.g. `caddy`), TLS (`acme/cert` or custom `file`), HTTP-to-HTTPS redirects, logrotate, per-app journal error tagging, proxy path rules, ports 80 and 443 | Yes (omitted for pure workers and jobs) |
| `database` | Local or dedicated-host DB server (`postgres`, `mariadb`) or external DB client, per-app DB and user provider resources, generated password secret | Yes (SQLite apps use `shared/` without a DB server) |
| `cache` | Local or dedicated-host Redis/Valkey service and firewall rules | Yes |
| `runtime` | Sandboxed `.service` and `.path` units, `blue-green` `@.service` template units, and `.timer` scheduled jobs | Yes (omitted for `static` apps) |
| `env` | Rendered `shared/.env` (`dotenv` or `systemd` `EnvironmentFile=` quoting), sensitive `file` resource, generated per-app secrets | Yes |

### Reference runtime-agnostic app types
- `static`: `ingress` (static document root and clean URL routing). No runtime,
  database, or env file.
- `service`: `ingress` (reverse proxy with WebSocket support), `runtime`
  (`blue-green` or `reload` web process, plus optional `workers` and `jobs`),
  `env`, and optional `database` or `cache`.
- `worker`: `runtime` (`workers` and/or `jobs`), `env`, and optional `database`
  or `cache`. No `ingress`.

Language runtimes (such as PHP-FPM, Rails, or Node) and framework stacks
compose these capabilities from above Layer 2 without extending `apps/v1`.

---

## 8. Standard Layer 2 Providers (`core/v1` Extensions)

All standard providers follow the single-pass `core/v1` Extension Provider
contract (Section 9 of `01-core.md`) and list all secret fields in
`resource.sensitive` JSON Pointers.

### 8.1 `acme` Provider (`acme/cert`)
Single-pass provider:

```json
{
  "kind": "acme/cert",
  "name": "example.com",
  "phase": "post",
  "group": "https",
  "spec": {
    "provider": "letsencrypt",
    "domains": ["example.com", "www.example.com"],
    "cert_path": "/etc/nginx/ssl/example.com.crt",
    "key_path": "/etc/nginx/ssl/example.com.key",
    "webroot": "/var/lib/acme/webroot",
    "enable_link": "/etc/nginx/sites-enabled/example.com.https.conf",
    "enable_target": "/etc/nginx/sites-available/example.com.https.conf",
    "email": "admin@example.com"
  },
  "notify": [
    { "unit": "nginx.service", "action": "reload", "check": ["nginx", "-t"] }
  ]
}
```

- `provider: "self-signed"` (phase `"files"`): generates an in-memory ECDSA
  P-256 certificate and writes `key_path` (`0600`) and `cert_path` (`0644`)
  before phase `services`.
- `provider: "letsencrypt"` (phase `"post"`):
  - During phase `services`, `ingress` starts serving port 80 (ACME HTTP-01
    `webroot`). The HTTPS server block is written to `enable_target` and not
    yet enabled.
  - In phase `post`, `acme/cert` runs `certbot certonly --webroot`, writes
    `key_path` (`0600`) and `cert_path` (`0644`), creates
    `enable_link -> enable_target` (when set), and triggers `notify` to reload
    ingress.
  - If DNS does not point at the host yet, `acme/cert` fails in phase `post`.
    The rest of the host remains converged, port 80 stays active, and only
    `acme/cert` stays `pending` until DNS points at the host.
- `OwnedPaths`: `[cert_path, key_path]` (plus `enable_link` when set).
- `Prune`: deletes the certbot lineage (for `letsencrypt`) and unlinks owned
  paths where `claimedFn(path)` returns `false`.

### 8.2 `mariadb` Provider (`mariadb/database`, `mariadb/user`)
Optional remote `server`: `{ "host", "port", "user", "password", "tls" }`
(`null` connects over the local unix socket as root).
- `mariadb/database` (phase `"post"`, `sensitive: ["/server/password"]`):
  batched `Observe` via `information_schema.SCHEMATA`; SQL passed on `stdin`
  with `MYSQL_PWD` in env (never argv or shell interpolation); `PrunePolicy`
  is `Warn` (never drops databases).
- `mariadb/user` (phase `"post"`, `sensitive: ["/password", "/server/password"]`):
  batched `Observe` via `mysql.user`; `Digest()` detects password and grant
  changes; `Prune` runs `DROP USER IF EXISTS` (warns if remote admin
  credentials are no longer in the manifest).

### 8.3 `postgres` Provider (`postgres/database`, `postgres/role`)
Optional remote `server`: `{ "host", "port", "user", "password", "sslmode" }`.
- `postgres/database` (phase `"post"`, `sensitive: ["/server/password"]`):
  batched `Observe` via `pg_database`; `PrunePolicy` is `Warn` (never drops
  databases).
- `postgres/role` (phase `"post"`, `sensitive: ["/password", "/server/password"]`):
  passes `PGPASSWORD` in env and parameterized queries (`psql -v`), never shell
  interpolation; `Prune` revokes privileges and drops the role when safe.

---

## 9. Conformance Test Vectors

A conforming `apps/v1` implementation MUST pass JSON test vectors covering:
1. `ReleaseSpec` and `RollbackSpec` validation (path traversal rejection,
   invalid unit actions, ambiguous `argv`/`script`, invalid slot names).
2. `Steps(spec)` deterministic ordering for `reload`, `restart`, and
   `blue-green` deployments.
3. `Previous(releases, current)` rollback selection and boundary cases.
