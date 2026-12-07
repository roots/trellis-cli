# Layer 0: Core Convergence Specification (`core/v1`)

Status: Draft (Normative).

## 1. Scope and Non-Goals

`core/v1` specifies single-host desired-state convergence for Debian and Ubuntu
Linux systems running `systemd` and `apt`/`dpkg`.

It defines:
1. The Manifest Intermediate Representation (IR), including JSON schema,
   invariants, redaction, and hashing.
2. Five core OS primitives and a single-pass Extension Provider contract.
3. Observe, Plan, and Apply semantics and the 6-phase execution lifecycle.
4. On-host state, generation archives, and locking.
5. A transport-agnostic, newline-delimited JSON (NDJSON) Agent wire protocol
   (`plan`, `apply`, `status`) over stdio.

Non-goals:
- YAML configuration, template rendering, and project layouts (see Layer 1).
- Application hosting, HTTP ingress, TLS, databases, and containers (see
  Layer 2).
- Multi-host orchestration (see Layer 2).
- Partial file edits, resident host daemons, image registries, and remote state
  backends.
- Arbitrary resource dependency graphs.

---

## 2. Target Host Contract

A conforming host MUST run Debian or Ubuntu Linux with:
- `/etc/os-release` defining `ID` and `VERSION_ID`, normalized as
  `<ID>-<VERSION_ID>` (for example `ubuntu-24.04` or `debian-13`);
- `apt-get` and `dpkg-query`;
- `systemd` (`systemctl`, `systemd-sysusers`, `systemd-tmpfiles`).

How the host is provisioned (cloud instance, bare metal, or VM) is out of scope.

Core convergence operations (`plan`, `apply`) MUST execute with root privileges
(`euid == 0`). Unprivileged extension modes MAY execute as non-root users under
named secondary locks (Section 10.2).

---

## 3. Cross-Language Encoding Conventions

All wire and on-disk formats use UTF-8 JSON with the following rules so
implementations in different languages produce identical hashes and
interoperate:

| Concept | Normative Representation |
|---|---|
| Canonical JSON | RFC 8785 (JCS): UTF-8, object keys sorted in UTF-16 code unit order, no insignificant whitespace. Hashed Manifest IR fields MUST NOT contain floating-point numbers. |
| Hashing | Lowercase hexadecimal SHA-256 (64 hex characters) |
| Phases | String enum: `"repos"`, `"packages"`, `"identity"`, `"files"`, `"services"`, `"post"` |
| File modes | 4-digit octal string matching `^[0-7]{4}$` (for example `"0644"`, `"0755"`, `"0440"`) |
| File payloads | Either `"content"` (UTF-8 string) or `"content_base64"` (RFC 4648 standard base64 string), never both |
| Architectures | `"amd64"` (`x86_64`) or `"arm64"` (`aarch64`) |
| Timestamps | RFC 3339 UTC string (for example `"2026-12-04T18:21:35Z"`) |
| Resource ID | `<kind>:<name>`, where `<kind>` is a core kind (`[a-z0-9_]+`) or an extension kind (`<namespace>/<type>`) |

Implementations MUST NOT depend on integer enums or language-specific struct
field ordering when computing hashes.

---

## 4. Manifest IR

A Manifest represents the offline-compiled desired state of one host. The host
agent MUST NOT evaluate templates or expressions inside a Manifest.

```json
{
  "spec": "core/v1",
  "node": "203.0.113.10",
  "os": "ubuntu-24.04",
  "requires": {
    "providers": ["acme", "mariadb"]
  },
  "resources": [],
  "warnings": []
}
```

### 4.1 Top-level fields
- `spec` (string, REQUIRED): MUST equal `"core/v1"`.
- `node` (string, REQUIRED): Identifier for the target host.
- `os` (string, OPTIONAL): Expected host OS `<ID>-<VERSION_ID>`. When
  non-empty, the agent MUST compare it with `/etc/os-release` and abort with
  error code `os_mismatch` if they differ.
