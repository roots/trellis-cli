# Open Core Specification and Layered Architecture

Status: architecture plan. Initial prototype work starts in this repository on
the `rewrite` branch, with strict layer boundaries ready for extraction into a
new standalone GitHub organization and repository. `trellis-cli` 2.0 will then
be built on top of that open core.

The layer specifications live in [`docs/spec/`](spec/README.md).

## Motivation

The `rewrite` branch replaces Ansible with a minimal, filesystem-and-systemd
software configuration management (SCM) engine for Ubuntu and Debian:

- whole files with single ownership per path;
- `systemd` (`sysusers`, `tmpfiles`, units, drop-ins, timers, Quadlet, sandbox)
  for identity, directories, services, and jobs;
- pure compilation to a closed Manifest IR;
- a stateless, content-addressed agent over stdio/SSH with generations, plan
  hashes, and checked file rollbacks.

Today that engine lives inside `trellis-cli` alongside WordPress and web-site
assumptions. Separating it into an **open core specification** with clear
layers lets:

1. the core engine and filesystem/systemd authoring model stand alone as an
   app-agnostic, multi-language specification (with a Go reference
   implementation);
2. "sites" be reframed as an optional, composable **apps** layer on top of the
   host core;
3. `trellis-cli` 2.0 become a thin, WordPress-first product layer on top of the
   open core.

## Four Layers

```
Layer 3: Product / Domain (trellis-cli 2.0)
  WordPress app type, `trellis.yml` / `sites:` adapter, `wp`, `new`, `init`,
  `pull`, DB content streaming + PHP serialization rewrite
─────────────────────────────────────────────────────────────────────────────
Layer 2: Apps & Releases (docs/spec/03-apps.md)
  `apps:` model, atomic releases and rollbacks, app sandbox, composable
  capabilities (ingress, database, runtime, env, dev VM), standard providers
  (`acme`, `mariadb`, `postgres`)
─────────────────────────────────────────────────────────────────────────────
Layer 1: Host Overlay, Modules & Project Profile
  (docs/spec/02-overlay.md + docs/spec/04-project-profile.md)
  `files/` overlays, extensible OS path-derived rules, composable Host Builder
  modules (identity, ssh, firewall, fail2ban, swap, journald, updates, mail),
  reference YAML merge rule, `keys/`, age `secrets/`, lockfile
─────────────────────────────────────────────────────────────────────────────
Layer 0: Open Core Spec — Host Convergence (docs/spec/01-core.md)
  Manifest JSON IR (5 core primitives + Provider extension envelope),
  6-phase Observe/Plan/Apply lifecycle, generations & redaction, host locks,
  stateless Agent stdio protocol (+ Mode extension envelope & chunk framing)
```

Imports and dependencies flow strictly downward. Layer 0 knows nothing about
YAML, templates, apps, HTTP, databases, or WordPress.

## Settled Architectural Decisions

### 1. Core primitives: 5 OS primitives + compiled-in Providers
Layer 0 defines five closed OS primitives: `package`, `file`, `download`,
`unit`, and `exec`.

Complex stateful resources that require safe secret handling, path ownership
coordination, batched observation, or multi-step lifecycles (`mariadb/*`,
`postgres/*`, `acme/cert`) are **not** baked into Layer 0 and are **not**
squeezed into shell `exec` scripts. Instead, Layer 0 defines an extension
resource envelope (`kind: "<namespace>/<type>"`) and a compiled-in `Provider`
contract.

- Core `exec` stays small and simple (no `check` / `prune` mini-DSL).
- Layer 0 has zero MariaDB, certbot, or web dependencies.
- Product CLIs embed their own static agent binary compiled with the exact
  providers they emit; the agent handshake verifies required provider
  namespaces before observing or changing the host.

### 2. Execution lifecycle: 6 fixed phases + optional `Provider.Prepare`
Layer 0 uses six linear OS phases instead of an arbitrary dependency graph:

1. `repos` — apt keys and sources -> `apt-get update`
2. `packages` — single apt transaction (`policy-rc.d` defers daemon starts)
3. `identity` — `sysusers.d`, `tmpfiles.d` -> `systemd-sysusers`, `systemd-tmpfiles`
4. `files` — config files, unit files, downloads, and `Provider.Prepare()` -> `daemon-reload`, `sysctl`
5. `services` — start deferred daemons, reconcile unit states
   - prune removed resources in reverse phase order (`6 -> 1`)
   - flush deferred unit reloads/restarts (gated on `check` with file rollback)
6. `post` — stateful providers (databases, ACME issuance) and user `exec`s
   - flush any unit reloads/restarts triggered during `post`

`Provider.Prepare()` solves two-phase resources (such as writing a self-signed
placeholder before `nginx` starts and issuing an ACME cert in `post` after
`nginx` reloads) without breaking single path ownership or hardcoding `certbot`
in the engine.

### 3. Single extensible agent binary (not one binary per layer)
Layer 0 specifies the stdio JSON-lines protocol, optional length-prefixed
binary chunk framing, host locks (including unprivileged secondary locks), and
five core modes (`plan`, `apply`, `status`, `upgrade`, `reboot`).

