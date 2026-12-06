# Open Core Specification and Layered Architecture

Status: Architecture plan. Initial prototype work starts on the `rewrite`
branch in this repository with explicit layer boundaries. After validation,
Layers 0 through 2 will move to a standalone GitHub organization and
repository. `trellis-cli` 2.0 will import that open core as a dependency.

The layer specifications are in [`docs/spec/`](spec/README.md).

## Position in the Landscape

Server management tools usually force a tradeoff between imperative scripts,
heavy configuration management ecosystems, container platforms, or non-standard
operating systems:

- **Task runners (Ansible, Pyinfra):** Agentless SSH on standard Linux, but
  imperative. Removing a task leaves host state behind. Dry-run checks drift
  from real execution, and task-by-task SSH round-trips are slow.
- **Classic CM (Puppet, Chef, Salt):** Declarative convergence, but with
  resident daemons or heavy runtimes, large custom DSLs, dependency graphs,
  and partial file edits.
- **Container deployers (Docker with Kamal, Dokku, Coolify):** Atomic app
  switches and rollbacks, but require image builds, a container registry, and
  a second OS userland that bypasses distro `unattended-upgrades`.
- **Functional and image OSes (NixOS, `bootc`):** Pure offline compilation,
  generations, and exact pruning, but leave stock Debian/Ubuntu, FHS, and
  `apt` behind.

This open core applies pure offline compilation, generations, and automatic
pruning directly to stock Debian and Ubuntu with `apt`, `systemd`, and whole
files. There is no resident daemon, no custom DSL, and no container image
layer.

Key properties:

- **Minimal primitives:** Five OS primitives in Layer 0, whole files only, and
  path-derived rules for Debian/Ubuntu and `systemd`.
- **Alternative to containers:** Atomic releases, `systemd` sandboxing,
  blue-green zero-downtime switching on local ports, and distro security
  updates via `unattended-upgrades`.
- **Built for coding agents and operators:** Standard Linux config formats,
  offline strict validation, exact dry-run plans with file diffs and
  compare-and-swap plan hashes, lockfiles, typed wire errors, and checked
  rollbacks.
- **Fast execution:** Single SSH round-trip per run through a content-addressed
  static agent binary, batched system queries, and optional package prefetch
  and deferred daemon starts.

## Four Layers

```
Layer 3: Product / Domain (trellis-cli 2.0)
  WordPress app type, PHP language pack, `trellis.yml` / `sites:` adapter,
  fail2ban module, `wp`, `new`, `init`, `pull`, DB streaming + PHP rewrite
-----------------------------------------------------------------------------
Layer 2: Apps, Releases, Multi-Host, Standard Providers (docs/spec/03-apps.md)
  App layout and sandbox, multi-process apps (`web`, `workers`, `jobs`),
  small multi-host topologies (`hosts` + `roles`), atomic `release/deploy`
  and `release/rollback` (`reload`, `restart`, `blue-green`), runtime-agnostic
  capabilities (`ingress`, `database`, `cache`, `runtime`, `env`), standard
  providers (`acme`, `mariadb`, `postgres`)
-----------------------------------------------------------------------------
Layer 1: Host Overlay, Modules, Project Profile
  (docs/spec/02-overlay.md, docs/spec/04-project-profile.md)
  Ordered `files/` overlays, extensible Debian/Ubuntu + `systemd` path rules,
  Host Builder modules (`identity`, `ssh`, `firewall`, `swap`, `journald`,
  `updates`, `mail`), optional `host/upgrade` and `host/reboot` agent modes,
  reference YAML merge rule, `keys/`, age `secrets/`, lockfile, local dev VM
-----------------------------------------------------------------------------
Layer 0: Core Convergence Specification (docs/spec/01-core.md)
  Manifest JSON IR (5 core primitives + single-pass Provider envelope),
  6-phase Observe/Plan/Apply lifecycle, generations and redaction, host locks,
  pure NDJSON Agent wire protocol (`plan`, `apply`, `status`) + extension modes
```

Dependencies point downward only. Layer 0 has no knowledge of YAML, templates,
overlays, apps, multi-host topologies, HTTP, databases, or WordPress.

## Settled Architectural Decisions