- `requires` (object, OPTIONAL):
  - `providers` (string[], OPTIONAL): Extension provider namespaces required to
    plan or apply this Manifest. Implementations SHOULD also derive required
    namespaces from all extension `kind` values in `resources`.
- `resources` (Resource[], REQUIRED): Desired host resources.
- `warnings` (string[], OPTIONAL): Compiler warnings forwarded into plans.

### 4.2 Resource envelope

```json
{
  "kind": "file",
  "name": "/etc/nftables.conf",
  "phase": "files",
  "group": "firewall",
  "spec": { ... },
  "sensitive": [],
  "notify": [
    {
      "unit": "nftables.service",
      "action": "reload",
      "check": ["nft", "-c", "-f", "/etc/nftables.conf"]
    }
  ]
}
```

- `kind` (string, REQUIRED): One of the five core kinds (`"package"`, `"file"`,
  `"download"`, `"unit"`, `"exec"`) or an extension kind `<namespace>/<type>`
  matching `^[a-z][a-z0-9_-]*/[a-z][a-z0-9_-]*$`.
- `name` (string, REQUIRED): Non-empty identifier unique within `kind`.
- `phase` (string, REQUIRED): One of the six phase strings.
- `group` (string, OPTIONAL): Display grouping hint for client UIs (for example
  `"firewall"`, `"database"`, `"https"`). Ignored by the engine.
- `spec` (object, REQUIRED): Kind-specific desired state.
- `sensitive` (string[], OPTIONAL): RFC 6901 JSON Pointers into `spec` marking
  secret values (Section 7). This allows any Layer 0 tool to redact and digest
  extension resources without loading provider code.
- `notify` (Notify[], OPTIONAL): Side effects triggered when the resource is
  created, updated, removed, run, or pruned (Section 6).

### 4.3 Ownership and canonicalization invariants
1. **Unique Resource ID:** No two resources in a Manifest may share
   `<kind>:<name>`. Duplicates MUST be rejected as an ownership conflict.
2. **Unique Filesystem Path:** No two resources in a Manifest may write the
   same path across `file` (when `absent` is `false`), `download`, and any
   extension resource's `OwnedPaths`. Conflicts MUST be rejected.
3. **Canonical Ordering:** Before hashing or serializing, `resources` MUST be
   sorted by `(phase_index, id)` where `phase_index` is:
   `repos (0) < packages (1) < identity (2) < files (3) < services (4) < post (5)`,
   and `id` is sorted in UTF-8 byte order. `warnings` and `requires.providers`
   MUST be sorted and deduplicated.

---

## 5. Core Primitives

### 5.1 `package`
Manages an `apt` package. Default phase: `"packages"`. `name` MUST equal
`spec.name`.

```json
{
  "name": "nginx",
  "version": "1.28.0-1~noble"
}
```

- `name` (string, REQUIRED): Debian package name.
- `version` (string, OPTIONAL): Exact package version pin (`<name>=<version>`).
  When omitted, any installed version satisfies the resource.
- **Observe:** Single batched `dpkg-query` (`${db:Status-Abbrev}`) across all
  desired and previously owned packages. A package counts as installed when its
  trimmed status is `ii` (install/installed) or `hi` (hold/installed) with no
  error flag.
- **Apply:** All created and updated packages in a phase MUST be installed in a
  single `apt-get install` transaction with non-interactive options
  (`DEBIAN_FRONTEND=noninteractive`, `--force-confdef`, `--force-confold`).
  Optional speedups are described in Appendix A.
- **Prune:** Batched `apt-get remove -y -q`.

### 5.2 `file`
Manages a whole regular file at an absolute path. Default phase: `"files"`.
`name` MUST equal `spec.path`.

```json
{
  "path": "/etc/sudoers.d/90-core",
  "content": "admin ALL=(ALL) NOPASSWD:ALL\n",
  "mode": "0440",
  "owner": "root",
  "group": "root",
  "absent": false,
  "sensitive": false,
  "validate": ["visudo", "-cf", "%s"],
  "defines_unit": ""
}
```

