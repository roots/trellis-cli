# Reference CLI Profile (`cli/v1`)

Status: Draft (Non-normative).

## 1. Purpose

The normative specifications (`core/v1`, `overlay/v1`, `apps/v1`) define
machine formats and wire protocols, not command-line interfaces. Tools may
expose the core through a CLI, a library, or a control plane.

This document defines a minimal Reference CLI Profile for tools that expose
`core/v1` (and optionally `apps/v1`) directly to humans, CI pipelines, and
coding agents.

Operational and authoring commands outside the core convergence and release
loop (such as `secrets`, `access`, `lock`, `ssh`, `logs`, `exec`, host
upgrades/reboots, local dev VMs, and framework commands) are out of scope for
this profile. Layer 1b tools and Layer 3 products MAY add them as needed.

---

## 2. Core Commands (`core/v1`)

A CLI following this profile provides six convergence commands:

| Command | Network | Mutates Host | Behavior |
|---|---|---|---|
| `check` | No | No | Validate configuration and compile a `core/v1` Manifest offline. |
| `show` | No | No | Compile and print the redacted `core/v1` Manifest (`--json` outputs the raw Manifest IR). |
| `diff` | No | No | Compare two compiled `core/v1` Manifests offline (for example across git refs) using `engine.Compute`. |
| `plan` | Yes | No | Observe live host state and print the exact diff, unit reloads/restarts, warnings, and plan hash. |
| `apply` | Yes | Yes | Show the plan, ask for confirmation, and converge the host under the approved plan hash. |
| `status` | Yes | No | Report host health, agent capabilities, registered status probes, and non-blocking drift status. |

### Key command options
- `plan`:
  - `--diff`: display inline unified diffs for non-sensitive changed text files.
  - `--exit-code`: exit `2` when the plan has pending changes (for CI and drift
    checks).
- `apply`:
  - `--diff`: display inline unified diffs in the pre-approval plan.
  - `--expect <hash>`: refuse to apply unless the live plan hash equals
    `<hash>` (enables two-step review for CI and coding agents).

---

## 3. Optional App Commands (`apps/v1`)

When a CLI implements Layer 2 (`apps/v1`), it adds two commands:

| Command | Mutates Host | Behavior |
|---|---|---|
| `deploy` | Yes | Build an immutable artifact locally or in CI, verify target architecture, upload, and run `release/deploy`. |
| `rollback` | Yes | Switch an app back to its previous release via `release/rollback`. |

---

## 4. Global Flags and Stream Rules

### Global flags
- `--json`: emit one versioned JSON object to `stdout` (`{"version": 1, ...}`).
- `--yes`, `-y`: skip interactive confirmation prompts (required for mutating
  commands when stdin is not a terminal).
- `--verbose`, `-v`: show full details (expand collapsed plan groups, include
  text diffs, stream step details).
- `--no-color`: disable ANSI color sequences. Implementations SHOULD also
  honor `NO_COLOR` and `TERM=dumb`.

### Stream separation
- `stdout` receives command results and `--json` payloads only.
- `stderr` receives progress updates, spinners, prompts, warnings, and errors.
- Subprocess output (such as `apt`, compilers, or build commands) SHOULD be
  captured and summarized rather than passed through raw unless `--verbose` is
  set.

---

## 5. Exit Codes and Errors

### Documented exit codes
| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Failure |
| `2` | Changes pending (`plan --exit-code`) |
| `3` | Confirmation required with no interactive terminal and no `--yes` |

### Error output
Errors report what failed and, when known, an actionable next step (`hint`).
CLIs SHOULD unwrap `core/v1` `WireError` responses (`protocol_mismatch`,
`os_mismatch`, `provider_missing`, `mode_unknown`, `lock_held`, `plan_changed`,
`check_failed`) and display their recovery `hint`.

---

## 6. Confirmation Tiers

Mutating commands use consistent confirmation tiers:
1. **None:** read-only commands (`check`, `show`, `diff`, `plan`, `status`).
2. **Standard (`y/N`):** reversible or planned mutations (`apply`, `deploy`,
   `rollback`). Skipped with `--yes`. Without a terminal and without `--yes`,
   exit `3`.
3. **High-impact (type target name):** optional tier for product-defined
   destructive operations.

---

## 7. CLI vs Agent and Recipe Boundary

To keep the CLI surface small and exact, prefer building a command into the
CLI only when at least one of these holds:
1. It mutates host state through the engine.
2. It runs unattended (renewals, updates, scheduled jobs, backups).
3. Its mechanics are uniform across hosts and users.
4. Subtle mistakes are dangerous (secrets, atomic switches, plan hashes).

Leave one-off, provider-specific, or heuristic work (creating servers, setting
DNS records, adopting existing manually configured hosts, migrating legacy
configs) to operators and coding agents using the closed loop:
`check` -> `plan --diff` -> `apply --expect <hash>` -> `status`.