### 1. Five core primitives plus single-pass compiled-in Providers
Layer 0 defines five OS primitives: `package`, `file`, `download`, `unit`, and
`exec`.

- `download` verifies SHA-256 and supports per-architecture URLs and optional
  `.tar.gz` single-file extraction (`member`). It does not parse OpenPGP
  keyrings on the host; APT signing keys are verified offline and delivered as
  plain `file` resources.
- `exec` stays minimal (command, inputs, redacted env, never pruned).
- Stateful domains that need safe secret quoting, batched observation, or path
  ownership coordination (`acme`, `mariadb`, `postgres`) use Layer 0's
  extension resource envelope (`<namespace>/<type>`) and single-pass `Provider`
  interface (`Observe`, `Diff`, `PrunePolicy`, `Apply`, `Prune`, `OwnedPaths`).
- `Provider` has no pre-service `Prepare()` hook. Single-purpose lifecycle
  hooks are avoided; `acme/cert` works single-pass by keeping port 80 ACME
  ingress live during `services` and activating HTTPS in `post`.
- Providers are compiled into the static agent binary through an explicit
  registry (no dynamic plugins, no `init()`).

### 2. Six linear phases
Layer 0 uses six linear phases with no arbitrary dependency graph:

1. `repos`: APT keys and sources, then `apt-get update`.
2. `packages`: single `apt-get` transaction.
3. `identity`: `sysusers.d` and `tmpfiles.d`, then `systemd-sysusers` and
   `systemd-tmpfiles`.
4. `files`: config files, unit files, downloads, then `daemon-reload` and
   `sysctl`.
5. `services`: reconcile `unit` states, prune removed resources in reverse
   phase order (`post` to `repos`), and flush deferred unit reloads/restarts
   with `check` commands and file rollback on failure.
6. `post`: stateful providers and user `exec` resources, followed by flushing
   any unit notifications triggered in `post`.

Performance optimizations (`policy-rc.d` deferred daemon starts, parallel
`.deb` prefetch, generation-1 `--force-unsafe-io`) are non-normative so minimal
implementations in other languages stay small.

### 3. Single extensible NDJSON agent binary
Layer 0 specifies pure newline-delimited JSON (NDJSON) over stdio with three
core modes (`plan`, `apply`, `status`), typed error codes with hints,
capability introspection, and named secondary locks for unprivileged modes.

Higher layers register extension modes and status probes into the same static
binary:

- Layer 1 registers `host/upgrade` and `host/reboot`.
- Layer 2 registers `release/deploy`, `release/rollback`, and the `apps` status
  probe.
- Layer 3 (`trellis-cli`) registers `content/export`, `content/import`, and
  `content/undo` (along with optional binary chunk framing for database
  streams).

Linux enforces privileges by UID (`root` vs app user), not by splitting code
across multiple binaries. One binary keeps single-upload caching and
single-round-trip `status`.

### 4. Multi-part language-agnostic specification
The open specification is split into four documents:

- Normative: `01-core.md` (`core/v1`), `02-overlay.md` (`overlay/v1`), and
  `03-apps.md` (`apps/v1`).
- Non-normative adaptable profile: `04-project-profile.md` (`profile/v1`).

All normative wire formats avoid Go-specific encodings: RFC 8785 JCS canonical
JSON hashing (with no floats in hashed fields), string enum phases, octal mode
strings, optional `content_base64`, canonical architecture names (`amd64`,
`arm64`), and RFC 6901 `sensitive` JSON Pointers.

### 5. Scope boundaries for OS rules and app hosting
- `02-overlay.md` includes only stock Debian/Ubuntu and `systemd` path rules
  (`apt`, `sshd`, `sudoers`, `sysctl`, `systemd` units/drop-ins/`[Install]`/
  `EnvironmentFile=`, `/usr/local/{bin,sbin}`). Legacy `cron`, Podman Quadlets,
  and `fail2ban` are excluded from the normative spec.
- `03-apps.md` models runtime-agnostic multi-process apps (`web`, `workers`,
  `jobs`), small multi-host topologies (`hosts` + `roles` compiled offline into
  per-host `core/v1` manifests), and three native `systemd` activation
  strategies (`reload`, `restart`, and `blue-green` zero-downtime slot
  switching for both deploy and rollback). Language packs (such as PHP) and
  local dev VMs live above `apps/v1`.