- `path` (string, REQUIRED): Clean absolute path.
- `content` / `content_base64` (string, OPTIONAL): Desired file bytes. Omitted
  when `absent` is `true`. Small static artifacts such as APT repository
  signing keys SHOULD be inlined as `file` resources rather than downloaded on
  the host.
- `mode` (string, REQUIRED unless `absent` is `true`): 4-digit octal permission
  string.
- `owner`, `group` (string, REQUIRED unless `absent` is `true`): Owner and
  group names.
- `absent` (bool, OPTIONAL, default `false`): When `true`, ensures `path` does
  not exist.
- `sensitive` (bool, OPTIONAL, default `false`): Marks content secret for
  redaction.
- `validate` (string[], OPTIONAL): Command run on a staged temporary file
  before atomic replacement. Every `"%s"` substring in an argument is replaced
  with the staged file path. A non-zero exit MUST fail the resource and leave
  the live file unchanged.
- `defines_unit` (string, OPTIONAL): Systemd unit name defined by this file.
  Before pruning the file, the engine MUST stop this unit if not already
  stopped.
- **Observe:** `stat` (existence, mode, owner, group) plus SHA-256 of bytes
  when `absent` is `false`. For non-sensitive UTF-8 text files, agents MAY
  compute a unified diff against desired content for the plan (Section 8.1).
- **Apply:** Back up previous file state in memory (for notification rollback).
  Write to a temporary file in the target directory, apply mode and ownership,
  run `validate` if set, and atomically `rename` into place. If `absent` is
  `true`, unlink `path`. If packages were installed earlier in the same run,
  the engine MUST re-check desired-`absent` files before phase `files` so
  default files created by packages are removed in the same run.
- **Prune:** Stop `defines_unit` if set, back up the file, and unlink unless
  another desired resource claims `path`.

### 5.3 `download`
Fetches a remote binary or static file directly on the host. Default phase:
`"files"`. `name` MUST equal `spec.path`.

```json
{
  "path": "/usr/local/bin/tool",
  "mode": "0755",
  "url": "https://example.org/tool-amd64.tar.gz",
  "sha256": "...",
  "member": "tool",
  "arch": {
    "amd64": { "url": "...", "sha256": "..." },
    "arm64": { "url": "...", "sha256": "..." }
  }
}
```

- `path` (string, REQUIRED): Clean absolute destination path.
- `mode` (string, REQUIRED): 4-digit octal permission string (owner and group
  `root:root`).
- `url` (string, OPTIONAL): Direct download URL.
- `arch` (map[arch -> `{url, sha256}`], OPTIONAL): Per-architecture sources.
  Exactly one of `url` or `arch` MUST be set. Before planning, the agent MUST
  resolve `arch` for the host's canonical architecture into `url` and `sha256`
  and clear `arch`, failing if the host architecture is absent.
- `sha256` (string, OPTIONAL): Expected SHA-256 of the downloaded bytes (the
  archive bytes when `member` is set). Compilers SHOULD always pin `sha256`.
- `member` (string, OPTIONAL): Regular file path to extract from a `.tar.gz`
  archive after `sha256` verification.
- **Observe:** `stat` (existence, mode); SHA-256 of the on-disk file when
  `sha256` is set and `member` is empty. When `member` is set, change detection
  compares desired `sha256` against the last applied generation's `sha256`.
- **Prune:** Unlink unless claimed by another desired resource.

OpenPGP keyring parsing is excluded from `core/v1`. Verify APT repository
signing keys offline when pinning them, and deliver them as `file` resources in
phase `repos`.

### 5.4 `unit`
Manages a `systemd` unit's enablement and active state. Default phase:
`"services"`. `name` MUST equal `spec.unit`.

```json
{
  "unit": "nginx.service",
  "enabled": true,
  "active": true
}
```

- `unit` (string, REQUIRED): Systemd unit name (for example `nginx.service`,
  `backup.timer`, `swapfile.swap`).
