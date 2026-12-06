# Layer 1b: Reference Project Profile (`profile/v1`)

Status: Draft (Non-normative / Adaptable Profile).

## 1. Purpose

`core/v1` (Layer 0), `overlay/v1` (Layer 1a), and `apps/v1` (Layer 2) do not
require a specific authoring language or configuration format. Compilers may
read YAML, Cue, Pkl, Nix, TOML, or code.

This document specifies the Reference Project Profile used by the standalone
reference CLI and reusable by Layer 3 products. Layer 3 products MAY customize
top-level schema keys (for example renaming `apps:` to `sites:` or setting a
default app type) while reusing the merge rules, key files, age secrets store,
lockfile, and `overlay/v1` compiler.

---

## 2. Project Directory Layout

```
<project>/
  config.yml                         top-level defaults, apps (optional), environments
  lock.yml                           pinned apt snapshots/packages, tool SHA-256s
  keys/                              public keys per person or CI identity (<name>.pub)
  secrets/                           per-environment secrets (<env>.yml.age, or plaintext in dev)
  files/                             base overlay files (compiled per overlay/v1)
  roles/<role>/files/                role-scoped overlay files (optional, multi-host)
  env/<env>/files/                   per-environment overlay files
  env/<env>/hosts/<host>/files/      per-host overlay files (optional, multi-host)
  ejected/                           explicitly taken-over built-in templates (optional)
  known_hosts                        pinned SSH host keys for strict verification (CI)
```

Layer 3 products MAY customize filenames and subdirectories (for example
`<product>.yml`, `<product>.lock`, `server/files/`).

---

## 3. Configuration Merge Rule

One inheritance rule applies everywhere: an environment inherits the top level
and overrides it key by key:

```
server       -> environments.<env>.server
access       -> environments.<env>.access
apps.<name>  -> environments.<env>.apps.<name>
```

Merge semantics:
- Maps deep-merge recursively.
- Lists replace (they do not concatenate).
- Explicit `null` removes a key. On `environments.<env>.apps.<name>: null`, it
  excludes that app from the environment.
- Strict decoding: unknown keys MUST be rejected with line numbers before
  merging so typos fail offline.
- No control flow in YAML: no conditionals, loops, or expression languages.
  Variation comes only from environment overrides, role/host overlays, and
  templates.

### Reference standalone schema (single-host or small multi-host)

```yaml
version: 1

server:
  os: ubuntu-24.04
  timezone: UTC
  swap: auto                      # "auto", size ("1G"), or false
  auto_updates: all               # "all", "distro", or false
  ssh:
    allow_from: [any]
    rate_limit: true
  firewall:
    allow: []                     # e.g. ["41641/udp"]
  packages: []
  commands:
    - name: font-cache
      run: fc-cache -f
      on: [/usr/local/share/fonts/]
      env: {}

access:
  admins: [file:keys/alice.pub]
  deploy: []
  recipients: []

apps:                             # optional (Layer 2)
  api:
    type: service
    domain: api.example.com
    web:
      run: bin/api                # listens on $PORT
      port: 8080
      strategy: blue-green        # blue-green | reload | restart
      health: /up
    workers:
      jobs:
        run: bin/worker
        role: worker              # optional placement in multi-host envs
    jobs:
      cleanup:
        run: bin/api cleanup
        schedule: "daily"         # systemd OnCalendar=
    database:
      engine: postgres
    env:
      STRIPE_KEY: secret:apps.api.stripe_key
    deploy:
      build: GOOS=linux GOARCH=$TARGET_ARCH go build -o bin/api ./cmd/api
      release: bin/api migrate    # runs once on primary host

environments:
  development: {}

  staging:
    host: 203.0.113.50            # single-host shorthand (all roles)

  production:
    hosts:                        # small multi-host topology
      web-1:  { host: 203.0.113.10, private_ip: 10.0.1.10, roles: [web] }
      web-2:  { host: 203.0.113.11, private_ip: 10.0.1.11, roles: [web] }
      worker: { host: 203.0.113.12, private_ip: 10.0.1.12, roles: [worker] }
      db-1:   { host: 203.0.113.20, private_ip: 10.0.1.20, roles: [db] }
```

Bare infrastructure projects omit `apps:` and use only `server:`, `access:`,
`files/`, and `environments:`.

---

## 4. Access and Key Files

