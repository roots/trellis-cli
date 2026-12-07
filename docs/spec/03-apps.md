# Layer 2: Apps and Atomic Releases (`apps/v1`)

Status: Draft (Normative).

## 1. Scope

`apps/v1` specifies single-host, runtime-agnostic application hosting and
atomic releases on top of `core/v1` and `overlay/v1`.

This layer is optional. Bare infrastructure hosts require only Layers 0 and 1.
Language packs (such as PHP, Rails, or Node), concrete state providers, and
local development workflows live outside the normative `apps/v1` body.

`apps/v1` defines:
1. App directory layout, unprivileged runtime identity, and `systemd` app
   sandbox.
2. Multi-process apps (`web`, `workers`, `jobs`) sharing one release.
3. Atomic Release and Rollback agent extension modes (`release/deploy`,
   `release/rollback`) with `reload`/`restart` activation and health-check
   rollback, plus the `apps` status probe.
4. Runtime-agnostic composable capabilities (`ingress`, `database`, `cache`,
   `runtime`, `env`).

Reference provider schemas (`acme`, `mariadb`, `postgres`) are in Appendix A.
Deferred multi-host and blue-green activation designs are in Appendix B.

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
  `AllowSudo` (unit reloads and restarts for the app's units).
- Deploys MUST NOT write arbitrary system configuration or modify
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

## 5. Atomic Release and Rollback Protocol

`apps/v1` registers two Layer 0 Agent extension modes (`release/deploy`,
`release/rollback`), one Status Probe (`apps`), and one secondary lock:

- **Secondary lock:** `/var/lib/<ns>/locks/release.lock` (mutually exclusive
  with root `apply`).
- **Privilege requirement:** Both modes MUST run as the unprivileged runtime
  user (`euid != 0`), opening `release.lock` read-only and acquiring
  `flock(LOCK_EX | LOCK_NB)`.

### 5.1 `release/deploy` request payload (`ReleaseSpec`)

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
  "units": [
    { "name": "app-api.service", "action": "restart" },
    { "name": "app-api-worker.service", "action": "restart" }
  ],
  "health": {
    "url": "http://127.0.0.1:8080/up",
    "timeout_seconds": 15,
    "interval_ms": 250
  },
  "after": [],
  "env": ["APP_ENV=production"],
  "env_file": "shared/.env",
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
- `env_file`, when set, MUST be a relative path without `..` traversal. When
  present on the host, the agent loads its `KEY=VALUE` entries into the
  environment of `before`, `upkeep`, and `after` commands before applying
  `APP_*` and `spec.env`.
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
4. Run `before` commands in `<rel_dir>`.
   - On failure in steps 1 through 4: remove `<rel_dir>` (if step 1 created it)
     and fail the deploy. The live app is unchanged.
5. Atomically switch `current`
   (`ln -sfn "releases/<id>" current.new && mv -T current.new current`). Record
   the previous release target (if any) before switching.
6. Run `upkeep` commands in `<current>`.
7. Reload or restart `units` (`sudo -n /usr/bin/systemctl <action> <unit>`).
8. If `health` is set: poll `health.url` (expect HTTP 2xx) or run
   `health.command` until `timeout_seconds`. On failure, if a previous release
   existed, atomically switch `current` back to it, re-run `units`, remove
   `<rel_dir>`, and fail the deploy.
9. Run `after` commands in `<current>`.
10. Prune (warning-only): keep the newest `keep` (default 5) releases; remove
    `<artifact>` and stale `*.tar.gz` files older than 60 minutes.

Result message: `{"from": "<prev_id>", "to": "<id>"}`.

### 5.2 `release/rollback` request payload (`RollbackSpec`)

```json
{
  "app": "api",
  "root": "/srv/apps",
  "units": [
    { "name": "app-api.service", "action": "restart" },
    { "name": "app-api-worker.service", "action": "restart" }
  ]
}
```

Reads `<app_dir>/current` (`from`), selects its immediate predecessor (`to`) in
`<app_dir>/releases` sorted lexicographically, atomically switches `current` to
`to`, and runs `units` via `sudo -n /usr/bin/systemctl`. Fails if `current` is
absent, not a symlink, or already the oldest release.

### 5.3 Status probe (`apps`)
Registers a Layer 0 Status Probe returning `extensions.apps`:
- Checks disk usage on `<app_root>`.
- For each requested app, reports:
  ```json
  { "name": "api", "current": "20261204182135-d548e11", "mounted": false, "releases": 5 }
  ```

### 5.4 Client-side build contract
Deploy clients run builds outside target servers (locally or in CI):
- Connect and probe target OS and CPU architecture before building, exposing
  `TARGET_OS` and `TARGET_ARCH` (`amd64` or `arm64`) to build commands.
- Run explicit per-app hooks only (`build`, `release`, `after`, `done`). Do
  not discover hooks implicitly from directories.
- Before upload, inspect executables, `.so`, and `.node` files in the artifact
  and reject binaries compiled for a different OS or CPU architecture.

---

## 6. Runtime-Agnostic Composable Capabilities

Apps compose only the capabilities they require onto the Layer 1 Host Builder:

| Capability | Contributes to Manifest | Optional |
|---|---|---|
| `ingress` | Reverse proxy (such as `caddy` or `nginx`), TLS, HTTP-to-HTTPS redirects, access log rotation, per-app journal error tagging, proxy path rules, ports 80 and 443 | Yes (omitted for pure workers and jobs) |
| `database` | Local DB server or external DB client, optional DB provider resources (Appendix A), generated password secret | Yes (SQLite uses `shared/` with no DB server) |
| `cache` | Local Redis/Valkey service | Yes |
| `runtime` | Sandboxed `.service` and `.path` units, and `.timer` scheduled jobs | Yes (omitted for `static` apps) |
| `env` | Rendered `shared/.env` (`dotenv` or `systemd` `EnvironmentFile=` quoting), sensitive `file` resource, generated per-app secrets | Yes |

### Reference runtime-agnostic app types
- `static`: `ingress` (static document root and clean URL routing). No runtime,
  database, or env file.
- `service`: `ingress` (reverse proxy with WebSocket support), `runtime`
  (web process, plus optional `workers` and `jobs`), `env`, and optional
  `database` or `cache`.
- `worker`: `runtime` (`workers` and/or `jobs`), `env`, and optional `database`
  or `cache`. No `ingress`.

Language runtimes (such as PHP-FPM, Rails, or Node) and framework stacks
compose these capabilities from above Layer 2 without extending `apps/v1`.

---

## 7. Conformance Test Vectors

A conforming `apps/v1` implementation MUST pass JSON test vectors covering:
1. `ReleaseSpec` and `RollbackSpec` validation (path traversal rejection,
   invalid unit actions, ambiguous `argv`/`script`).
2. `Steps(spec)` deterministic ordering and pre-switch vs post-switch
   classification.
3. `Previous(releases, current)` rollback selection and boundary cases.

---

## Appendix A: Reference Providers (Non-Normative)

`core/v1` defines the Extension Provider contract (Section 9 of `01-core.md`)
but requires no concrete providers. Tools compile in only the providers their
stack uses (for example, an app using Caddy and SQLite needs zero providers).

Below are reference schemas for common optional providers. All are single-pass
and declare secret fields via `resource.sensitive` JSON Pointers.

### A.1 `acme` (`acme/cert`)
Used when the ingress proxy does not manage ACME natively (such as `nginx` with
`certbot`; unnecessary with `caddy`).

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
- `provider: "letsencrypt"` (phase `"post"`): during phase `services`, ingress
  serves port 80 (`webroot`) while the HTTPS server block remains disabled at
  `enable_target`. In phase `post`, `acme/cert` runs `certbot certonly --webroot`,
  writes `key_path` and `cert_path`, links `enable_link -> enable_target`, and
  notifies ingress reload. If DNS is not pointed yet, only `acme/cert` remains
  `pending`.
- `OwnedPaths`: `[cert_path, key_path]` (plus `enable_link` when set).
- `Prune`: deletes the certbot lineage (for `letsencrypt`) and unlinks owned
  paths where `claimedFn(path)` is `false`.

### A.2 `mariadb` (`mariadb/database`, `mariadb/user`)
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

### A.3 `postgres` (`postgres/database`, `postgres/role`)
Optional remote `server`: `{ "host", "port", "user", "password", "sslmode" }`.
- `postgres/database` (phase `"post"`, `sensitive: ["/server/password"]`):
  batched `Observe` via `pg_database`; `PrunePolicy` is `Warn` (never drops
  databases).
- `postgres/role` (phase `"post"`, `sensitive: ["/password", "/server/password"]`):
  passes `PGPASSWORD` and target secrets in env and reads them via `psql`'s
  `\getenv` with `:'pw'` SQL literal quoting (never `-v pw=...` in argv or
  shell interpolation); `Prune` revokes privileges and drops the role when safe.

---

## Appendix B: Post-v1 Extensions (Non-Normative)

The following capabilities are deferred past v1 to keep initial implementation
scope small. Both layer onto `core/v1` and `overlay/v1` without changing
Layer 0:

1. **Small multi-host topologies (2 to 10 hosts):**
   - Environments expand from `host:` to `hosts:` with `private_ip` and `roles`
     (`web`, `worker`, `db`, `cache`, `edge`), plus optional `roles/<role>/files/`
     and per-host overlays.
   - Offline compilation emits one `core/v1` Manifest per host, wiring private
     connection strings (`DATABASE_URL`, `REDIS_URL`) and `AllowPort` source
     IP allow-lists statically.
   - Orchestration runs `plan`/`status` in parallel, `apply` by role tier
     (`db`/`cache` -> `worker`/`web` -> `edge`), and `deploy` as: build once,
     run `before` (migrations) once on a designated primary host, and activate
     remaining hosts one at a time.

2. **Blue-green zero-downtime HTTP activation:**
   - Uses a `systemd` template unit (`app-<name>@blue.service` and
     `app-<name>@green.service`) on two local ports (`port`, `port + 1`) and
     two root-owned immutable ingress upstream files.
   - Both `release/deploy` and `release/rollback` start the target release in
     the inactive slot, verify `health` before switching traffic, invoke a
     scoped root-owned slot-switch command to swap the upstream symlink and
     reload ingress, update `current`, and stop the old slot.