- `enabled` (bool or null, OPTIONAL): `true` to enable, `false` to disable, or
  `null`/omitted to leave enablement unmanaged (for example generator units).
- `active` (bool, REQUIRED): `true` to ensure active, `false` to ensure
  stopped.
- **Observe:** Single batched `systemctl show --property=Id,LoadState,ActiveState,UnitFileState`.
  `ActiveState` of `active` or `reloading` counts as active. `UnitFileState` of
  `enabled` or `enabled-runtime` counts as enabled.
- **Apply:** Re-check unit state at the start of `services` if packages were
  installed earlier in the run. Units started by package postinst scripts MUST
  NOT suppress pending reload or restart notifications. Batch `--no-reload`
  enable/disable commands followed by one `systemctl daemon-reload`.
- **Prune:** `systemctl disable --now <unit>`, ignoring missing or unloaded
  units.

### 5.5 `exec`
Guarded command primitive for host actions not covered by the other four
primitives. Default phase: `"post"`.

```json
{
  "command": ["timedatectl", "set-timezone", "UTC"],
  "inputs": "UTC",
  "env": {
    "AUTH_KEY": "..."
  }
}
```

- `command` (string[], REQUIRED): Non-empty argv executed directly (without a
  shell unless `command[0]` invokes one).
- `inputs` (string, REQUIRED): Input string or hash (for example a hash of
  watched files) that triggers re-execution when it changes.
- `env` (map[string -> string], OPTIONAL): Environment variables passed to
  `command`. All values are treated as sensitive and redacted in plans and
  generations.
- **Observe and Diff:** Runs when never applied in the previous trusted
  generation, or when `command`, `inputs`, or redacted `env` differs.
- **Prune:** Never pruned. Removing an `exec` drops it from future generations.

Users, groups, directories, and symlinks are not separate primitives. Express
them as `file` resources in phase `identity` targeting `/etc/sysusers.d/*` and
`/etc/tmpfiles.d/*` with `systemd-sysusers` and `systemd-tmpfiles` command
notifications.

---

## 6. Notifications and Checked Rollbacks

Any resource MAY declare `notify` entries. Each `Notify` sets exactly one of
`command` or `unit`:

```json
{ "command": ["systemctl", "daemon-reload"], "check": [] }
```
```json
{ "unit": "nginx.service", "action": "reload", "check": ["nginx", "-t"] }
```

- **Command notifications (`command`):** Deduplicated by exact argv within a
  phase and run once at the end of that phase (or prune phase). If `check` or
  `command` exits non-zero, the engine MUST restore all `file` resources
  modified in this run that triggered that notification key and mark them
  incomplete.
- **Unit notifications (`unit`, `action: "reload" | "restart"`):** Deferred
  and deduplicated by unit name. `"restart"` takes precedence over `"reload"`.
  Skipped if the unit was freshly started during `services` or stopped during
  `prune` in the same run (notifications triggered during `post` always run).
- **Checked rollback:** Before executing a unit notification with `check`, the
  engine runs `check`. If `check` exits non-zero, the engine MUST restore all
  `file` resources modified in this run that triggered that notification, mark
  those files incomplete, and fail the run with error code `check_failed`.
- `reload` runs `systemctl try-reload-or-restart <unit>`. `restart` runs
  `systemctl try-restart <unit>`.

---

## 7. Redaction and Content Hashing

### 7.1 Salted redaction function
Define `redact(id, value)`:
- If `value == ""` or `value` starts with `"redacted:sha256:"`, return `value`.
- Otherwise return `"redacted:sha256:" + hex(sha256(utf8(id) || 0x00 || utf8(value)))`.

### 7.2 Resource redaction (`Resource.Redacted()`)
1. `file` with `spec.sensitive == true`:
   - If `spec.content` is set, replace it with `redact(id, spec.content)`.
   - If `spec.content_base64` is set, replace it with `redact(id, spec.content_base64)`.
2. `exec` with non-empty `spec.env`:
   - Replace each `env[k]` with `redact(id, k + "=" + env[k])` unless already
     redacted.
