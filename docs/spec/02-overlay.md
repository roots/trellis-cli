# Layer 1a: Filesystem Overlay and Path-Derived Rules (`overlay/v1`)

Status: Draft (Normative).

## 1. Scope

`overlay/v1` specifies how a directory tree of whole files compiles into
`core/v1` Manifest resources (`file`, `unit`, and `notify` entries) using
deterministic Debian/Ubuntu and `systemd` path rules.

It also defines the Host Builder composition contract so opt-in OS modules
(SSH, firewall, swap, journald, updates, mail) and higher layers (Layer 2 apps,
Layer 3 products) emit resources into a single `core/v1` Manifest without
direct coupling.

`overlay/v1` is independent of YAML syntax and template engines. Any frontend
that resolves files into `(dest, bytes, executable, sensitive)` tuples can
implement it.

---

## 2. Input Overlay Model

### 2.1 Ordered overlay layers
A compiler resolves zero or more file layers in precedence order (lowest to
highest):
1. Base layer: `files/`
2. Role layer (optional, for multi-host environments): `roles/<role>/files/`
3. Environment layer: `env/<env>/files/`
4. Host layer (optional, for multi-host environments): `env/<env>/hosts/<host>/files/`

When a higher-precedence layer provides a file targeting the same destination
path `dest` as a lower layer, the higher layer replaces the lower layer's file.

Within a single layer, two source files resolving to the same `dest` (for
example `foo.conf` and `foo.conf.tmpl`) MUST produce a compilation error.

### 2.2 Resolved file tuple
After any frontend template rendering (see Layer 1b), each overlay entry is a
tuple:
- `dest` (string): Clean absolute target path on the host (leading `/`).
- `bytes` (byte[]): Exact desired file contents.
- `executable` (bool): Whether the source file had any execute permission bit
  set.
- `sensitive` (bool): Whether secret material was interpolated into `bytes`.

### 2.3 Ignored entries
Files and directories whose basename starts with `.` (for example `.DS_Store`,
`.gitkeep`, `.git`) MUST be ignored during overlay collection.

### 2.4 Compilation order and ownership
Overlay files MUST be compiled after built-in modules and higher-layer app
resources have added their resources to the manifest:
- If `dest` is already claimed by another `file`, `download`, or provider
  `OwnedPaths` resource in the manifest, compilation MUST fail with an
  ownership conflict error.
- Files MUST be processed in lexicographical order of `dest` so diagnostics
  are deterministic.

---

## 3. Denied Prefixes

Overlay compilation MUST reject any `dest` under virtual, volatile, or
engine-owned prefixes:
- `/proc/`
- `/sys/`
- `/dev/`
- `/run/`
- `/tmp/`
- `/boot/`
- `/var/lib/<ns>/` (Layer 0 state namespace)
- `/usr/local/lib/<ns>/` (Layer 0 agent directory)

Higher layers (for example Layer 2 app roots such as `/srv/apps/`) MAY register
additional denied prefixes with the overlay compiler.

`dest` MUST equal `clean_posix_path(dest)` and MUST start with `/`.

---

## 4. Extensible Path-Rule Registry

A path rule inspects `(dest, bytes)` and produces a `RuleResult`:
- `phase`: `core/v1` phase (default `"files"`).
- `mode`: explicit 4-digit octal mode string, or empty to derive from
  `executable` and `sensitive`.
- `group`: group name for sensitive files read by a non-root service.
- `notify`: `core/v1` `Notify` entries attached to the `file` resource.
- `validate`: optional staged validation command (`["cmd", ..., "%s"]`).
- `defines_unit`: optional systemd unit name stopped when the file is pruned.
- `emit_unit`: optional `unit` resource to add to the manifest.
- `packages`: optional `package` names to add (deduplicated).
- `skip`: when `true`, omit the file for this target (for example a per-app
  include for an app absent from this environment).