### 6. Prototype in `trellis-cli`, then extract
Initial refactoring happens on `rewrite` so existing tests and golden manifests
verify behavior. One-way layer imports will be enforced by `go list` tests
(matching `cmd/trellis-agent/deps_test.go`) and checked with a standalone
app-agnostic CLI before moving Layers 0 through 2 into their own repository.

## Current `rewrite` Couplings to Untangle

| Current Package | Coupling to Remove from Core | Target Layer |
|---|---|---|
| `internal/manifest` | `KindDatabase`, `KindDatabaseUser`, `KindCert`, `Roles`, decimal `FileMode`, int `Phase`, Go `json.Marshal` digest, `Download.Fingerprints` | Layer 0 (5 primitives, extension envelope, JCS) |
| `internal/engine` | `internal/mariadb`, `certbotCmd`, `selfSigned`, `issueCerts()`, `openpgp.go`, `/srv/www/acme`, `/srv/www` in `status.go`, `upgrade.go` | Layer 0 core; Layer 1 `host/upgrade`; Layer 2 `provider/mariadb`, `provider/acme`, `apps` probe |
| `internal/state` | Hardcoded `/var/lib/trellis`, `deploy.lock`, `content.lock` | Layer 0 parameterized `<ns>` state dir and named secondary locks |
| `internal/agent` | Hardcoded `deploy`, `rollback`, `upgrade`, `reboot`, `export`, `import`, `undo`, and chunk framing in core | Layer 0 NDJSON core (`plan`, `apply`, `status`); Layer 1 `host/*`; Layer 2 `release/*`; Layer 3 `content/*` |
| `internal/compile/files.go` | Hardcoded `/etc/nginx/`, `/etc/php/`, `/etc/mysql/`, `/etc/fail2ban/`, `/etc/cron.d/`, Quadlets | Layer 1a Debian/Ubuntu + `systemd` table plus `AddPathRule()` |
| `internal/compile/base.go` | Monolithic server baseline, `fail2ban`, `/srv/www` user layout | Layer 1 composable Host Builder modules; `fail2ban` to Layer 3 |
| `internal/compile/web.go`, `db.go` | Unconditional nginx and MariaDB on every host | Layer 2 optional capabilities (`ingress`, `database`, `cache`) |
| `internal/release` | Hardcoded `Root = "/srv/www"`, `TRELLIS_*` env vars, single-slot restart only | Layer 2 configurable `app_root`, neutral env prefix, `blue-green` slot switching |
| `internal/rewrite`, `internal/content` | Linked directly into core `agent` | Layer 3 `trellis-cli` agent extension |

## Layer 3: What Stays in `trellis-cli` 2.0

After Layers 0 through 2 are extracted, `trellis-cli` is a WordPress layer:

- **PHP and WordPress stacks:** compose Layer 2 `ingress`, `database`,
  `runtime`, and `env` with PHP-FPM, Composer, Bedrock nginx rules, WP-Cron
  timers, generated salts, and `wp core update-db` release upkeep.
- **`fail2ban` module:** SSH and WordPress (`wp-login`, `xmlrpc`) jails plus
  `/etc/fail2ban/**` path rule.
- **Config adapter:** `trellis.yml` maps `sites:` to Layer 2 `apps:` with
  WordPress defaults (`type: wordpress`, `app_root: /srv/www`, runtime user
  `web`, `writable: [web/app/uploads]`, state namespace `trellis`).
- **WordPress CLI and agent extensions:** `wp`, `new` (Bedrock), `init`
  (Bedrock detector), `pull` (database pull with URL rewrite), and the
  `content/*` streaming agent modes wrapping `internal/rewrite`.

## Open Implementation Questions

- **Project name and default namespace:** name for the standalone repository,
  spec URI prefix, and default `/var/lib/<namespace>/` directory.
- **Template engine in Layer 1b:** keep Go `text/template` in the reference
  profile or specify a smaller cross-language template subset.
- **Artifact transfer in `release/deploy`:** keep SSH file upload followed by
  `release/deploy`, or also allow streaming the release tarball over an
  optional chunked stream.