3. Any resource with non-empty `sensitive` JSON Pointers:
   - For each RFC 6901 pointer `ptr` resolving to a non-empty scalar value `v`
     in `spec`: if `v` is not already redacted, replace it with
     `redact(id, ptr + "=" + canonical_string(v))`, where `canonical_string(v)`
     is `v` if `v` is a JSON string, or `JCS(v)` otherwise.

Redaction MUST be idempotent: `Redacted(Redacted(r)) == Redacted(r)`.

### 7.3 Digests and hashes
- **`Resource.Digest()`:** `hex(sha256(JCS(Resource.Redacted())))`. A raw
  resource and its stored redacted copy produce the same digest.
- **`Manifest.Hash()`:** Over finalized `resources` in canonical order:
  `hex(sha256(concat(r.Digest() for r in resources)))`.
- **`Plan.Hash()`:** Over `plan.manifest_hash` and `plan.actions` in execution
  order:
  `hex(sha256(manifest_hash + "\n" + join("\n", "<op> <id> <resource.Digest()>")))[:16]`.

---

## 8. Execution Lifecycle and Planning

### 8.1 Pure planning (`Compute(desired, observed) -> Plan`)
Planning is a pure function of the finalized `Manifest` and the `Observed`
snapshot (including the `previous` generation).

Action operations:
- `create`: resource does not exist on the host.
- `update`: resource exists but differs from desired state.
- `remove`: `file` with `absent: true` exists on the host.
- `run`: `exec` has not run or its `command`, `inputs`, or redacted `env`
  changed.
- `prune`: resource was owned by `previous` generation (applied or pending), is
  absent from `desired`, and still exists on the host.

Each `Action` contains `{op, resource, reasons}` and an OPTIONAL `diff`
(unified diff string) for non-sensitive UTF-8 text `file` updates. `diff` MUST
NOT be set for `sensitive: true` files and MUST be excluded from `Plan.Hash()`.

Ordering in `Plan.Actions`:
1. Forward actions (`create`, `update`, `remove`, `run`) in canonical manifest
   order `(phase, id)`.
2. `prune` actions in reverse phase order (`post` to `repos`), then `id` order.

### 8.2 Apply execution order (6 phases)
1. Execute phases 1 through 5 in order (`repos`, `packages`, `identity`,
   `files`, `services`):
   - Before `files`, if packages were installed, re-check desired-`absent`
     files.
   - At the start of `services`, if packages were installed, re-check unit
     states (and start deferred daemons if Appendix A's `policy-rc.d`
     optimization was used).
   - At the end of each phase, run deduplicated phase command notifications and
     queue unit notifications.
2. Execute `prune` actions in reverse phase order (`post` to `repos`), running
   their phase command notifications and queuing unit notifications.
3. Flush all deferred unit notifications (running `check` and rolling back
   triggering files on failure).
4. Execute phase 6 (`post`): apply `post` actions (stateful providers and
   `exec` resources) and phase command notifications.
5. Flush any unit notifications triggered during phase 6 (`post`).
6. Record the new generation (Section 10.1), even if a step failed.

### 8.3 Partial failure semantics
If `apply` fails partway through:
- Resources already converged before the failure are recorded in the new
  generation's `manifest` (trusted for future change detection).
- Resources that failed or were not reached are recorded in `pending` (keeping
  their prior trusted record in `manifest` if one existed).
- Previously owned resources not yet pruned are kept in `pending`.
- `generation.failed` is set to `true`.
- `Owned()` is the union of `manifest` and `pending`, so pruning tracks
  partially created resources on subsequent runs.

---

## 9. Extension Provider Contract

An Extension Provider handles one or more `<namespace>/<type>` resource kinds
compiled into an agent binary. Providers MUST be registered explicitly (no
implicit global registration) and MUST be single-pass:

- `Namespace() -> string`
- `Validate(resource) -> error`
- `OwnedPaths(resource) -> []string`: filesystem paths written by this
  resource; used for ownership validation and `claimed(path)` checks during
  prune.
