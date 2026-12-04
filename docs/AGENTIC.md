# Trellis and coding agents

Status: direction agreed on 2026-12-04, nothing built yet. Decisions are
marked *decided*; the rest is proposed.

Trellis is built to be driven by coding agents as much as by people. This
page says what Trellis does itself, what it leaves to agents, and what
agents need from it to work safely and check their own work.

## The split

- **People** decide what they want and approve changes to servers.
- **Agents** orchestrate: they connect services, do one-off and
  provider-specific work, debug, and migrate.
- **Trellis** does what has to be exact. It compiles the project, plans
  and applies changes, deploys, and reports what's true.

Trellis builds something in when any of these is true:

1. **It changes a server's state.** Only the engine touches servers.
2. **It has to happen when nobody's there:** certificate renewals,
   updates, cron, backups. Agents only run while someone is working.
3. **It's the same for everyone.** Provider and vendor APIs aren't.
4. **Getting it subtly wrong is dangerous:** secrets, keys, atomic deploys,
   database imports.

Everything else is a recipe: a docs page that an agent or a person
follows, ending in the commands that check the result.

| Trellis | Recipes |
|---|---|
| `check`, `plan`, `apply`, `status`, `logs` | Creating and destroying servers, with any provider (*decided*) |
| `deploy`, `rollback` | DNS and CDN |
| `secrets`, `access`, `ci github` | Moving a site in from another host |
| The development VM | OS upgrades, by replacing the server |
| `pull`, `db export`, `db import` | CI other than GitHub Actions |
| Certificates, updates, `server reboot` | Backups: a recipe now, in Trellis eventually by rule 2 (*decided*) |
| | Preview environments per pull request (*decided*) |
| | Monitoring, syncing uploads |

`ci github` stays in Trellis although it's glue: it makes keys and sets
secrets, which is rule 4.

## Servers

*Decided:* Trellis doesn't create, destroy or open consoles for servers.
A server is anything that meets the contract below, whoever made it: a
person in a provider's dashboard, a provider CLI, an agent, or Terraform.
Trellis checks the contract and says what's missing.