Higher layers register extension modes (`<namespace>/<op>`) and status probes
into the same static `CGO_ENABLED=0` agent binary:

- Layer 2 registers `release/deploy`, `release/rollback`, and release status.
- Layer 3 (`trellis-cli`) registers `content/export`, `content/import`, and
  `content/undo` (keeping MariaDB dumps and `internal/rewrite` out of Layers 0
  and 2).

Linux enforces privilege boundaries by UID (`root` vs app user), not by binary
separation, so one binary preserves single-round-trip `status` and single
upload caching without weakening isolation.

### 4. Multi-part open spec, implementable in any language
The open specification is split into independent, versioned documents:

- **Normative:** `01-core.md` (Layer 0), `02-overlay.md` (Layer 1a path rules),
  and `03-apps.md` (Layer 2 apps, releases, and standard providers).
- **Adaptable profile:** `04-project-profile.md` (Layer 1b YAML config,
  `keys/`, age `secrets/`, lockfile), so standalone tools and Layer 3 products
  like `trellis-cli` can specialize user-facing config vocabulary while sharing
  Layers 0–2.

To support implementations in Go, Rust, Python, TypeScript, and other
languages, all normative formats avoid Go-specific encodings: RFC 8785 JCS
canonical JSON hashing, string enum phases, octal mode strings, optional
`content_base64`, canonical architecture names (`amd64`, `arm64`), RFC 6901
`sensitive` JSON Pointers, and language-agnostic conformance test vectors.

### 5. Prototype in `trellis-cli`, extract to standalone repo
Initial prototyping happens in this repository so existing unit tests, golden
manifests, and VM end-to-end tests protect the refactor. One-way layer import
rules will be enforced by `go list` tests (matching `cmd/trellis-agent/deps_test.go`)
and verified by a minimal app-agnostic CLI before extracting Layers 0–2 into
their own GitHub org and repository.

## Current `rewrite` Couplings to Untangle

| Current Package | Coupling to Remove from Core | Target Layer |
|---|---|---|
| `internal/manifest` | `KindDatabase`, `KindDatabaseUser`, `KindCert`, `Roles`, decimal `FileMode`, int `Phase`, Go `json.Marshal` digest | Layer 0 (5 primitives + extension envelope + JCS) |
| `internal/engine` | `internal/mariadb`, `certbotCmd`, `selfSigned`, `issueCerts()`, `/srv/www/acme`, `/srv/www` in `status.go` | Layer 0 core + Layer 2 `provider/mariadb`, `provider/acme`, status probes |
| `internal/state` | Hardcoded `/var/lib/trellis` and `deploy.lock` / `content.lock` | Layer 0 parameterized `<namespace>` state dir + named secondary locks |
| `internal/agent` | Hardcoded `deploy`/`rollback`/`export`/`import`/`undo` modes | Layer 0 core modes + Layer 2 `release/*` + Layer 3 `content/*` |
| `internal/compile/files.go` | Hardcoded `/etc/nginx/`, `/etc/php/`, `/etc/mysql/` path rules | Layer 1a OS path-rule table + extensible rule registration |
| `internal/compile/base.go` | Monolithic server baseline + `/srv/www` user layout | Layer 1 composable host modules (`Builder` hooks) |
| `internal/compile/web.go`, `db.go` | Unconditional nginx and MariaDB for every project | Layer 2 composable capabilities (`ingress`, `database`) |
| `internal/release` | Hardcoded `Root = "/srv/www"` and `TRELLIS_*` env vars | Layer 2 configurable app root and neutral env prefix |
| `internal/rewrite`, `internal/content` | Linked directly into `cmd/trellis-agent` via core `agent` | Layer 3 `trellis-cli` agent extension |

## Layer 3: What Stays in `trellis-cli` 2.0

Once Layers 0–2 are extracted, `trellis-cli` becomes a thin WordPress product:

- **WordPress app type:** composes Layer 2 `php`, `ingress`, `mariadb`,
  `sandbox`, `env`, and scheduled jobs with Bedrock nginx rules, WP-Cron timer,
  WordPress fail2ban jails, generated salts, and `wp core update-db` release
  upkeep.
- **Config adapter:** `trellis.yml` maps `sites:` to Layer 2 `apps:` with
  WordPress defaults (`type: wordpress`, root `/srv/www`, `writable: [web/app/uploads]`,
  state namespace `trellis`).
- **WordPress commands & agent extension:** `wp`, `new` (Bedrock scaffold),
  `init` (Bedrock detector), `pull` (database pull + URL rewrite), and the
  `content/*` agent modes wrapping `internal/rewrite`.

## Open Implementation Questions

- **Project name & default namespace:** placeholder name for the standalone
  repo, spec URI prefix, and default `/var/lib/<namespace>/` directory.
- **Template engine in Layer 1b:** keep Go `text/template` in the reference
  profile or specify a smaller cross-language template subset.
- **Release artifact transport:** keep SSH file upload followed by
  `release/deploy`, or also allow streaming the artifact tarball over the
  agent's binary chunk framing.