- `Observe(ctx, host, resources) -> map[ID]any`: batched observation across all
  desired and previously owned resources of this namespace.
- `Diff(desired, observed, prev) -> (op, reasons)`: pure diff.
- `PrunePolicy(prev, desired) -> Prune | Warn(message) | Keep`: lets
  data-bearing resources (such as databases) emit a warning instead of deleting
  data.
- `Apply(ctx, host, action) -> error`
- `Prune(ctx, host, resource, desired, claimedFn) -> error`: receives `desired`
  so providers managing remote services can resolve live credentials; MUST NOT
  delete any path for which `claimedFn(path)` returns `true`.

Extension resources MUST list all secret fields in `resource.sensitive` (JSON
Pointers) so Layer 0 redaction and digest calculation work identically across
implementations without loading provider code.

---

## 10. Host State, Generations, and Locks

All host paths are parameterized by a namespace `<ns>` (`^[a-z][a-z0-9_-]*$`):

| Path | Mode | Purpose |
|---|---|---|
| `/var/lib/<ns>/` | `0711` | State root (traversable so unprivileged users can open named secondary locks by exact path, without listing directory contents) |
| `/var/lib/<ns>/current.json` | `0600` | Latest recorded generation (redacted) |
| `/var/lib/<ns>/generations/NNNNNN.json` | `0600` | Zero-padded 6-digit generation archive |
| `/var/lib/<ns>/locks/apply.lock` | `0600` | Root exclusive convergence lock |
| `/var/lib/<ns>/locks/<name>.lock` | `0644` | Named secondary lock (for example `release.lock`) |
| `/usr/local/lib/<ns>/agent-<hash>` | `0755` | Content-addressed root agent binary |

### 10.1 Generation JSON format
```json
{
  "number": 12,
  "time": "2026-12-04T18:21:35Z",
  "failed": false,
  "manifest": { ... },
  "pending": []
}
```
All resources stored in `manifest` and `pending` MUST be redacted.

### 10.2 Locking rules
Locks use non-blocking `flock(LOCK_EX | LOCK_NB)`:
- Root `apply` acquires `apply.lock` and every registered secondary lock marked
  mutually exclusive with `apply`, in sorted name order to prevent deadlock.
- Host-wide disruptive root modes (such as `host/reboot`) use `LockAll`,
  acquiring `apply.lock` and every registered secondary lock in sorted name
  order.
- An unprivileged extension mode opens its secondary lock read-only and takes
  `flock(LOCK_EX | LOCK_NB)`.
- `status` probes `apply.lock` non-blockingly and releases it immediately. If
  held, `status` reports host health and sets `busy` without waiting.

---

## 11. Stateless Agent Wire Protocol

The agent is a static executable invoked with no resident daemon. The client
opens a stdio pipe (over SSH or local exec), sends one newline-terminated
JSON request on `stdin`, and reads NDJSON messages on `stdout`.

### 11.1 Request envelope
```json
{
  "protocol": 1,
  "mode": "apply",
  "manifest": { ... },
  "expect": "a1b2c3d4e5f60708",
  "payload": {}
}
```

- `protocol` (int, REQUIRED): Wire protocol version. A mismatch MUST return an
  `error` message with code `protocol_mismatch`.
- `mode` (string, REQUIRED): One of the three core modes (`"plan"`, `"apply"`,
  `"status"`) or an extension mode `"<namespace>/<op>"`.
- `manifest` (Manifest, OPTIONAL): Required for `plan` and `apply`; optional
  for `status`.
- `expect` (string, OPTIONAL): Approved `Plan.Hash()` for `apply`. When
  non-empty and different from the live plan hash, `apply` MUST abort with
  error code `plan_changed` without modifying the host.
- `payload` (object, OPTIONAL): Mode-specific parameters for extension modes
  and status probes.