The contract (a docs page, written to work as a checklist or as an
agent's instructions):

- a supported image: Ubuntu 24.04 or 26.04, or Debian 13;
- a minimum size, to be measured;
- root logs in over SSH with a key from `access.admins`;
- ports 22, 80 and 443 open in the provider's firewall, if it has one;
- then `host:` in `trellis.yml`, and `trellis apply <env>`.

`apply` already does the rest on a fresh server: it logs in as root with
the key the provider installed, converges, and installs waiting updates.
`status` already checks whether each domain points at the server.

What's left to build:

- **The first apply on a fresh server explains every way it can fail:**
  an unsupported OS, no root key, too little memory. Each one says what to
  change.
- **`status` prints the DNS records to create** when a domain doesn't
  point at the server yet.
- **`server reboot <env>`,** over SSH: reboot, wait for the server, show its
  status. No provider involved.

## The loop

Agents check their work with the same five commands people use: `check`
(offline, fast), `plan` (exact changes, nothing applied), `apply`,
`status` (did it work) and `logs` (why not).

Already true:

- `--json` on every command, versioned and golden-tested.
- Exit codes: 0 done, 1 failed, 2 changes pending (`plan --exit-code`), 3
  a confirmation was needed but there's no terminal and no `--yes`.
  Nothing waits for input without a terminal.
- Short output by default (grouped plans, folded logs), details with
  `-v`, and the full run log's path on failure. Agents pay for every line
  they read.
- A change made by hand on a server shows up in `plan`, and the next apply
  undoes it.

To build:

1. **Errors as JSON.** With `--json`, a failure prints
   `{"error": {"code", "message", "hint", "fix"}}`, where `code` is stable
   (`no-host`, `host-key-changed`, `lock-outdated`…) and `fix` is a
   command, when one exists, that an agent can run as written.
   `app.Error` already carries the message, hint and exit code.
2. **`apply --plan <hash>`.** It applies only if the plan is still that
   one, and otherwise fails with its own exit code and shows the new plan.
   That's the approval handshake: an agent runs `plan`, a person approves
   the hash, and the agent applies exactly that. `apply` already sends
   the hash to the server.
3. **`status` says when the development VM serves another checkout.** See
   worktrees below.

## Safety

**Permission tiers.** Agent harnesses grant permissions by command prefix,
and the environment is a positional argument, so a command line shows its
tier. AGENTS.md lists them:

| Tier | Commands |
|---|---|
| Read only | `status`, `plan`, `check`, `show`, `logs`, `access list`, `--help` |
| Changes this machine only | `up`, `down`, `secrets`, `access add`/`remove`, `lock` |
| Changes servers: ask first | `apply`, `deploy`, `rollback`, `pull`, `db import`, `server update`, `server reboot` |
| Runs anything: ask first | `wp`, `exec`, `ssh`, `db` on any environment but development |

*Decided:* `new` and `init` write AGENTS.md only, not permission files for
a particular agent.

**Secrets.** Everything an agent reads is sent to a model provider. No
output, JSON or run log may contain a secret's value. Plans, recorded
generations and `show` are redacted today. This becomes a tested
invariant across every command and the run logs.

**Later: a read-only server role,** so an agent can read production's logs
and status without being able to change anything. It needs support on the
server side, beside the admin and deploy roles.

## What agents read

Models were trained on Trellis 1 (Ansible, `group_vars`,
`wordpress_sites.yml`, `trellis provision`) and will confidently do the
old thing. So the installed binary is the source of truth:

- **`trellis docs [topic]`**: the docs pages, embedded in the binary, so
  they always match the installed version. The website serves the same
  pages, plus an `llms.txt`.
- **AGENTS.md** from `new` and `init`. It's short, and holds nothing that
  changes between versions or as the project grows, so it doesn't go
  stale. Environments and sites come from `trellis status`, and
  everything else from `trellis docs`. The project owns the file once it's
  written. A sketch:

  ```markdown
  # Trellis

  This project uses Trellis 2: everything is in trellis.yml, and there's
  no Ansible. group_vars, wordpress_sites.yml and ansible-playbook are
  Trellis 1 and don't apply here.

  Change servers by editing trellis.yml, then:

      trellis check          is the config valid? (offline)
      trellis plan <env>     what would change (applies nothing)
      trellis apply <env>    make the change
      trellis status <env>   did it work?
      trellis logs <env>     why not

  Don't change servers by hand over SSH: the next apply undoes it.

  Ask before running apply, deploy, rollback, pull, db import or server
  update/reboot on any environment but development, and before wp, exec,
  ssh or db outside development.

  `trellis status` lists the environments and sites. `trellis docs` has
  the docs for the installed version, including recipes for what Trellis
  leaves to you, such as creating servers. Every command takes --json.
  ```

- **Recipes,** in the docs: creating a server at Hetzner, DigitalOcean or
  Vultr, DNS at Cloudflare, moving in from another host, replacing a
  server, backups, previews. Each ends with the commands that verify it,
  usually `trellis status` coming back clean.

## Migrations

Trellis 1's upgrades were hard because projects carried copies of roles
and variables that people changed. In 2.x the engine is in the binary, and
servers converge to what it declares, including removing what it no longer
declares. Most changes need no migration at all. What's left:

- changes to `trellis.yml`'s schema (it has `version: 1`);
- changes that need judgment: the site's code, a custom nginx include
  that now conflicts, a PHP version and the plugins that depend on it;
- data and OS upgrades, which are the server-replacement recipe.

Each release that needs one ships a migration, embedded in the binary:

- **Mechanical changes are code.** `trellis migrate` rewrites
  `trellis.yml` through the YAML editor, keeping comments. It's exact and
  tested, and agents shouldn't be left to guess at something code can do
  exactly.
- **Changes that need judgment are a page for agents,**
  `migrations/<id>.md`: what changed, what to look for, what to do, and
  the commands that verify it's done.
- **Whether it applies is code too:** a condition on the project, kept with
  the page (not an expression language). Some migrations can't detect
  when they're finished; those are marked done in `trellis.lock`.

`check` and `status` list pending migrations: "1 migration applies:
php-8.5 → trellis docs migrations/php-8.5". The Ansible to 2.x migration
prompt (phase 7) is the first one.

## Testing with agents

Agent evals join `test/e2e/`. An agent works through tasks against a
fresh VM, and each passes or fails on Trellis's own checks:

- from `trellis new` to a first deploy;
- fixing a broken `trellis.yml` from `check`'s errors;
- applying a migration;
- finding why a site returns 502, from `logs`;
- creating a server from a recipe, with Lima standing in for a provider.

They run before releases, since they cost money per run. A regression in
AGENTS.md, a docs page or an error message shows up as a failed eval.

## Worktrees

*Decided:* nothing specified. The development VM is named after the
project's first site, and `up` in another checkout switches it to that
checkout's directories (one VM is cheaper than one per worktree). People
arrange it however they like. The one gap: the checkout that was switched
away from isn't told, so its agent would test changes the VM isn't
serving. `status` should say so (the loop, item 3).

## Order

1. Phase 6 as above: `server reboot`, the server contract page, and errors
   on a fresh server's first apply.
2. Errors as JSON.
3. `apply --plan`.
4. `trellis docs`, and AGENTS.md from `new` and `init`.
5. The migration format, `trellis migrate`, and pending migrations in
   `check` and `status`.
6. Agent evals in `test/e2e/`.