- Each identity is stored in `keys/<name>.pub` containing one or more SSH
  public keys (`ssh-ed25519`, `ssh-rsa`, etc.) and optional `age` public keys
  (`age1...`).
- Roles:
  - `admins`: installed in `/root/.ssh/authorized_keys` and
    `/home/admin/.ssh/authorized_keys` (passwordless sudo), allowed to deploy,
    and included as `age` secret recipients.
  - `deploy` (Layer 2): additional keys (people or CI) installed in the
    unprivileged app user's `authorized_keys`.
  - `recipients`: `age` public keys that decrypt secrets without SSH access.
- `age` keys are excluded from `authorized_keys`. Supported SSH keys
  (`ed25519`, `rsa`) and `age` keys both act as `age` recipients.

---

## 5. Secrets

- Stored per environment in `secrets/<env>.yml.age`, encrypted with `age` to
  the environment's admin keys and recipients.
- Development environment secrets MAY be stored in plaintext
  (`secrets/development.yml`).
- Config values reference secrets with `secret:<dot.path>` (for example
  `secret:apps.api.stripe_key`).
- Secrets are decrypted only locally during compilation and emitted into
  Layer 0 resources marked sensitive (`file.sensitive = true`, `exec.env`, or
  `resource.sensitive` JSON Pointers).
- Compilers MAY generate missing managed secrets (such as database passwords
  or app keys) on first use and persist them before `apply`, refusing in
  non-interactive CI or when a host already has a generation but the local
  secrets file is missing.

---

## 6. Lockfile

Compilation is a pure, offline function of config, lockfile, secrets, and
overlay files. The lockfile pins network- and time-dependent inputs:

```yaml
version: 1
apt_snapshot: 20261120T000000Z    # optional (Ubuntu snapshot archive)
packages:
  nginx: 1.28.0-1~noble
tools:
  caddy:
    version: v2.10.0
    arch:
      amd64: "<sha256>"
      arm64: "<sha256>"
ejected: {}                       # optional upstream template hashes
```

- `packages`: exact APT versions passed to `core/v1` `package` resources.
- `tools`: downloaded binary versions and SHA-256 digests passed to `core/v1`
  `download` resources.
- `ejected`: optional upstream template hashes when template ejection is
  supported.

---

## 7. Templates, Local Development Target, and CLI Conventions

### Overlay templates
In the Go reference profile, overlay files ending in `.tmpl` are rendered with
Go `text/template` and installed without the `.tmpl` suffix.
- Template context exposes `.Env`, `.Host`, `.Server`, `.Hosts`, `.Apps` (and
  `.App` for per-app paths), plus `{{ secret "dot.path" }}`.
- Any template that calls `secret` MUST set `sensitive = true` on the resolved
  `overlay/v1` tuple, so `overlay/v1` assigns mode `0600` (or `0640` with the
  consuming service's group) and marks the `core/v1` `file` sensitive.

Implementations in other languages MAY substitute another template engine as
long as secret tainting produces the same `overlay/v1` tuple.

### Local development target
The reference CLI MAY provide a local development workflow (`up` and `down`)
running a local Linux VM (such as Lima) that converges the same `core/v1`
Manifest:
- Mounts app source directories at `<app_root>/<app>/current`.
- Signs local TLS certificates with a locally trusted development CA.
- Manages local `/etc/hosts` entries and an optional local mail catcher.

### CLI conventions for automation and agents
CLIs implementing this profile SHOULD provide:
- `--json` output on every command;
- documented exit codes: `0` success, `1` failure, `2` changes pending
  (`plan --exit-code`), `3` confirmation required without a terminal or `--yes`;
- structured errors (`message` and `hint`) mapped from `core/v1` wire error
  codes.

---

## 8. Adapting for Layer 3 Products and Language Packs

A Layer 3 product or language pack adapts this profile by:
1. Defining domain-specific config keys and translating them into Layer 1
   Host Builder calls and Layer 2 App definitions.
2. Setting its Layer 0 namespace `<ns>`, Layer 2 `app_root`, and runtime user.
3. Registering product-specific App Types, host modules, `overlay/v1` path
   rules, `core/v1` Providers, or Agent Extension Modes.
4. Keeping the Layer 0 Manifest IR, Layer 1a path-rule semantics, and Layer 2
   Release Protocol unchanged so tooling interoperates across layers.