### 11.2 Response stream (NDJSON)
```json
{"type": "plan",   "plan": { ... }}
{"type": "event",  "event": {"op": "create", "target": "file:/etc/...", "message": "missing"}}
{"type": "result", "result": { ... }}
{"type": "error",  "code": "plan_changed", "error": "...", "hint": "Run plan again before applying."}
```

- Every `plan` sent to the client MUST be redacted.
- Structured error `code` values SHOULD be set on `error` messages so CLIs and
  coding agents can branch without parsing prose:
  - `protocol_mismatch`
  - `os_mismatch`
  - `provider_missing`
  - `mode_unknown`
  - `lock_held`
  - `plan_changed`
  - `check_failed`
  - `invalid_request`
  - `internal`
- `hint` (string, OPTIONAL) provides an actionable recovery step.
- On failure, the agent emits the `error` message and exits non-zero.

### 11.3 Core modes
1. **`plan`**: Validate OS and required providers, observe host state, compute
   plan, and emit the redacted `plan`. Read-only.
2. **`apply`**: Acquire locks, validate OS and required providers, observe host
   state, compute plan, emit the redacted `plan`, verify `expect`, skip
   execution if the plan is empty and the previous generation matches, execute
   `Apply` while streaming `event` messages, and emit `result` (`generation`,
   `changed`, `notified`).
3. **`status`**: Read host health (`os`, `arch`, `uptime`, `addresses`,
   `memory`, `disks`, `failed_units`, `reboot_required`, `upgradable`,
   `applied` generation), emit agent `capabilities` (`protocol`, `spec`,
   `providers`, `modes`), and execute registered Status Probes under
   `extensions: { "<ns>": ... }`. If locks are free and `manifest` is provided,
   also emit the redacted `plan`.

### 11.4 Extension modes
Higher layers register extension modes (`<namespace>/<op>`) on the same agent
binary (for example Layer 1 `host/upgrade` and `host/reboot`, or Layer 2
`release/deploy` and `release/rollback`). Each extension mode declares:
- its mode name (`<namespace>/<op>`);
- its required privilege level (`root` or unprivileged);
- the lock(s) it acquires;
- optional binary framing if it transfers bulk byte streams outside NDJSON (for
  example 4-byte unsigned big-endian length-prefixed chunks after a
  `{"type":"data"}` line, terminated by a zero-length chunk).

---

## 12. Conformance Test Vectors

A conforming `core/v1` implementation MUST pass JSON test vectors covering:
1. **Redaction and hashing:** Input Manifest JSON -> expected redacted Manifest
   JSON, per-resource `Digest()`, and `Manifest.Hash()`.
2. **Validation:** Invalid manifests (duplicate IDs, path collisions, invalid
   modes, invalid phases, missing required providers) -> expected rejection.
3. **Planning:** Pairs of `(manifest.json, observed.json)` -> exact `plan.json`
   (actions, ordering, reasons, warnings) and `plan_hash`.

---

## Appendix A: Performance Optimizations (Non-Normative)

Conforming implementations MAY implement the following optimizations without
changing observable convergence semantics:

- **Deferred daemon starts (`policy-rc.d`):** During phase `packages`, if
  `apt-get install -s` shows no installed package shipping a systemd unit or
  init script is being upgraded or removed, install a temporary
  `/usr/sbin/policy-rc.d` returning exit code `101` and logging blocked starts
  to `/run/<ns>/policy-rc.d.log`. Remove the script immediately after `apt-get`
  and start the logged daemons at the start of phase `services` after config
  files are in place. Remove any stale marker-owned `policy-rc.d` at the start
  of every `apply`.
- **Parallel `.deb` prefetch:** Query `apt-get install -qq --print-uris` (when
  no APT proxy is configured) and download `.deb` files concurrently into
  `/var/cache/apt/archives/` before running `apt-get install`. `apt` verifies
  all cached archives against its signed index.
- **Initial-build `--force-unsafe-io`:** On generation 1 only, pass
  `-o Dpkg::Options::=--force-unsafe-io` to `dpkg` followed by `sync`.
