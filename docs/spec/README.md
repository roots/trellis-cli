# Open Core Specification Suite

Status: Draft (`v1-draft`).

This directory defines a layered specification for declarative Linux server
configuration management (SCM) and application deployment using the POSIX
filesystem, `apt`/`dpkg`, and `systemd`.

The specification is language-agnostic. Implementations in Go, Rust, Python,
TypeScript, Zig, or other languages can interoperate at every normative
boundary.

## Scope and Architecture

The suite consists of five documents organized into layers. Tools can implement
only the layers they require.

| Document | Layer | Spec ID | Status | Scope |
|---|---|---|---|---|
| [01-core.md](01-core.md) | Layer 0 | `core/v1` | Normative | Host convergence: Manifest IR, 5 core primitives, single-pass Provider contract, 6-phase lifecycle, generations, locks, NDJSON Agent protocol (`plan`, `apply`, `status`) |
| [02-overlay.md](02-overlay.md) | Layer 1a | `overlay/v1` | Normative | Ordered file overlays, denied prefixes, Debian/Ubuntu and `systemd` path rules, Host Builder composition contract |
| [03-apps.md](03-apps.md) | Layer 2 | `apps/v1` | Normative | Single-host app layout and `systemd` sandbox, multi-process apps, atomic `release/deploy` and `release/rollback` (`reload`, `restart`, health rollback), runtime-agnostic capabilities; non-normative reference providers and post-v1 extensions in appendices |
| [04-project-profile.md](04-project-profile.md) | Layer 1b | `profile/v1` | Non-normative | Reference authoring format: YAML merge rules, `keys/`, age `secrets/`, lockfile, templates, local dev target |
| [05-cli-profile.md](05-cli-profile.md) | CLI | `cli/v1` | Non-normative | Minimal CLI contract for `core/v1` (`check`, `show`, `diff`, `plan`, `apply`, `status`) and optional `apps/v1` (`deploy`, `rollback`), flags, streams, exit codes, and CLI vs agent boundary |

Dependencies point downward only:

- Layer 0 (`core/v1`) does not depend on YAML, templates, overlays, apps,
  multi-host topologies, HTTP servers, databases, or containers. Any compiler
  can emit a `core/v1` Manifest JSON document.
- Layer 1a (`overlay/v1`) compiles resolved file trees into `core/v1`
  resources. It does not depend on a YAML schema or template engine.
- Layer 2 (`apps/v1`) defines runtime-agnostic application hosting and atomic
  releases on top of `core/v1` and `overlay/v1` using Layer 0 extension points
  (Providers, Extension Modes, and Status Probes).
- Layer 3 products and language packs (such as PHP, Laravel, WordPress, or
  Rails) compose Layers 0 through 2 and can define their own user-facing
  configuration schemas and CLI commands while preserving wire compatibility at
  Layers 0 through 2.

## Design Constraints

1. **Whole files and single ownership.** Every managed filesystem path and
   resource ID has at most one owner. Line-in-file and partial file edits are
   out of scope; use `.d/` drop-in directories.
2. **Offline compilation and exact convergence.** Compilation is pure and
   offline. The host engine observes live state, computes a pure diff, applies
   changes only when the live plan matches an approved plan hash, and prunes
   resources that are no longer declared.
3. **Standard OS runtime.** Target stock Debian and Ubuntu with `apt` and
   `systemd`. Do not require a resident host daemon, custom init system, or
   container image registry.
4. **Machine-verifiable guarantees.** Standard Linux configuration formats,
   offline strict validation, redacted plans with text file diffs, typed wire
   error codes, capability introspection, and checked file rollbacks.
5. **Small core with explicit extensions.** Keep Layer 0 limited to five OS
   primitives and move stateful domains (databases, ACME, app releases) into
   explicit extension envelopes.

## Conformance Language

The key words **MUST**, **MUST NOT**, **REQUIRED**, **SHALL**, **SHALL NOT**,
**SHOULD**, **SHOULD NOT**, **RECOMMENDED**, **MAY**, and **OPTIONAL** in the
normative documents are to be interpreted as described in RFC 2119.

## Conformance Testing

Each normative specification defines deterministic pure functions verifiable
with language-agnostic JSON test vectors:

- `core/v1`: canonical JSON hashing (RFC 8785 JCS), redaction, manifest
  validation, and planning (`Compute(manifest, observed) -> plan, plan_hash`).
- `overlay/v1`: path validation and path-rule compilation
  (`(path, bytes, executable, sensitive) -> resources, notifications`).
- `apps/v1`: `ReleaseSpec` and `RollbackSpec` validation, step generation
  (`Steps(spec)`), and previous-release selection (`Previous(releases, current)`).

## Versioning

- Each specification carries a major version identifier (`core/v1`,
  `overlay/v1`, `apps/v1`). Additive optional fields are backward-compatible
  within a major version. Breaking changes increment the major version.
- The Agent wire protocol carries an integer `protocol` version checked on
  every request.