### 4.1 Precedence
Rules are evaluated in registration order. The first match applies:
1. Core OS and `systemd` rules (Section 5).
2. Higher-layer registered rules (for example `nginx`, database servers, or
   language-pack path rules added via `AddPathRule`).
3. Default fallback rule (Section 5.10).

### 4.2 Mode and ownership resolution
Given `RuleResult`:
- If `rule.mode` is set: use `mode = rule.mode`, `owner = "root"`,
  `group = "root"` (or `rule.group` when `sensitive` is `true` and `rule.group`
  is non-empty).
- Otherwise, if `sensitive` is `true`:
  - If `rule.group` is non-empty: `mode = "0640"`, `owner = "root"`,
    `group = rule.group`.
  - Otherwise: `mode = "0600"`, `owner = "root"`, `group = "root"`.
- Otherwise:
  - `mode = "0755"` if `executable` is `true`, else `"0644"`.
  - `owner = "root"`, `group = "root"`.

---

## 5. Normative OS and `systemd` Path-Rule Table

Let `dir` be the parent directory of `dest` with a trailing `/`, and `name` be
the basename of `dest`.

Only stock Debian/Ubuntu and `systemd` paths belong in this table. Optional
services (such as `nginx` or database daemons) register their own rules through
`AddPathRule` when enabled. Scheduled jobs use `systemd` `.timer` units rather
than `/etc/cron.d`.

### 5.1 APT repositories and configuration
Match: `dir` is one of `/etc/apt/keyrings/`, `/usr/share/keyrings/`,
`/etc/apt/trusted.gpg.d/`, `/etc/apt/sources.list.d/`, `/etc/apt/preferences.d/`,
`/etc/apt/apt.conf.d/`.
- `phase`: `"repos"`
- `notify`: `[{ "command": ["apt-get", "update"] }]`

### 5.2 OpenSSH server drop-ins
Match: `dir == "/etc/ssh/sshd_config.d/"`.
- `notify`: `[{ "unit": "ssh.service", "action": "reload", "check": ["sshd", "-t"] }]`

### 5.3 Sudoers drop-ins
Match: `dir == "/etc/sudoers.d/"`.
- Reject if `name` contains `.` or ends with `~`.
- `mode`: `"0440"`
- `validate`: `["visudo", "-cf", "%s"]`

### 5.4 Sysctl drop-ins
Match: `dir == "/etc/sysctl.d/"`.
- `notify`: `[{ "command": ["sysctl", "--system"] }]`

### 5.5 Systemd core daemon drop-ins
Match:
- `dir == "/etc/systemd/journald.conf.d/"` -> `notify`: restart `systemd-journald.service`
- `dir == "/etc/systemd/timesyncd.conf.d/"` -> `notify`: restart `systemd-timesyncd.service`
- `dir == "/etc/systemd/resolved.conf.d/"` -> `notify`: restart `systemd-resolved.service`

### 5.6 Systemd unit drop-ins
Match: `dest` is directly inside `/etc/systemd/system/<unit>.d/`.
- `notify`: `[{ "command": ["systemctl", "daemon-reload"] }]`
- If `<unit>` does not contain `@.` (not a template unit), append
  `{ "unit": "<unit>", "action": "restart" }`.

### 5.7 Systemd unit files
Match: `dir == "/etc/systemd/system/"` and `name` ends with one of
`.service`, `.timer`, `.socket`, `.path`, `.target`, `.mount`, `.slice`.
- `notify`: `[{ "command": ["systemctl", "daemon-reload"] }]`
- If `name` does not contain `@.`:
  - If `name` ends with a restartable suffix (`.service`, `.timer`, `.socket`,
    `.path`):
    - `defines_unit = name`
    - append `{ "unit": name, "action": "restart" }`
  - If `bytes` (decoded as UTF-8 text) matches multiline regex `^\s*\[Install\]\s*$`:
    - `emit_unit`: `{ "unit": name, "enabled": true, "active": true }`
      (omitted if that `unit` resource is already declared in the manifest).

### 5.8 Local executables
Match: `dir` is `/usr/local/bin/` or `/usr/local/sbin/`.
- `mode`: `"0755"`

### 5.9 `EnvironmentFile=` dependency pass
After all overlay files are added, for every `unit` emitted by Section 5.7 (or
by a higher-layer unit rule), scan its unit file text in sorted unit order for
all matches of multiline regex `^\s*EnvironmentFile=-?(/\S+)\s*$`.

For each referenced path `P`, if a resource `file:<P>` exists in the manifest,
append `{ "unit": <unit>, "action": "restart" }` to `file:<P>.notify`
(deduplicated by notify key). Updating a managed environment file then restarts
every consuming unit.

### 5.10 Default rule
Any other permitted path compiles in phase `"files"` with no notifications and
mode/ownership resolved by Section 4.2.

---

## 6. Composable Host Builder Contract

Implementations building hosts on top of `core/v1` SHOULD compose opt-in host
modules through a shared Host Builder that coordinates shared OS files while
preserving single ownership:

| Builder Primitive | Compiled `core/v1` Output |
|---|---|
| `Add(resources...)` | Adds resources to the manifest (enforces unique ID and path) |
| `Pkg(names...)` | Deduplicated `package` resources, version-pinned from lock data |
| `Repo(apt_repo)` | Inlined signing key `file` (verified offline when pinned) and deb822 `.sources` `file` in phase `repos`; records `Origin` for unattended updates |
| `Sysuser(line)` | Merged into `/etc/sysusers.d/<ns>.conf` (phase `identity` -> `systemd-sysusers`) |
| `Tmpfile(line)` | Merged into `/etc/tmpfiles.d/<ns>.conf` (phase `identity` -> `systemd-tmpfiles --create`) |
| `AllowPort(proto, range, sources)` | Merged into `/etc/nftables.conf` (`nft -c -f` reload); optional `sources` restricts access to specific IPs or CIDRs |
| `AllowSudo(user, command)` | Merged into `/etc/sudoers.d/90-<ns>` (`0440`, `visudo -cf %s`) |
| `AddPathRule(rule)` | Extends Section 4 path-rule registry |
| `DenyPrefix(prefix)` | Extends Section 3 denied prefixes |

### Standard opt-in host modules and extension modes
A Layer 1 implementation MAY provide opt-in modules built on the Builder
primitives above:
- `identity`: admin user, SSH `authorized_keys`, `/etc/skel` initialization,
  and sudoers.
- `ssh`: `/etc/ssh/sshd_config.d/10-<ns>.conf`.
- `firewall`: `/etc/nftables.conf` and `nftables.service`, including SSH rate
  limiting.
- `swap`: `/etc/systemd/system/swapfile.swap` and a guarded `exec` creating
  `/swapfile`.
- `journald`: `/etc/systemd/journald.conf.d/50-<ns>.conf`.
- `updates`: `unattended-upgrades` configured with all registered `Repo`
  origins.
- `mail`: `msmtp` SMTP relay.

Layer 1 MAY also register two optional `core/v1` Agent extension modes (both
root, acquiring all exclusive locks):
- `host/upgrade`: runs `apt-get update` and
  `unattended-upgrade --no-minimal-upgrade-steps` (requires the `updates`
  module) and returns `{upgraded, waiting, reboot_required}`.
- `host/reboot`: reads `/proc/sys/kernel/random/boot_id`, schedules
  `systemctl reboot` via `systemd-run --on-active=2`, and returns `{boot_id}`.

---

## 7. Conformance Test Vectors

A conforming `overlay/v1` implementation MUST pass JSON test vectors covering:
1. Layer precedence (higher overlay replacing lower overlay; same-layer
   duplicate rejection).
2. Denied prefix rejection and path-cleaning rejection.
3. Every OS rule in Section 5, including `[Install]` detection, template unit
   `@.` exclusion, sudoers dot rejection, sensitive file `0600` vs `0640` group
   modes, and `EnvironmentFile=` restart wiring.
