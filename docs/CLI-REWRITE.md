# Rewriting trellis-cli

Status: in progress on the `rewrite` branch, which started from an empty
tree. Nothing is kept by default: code from `master` (1.x) or
`converge-engine` (the converge prototype) is copied in only where it fits
this plan, and reshaped as it's copied. This rebuilds trellis-cli around
`trellis.yml` and the converge engine, and removes everything Ansible.

Built so far (phase 0): the engine packages copied in and reshaped
(config, compile on site types, the agent and a generic release, deploy
with explicit commands, a remote session that returns results), and the
CLI kernel with exec, deploy, rollback, plan, apply, server update, check,
show, secrets, lock and eject.

Phase 1 so far: `up` and `down` (macOS; the VM is trellis-<first site>,
with each site's source mounted at /srv/www/<site>/current and .env written
there; a site without vendor/ gets composer install in the VM). Development commands reach that VM without --lima. The development
CA signs the sites' certificates. `wp`, `ssh`, `open` and `db` are built (they reach
the server without the agent, so they start in about 0.1s). `open` takes
the project's own shortcuts from `open:` in trellis.yml, as 1.x's
trellis.cli.yml did; `db --tunnel` forwards a local port to MariaDB's
socket for any SQL app. Development's mail goes to Mailpit: msmtp (the
system's sendmail) hands it over, Mailpit runs as a sandboxed service on
127.0.0.1, and nginx serves it at https://mail.<first site> with a dev CA
certificate. Development no longer inherits server.mail. `logs` reads a
site's errors and events from the journal, where nginx's errors, PHP's
errors and PHP-FPM's messages now go, tagged per site (WP-Cron's units
carry a TRELLIS_SITE field); requests stay in gzipped access logs (the
journal took 44 times the space) and `--access` merges them into the same
timeline by nginx's $msec. Still to come in phase 1: Linux hosts, after
the other phases.

Phase 2 is built: `status`, and `trellis` alone in a project. One agent
request (mode `status`, protocol 2) reports the server and plans the
manifest, without waiting if an apply or a deploy is running. DNS and one
request per site are checked from your machine; requests go to the server
itself, so a site can be checked before DNS points at it. Generations
record when they were applied. About 0.15s against a VM.

Phase 3 is built: `access list`, `add` and `remove`, the YAML editor they
use (`internal/yamledit`), and generated secrets the first time a site
needs them. `new` and `init`, with SSH key detection, were pulled forward.
`trellis new example.com && cd example.com && trellis up` works from
nothing. Environments may now be declared before their servers exist
(`host:` is optional; commands that need the server say it's missing).

Phase 4 is built: `pull`, `db export` and `db import`, with `--undo`. There's
no `sync`, and uploads aren't copied.

Commands people wait for (`up`, `down`, `new`, `init`, `apply`, `deploy`,
`rollback`, `pull`, `db export`, `db import`, `server update`) tell the
terminal what they're doing with the Program Status Protocol (OSC 7501):
working and on what, blocked and what it asks, done or failed and how. Rex
shows it on tabs and in notifications; other terminals ignore it. It goes to
stderr, only at a terminal.

Site types other than WordPress are in STACKS.md. How Trellis works with
coding agents, and what it leaves to them (creating servers among other
things), is in AGENTIC.md.

## Starting assumptions

- **One binary.** It's called `trellis` and embeds `trellis-agent`,
  released as trellis-cli **2.0**. Ansible projects stay on 1.x.
- **The only Ansible-aware code in 2.x is one check.** If there's no
  `trellis.yml` but an Ansible project is found, the CLI points to 1.x and
  to the migration prompt.
- **The CLI design's four open decisions take the proposals:**
  environments as positional arguments, generated secrets are created
  automatically, and `up`/`status` come first. The fourth (what
  `server create` writes) went away with `server create`: servers are
  created outside Trellis (AGENTIC.md).
- **WordPress-first.** Other site types (`static`, `service`, later
  `laravel`; see STACKS.md) can share servers with WordPress sites, but
  they never change WordPress's commands or wording:
  - `new` creates Bedrock sites only;
  - `wp` is the only type-specific command;
  - help and docs speak WordPress ("the database");
  - anything else type-specific is a hook on the site's stack.

The command set from the design, for reference:

```
trellis new | init
trellis up | down | open | wp | db | logs | ssh       [env] [site]
trellis exec <env> [site] -- <command>
trellis pull [from] [site] | db export | db import
trellis deploy | rollback | plan | apply              <env> [site]
trellis status                                        [env]
trellis server update | reboot                        <env>
trellis check | show | secrets | access | ci github | lock | eject
```

Every command that changes something shows a plan, asks, then applies
(`--yes` skips the question). Dangerous actions on anything but
development ask you to type the environment's name. `--json` and
documented exit codes work everywhere. There is no `converge` namespace.

`exec` is new since the design page. It runs a command in a site's current
release, as web, with the site's env file, the way the site's own processes
run. For admins that includes the app sandbox, through `systemd-run`
(proposed; see STACKS.md). It's how other types run migrations or a console
(`trellis exec production -- php artisan migrate`), and WordPress sites can
use it too. `wp` is `exec` with `wp` in front.

## Part 1: The design from scratch

```
cmd/trellis ── cli: parse, resolve env/site, confirm, render
                 │
               ops: use cases (Up, Deploy, Pull…) → typed results
                 │
   ┌─────────────┼───────────────────┬───────────────┬──────────────────┐
 project       remote              devvm           integrations
 find, load,   ssh session,        Lima, hosts,    gh,
 secrets,      agent protocol,     trust, dev CA   SQL apps, browser
 yaml edits    uploads
   │              │
 config, compile, manifest, lock    agent → engine, release (on the server)
 (pure, offline)
```

The engineering rules:

1. **Pure core, side effects at the edges.** Compiling already works this
   way. Use cases get their side effects through one Factory: local
   processes, SSH, GitHub, prompts and the clock. There's no
   global state and no `init()` registration.
2. **Commands stay thin.** A command parses its arguments, calls a use
   case and renders the result. Every use case returns a typed result plus
   next steps, and a renderer prints it for people or as JSON. Tests,
   `--json` and coding agents all go through the same code.
3. **One output model** (built: `internal/ui`, from the output audit).
   - Results go to stdout; progress, steps and prompts go to stderr.
   - Trellis speaks with one voice: Lima, Composer and apt are captured,
     never passed through. A long command is a few steps: on a terminal
     each redraws in place (spinner, what it's doing, time) and ends as one
     line; elsewhere steps print plain lines; in GitHub Actions their
     details go in log groups. Failures show the step's last lines.
   - Changes are shown by what they do: plans group them (packages, files,
     services, databases, HTTPS, commands) and say what restarts.
   - Every command ends the same way: one result line (✓), then next steps
     ("Undo: …"), then, after a failure, the run's log. Long commands keep
     one (the last 20); `--verbose` shows steps' details live.
   - Symbols and colors are fixed (✓ ! ✗ + ~ - ↻ →), with ASCII stand-ins;
     lines fit the terminal (measured in columns: wide characters, emoji).
     It honours `--no-color`, `NO_COLOR` and `TERM=dumb`. Plain output keeps
     the words "Error:" and "warning:", which are easier to look for.
   - Long commands report their status to the terminal (`app.Status`), fed by
     the same steps, prompts and outcomes.
   - `--json` prints one document.
4. **One error model.** A `UserError` carries a message and a fix. The exit
   codes are documented:

   | Code | Meaning |
   |---|---|
   | 0 | Success |
   | 1 | Failure |
   | 2 | Changes pending (`plan --exit-code`) |
   | 3 | Confirmation needed: no terminal and no `--yes` |

5. **One confirmation helper** with three levels: none, y/N, and typing the
   environment's name.
6. **One argument resolver** for `[env] [site] [args]`. Completion uses the
   same resolver, reading `trellis.yml` without any network access.
   - **It knows about site types.** Each command declares which sites it
     applies to:
     - `wp`: WordPress sites;
     - `db` and `pull`: sites with a database;
     - everything else: every site.
   - **A site argument is needed only when more than one site fits.**
     `trellis wp production` in a project with one WordPress site and one
     static site needs no site name.
   - **The errors name the type.** For example: `docs.example.com is a
     static site; wp is for WordPress sites`.
7. **One YAML editor that keeps comments and key order**, built on yaml.v3
   nodes. Every command that writes `trellis.yml` goes through it: `new`,
   `init`, `access`, `ci github` and `migrate`.
8. **Help text is product copy.** Templates match the design, every
   `--help` has a golden test, and the docs pages are generated from the
   same command tree.
9. **Commands ask the stack, they never check for WordPress.** A use case
   asks the site's stack (`internal/stack`, see STACKS.md) through small
   optional interfaces:

   | Interface | Used by |
   |---|---|
   | `DevServer` | `up` |
   | `Importer` | `pull`/`db import`: what a replaced database needs |
   | `LogSources` | `logs` |
   | `Detector` | `init` |
   | `CI` | `ci github`: the build's tools and secrets |

   When a stack doesn't implement one, the command does the generic part
   (for example, `logs` shows nginx) or says why it can't.

**Framework: cobra.** The design needs:

- nested commands;
- global flags anywhere on the line;
- grouped help;
- commands like `wp` and `ssh` that pass arguments through unparsed;
- completion of environment and site names.

hashicorp/cli has no global flags or groups, and its completion library
(posener/complete) is dated. Every command gets rewritten anyway, so
switching costs little now.

**Repository shape:**

```
cmd/trellis/          main: build the Factory, run the root command
cmd/trellis-agent/    unchanged
internal/cli/         root, help templates, resolver, completion, one file per command
internal/ops/         use cases
internal/app/         Factory, IO streams, prompts, confirmation, errors, exit codes
internal/config, compile, manifest, lock, engine, agent, release, state, host,
         templates, project, secrets, deploy, remote   (from converge-engine)
internal/stack/       site type interfaces; php/, wordpress/, static/, service/
internal/stacks/      type name → stack (STACKS.md)
internal/yamledit/
internal/devvm/       lima, hosts, trust, devca
internal/github/      gh wrapper, release downloads
internal/sqlapp/      TablePlus, Sequel Ace
internal/selfupdate/  internal/plugin/
test/e2e/             fresh-VM scripts
```

`internal/` because nothing outside the repository imports this code. The
move also drops "converge" from every name.

## Part 2: What to copy in

The tree starts empty. This is what's worth copying from `converge-engine`
(the engine) or `master` (1.x), adapted as it comes in: no "converge"
naming, site types (STACKS.md), the generic release spec and explicit
deploy commands.

| Source | Lines | Fate |
|---|---|---|
| `pkg/converge/*` | 10.5k | **Copy package by package** into `internal/`, reshaped for stacks |
| `cmd/converge*.go` | 1.4k | **Port** to the new commands: connection setup, the plan/apply flow, secrets |
| `pkg/lima`, `pkg/vm` | | **Adapt** for `up`/`down`. Keep the config template, instance state from `limactl`, port finder, vz/qemu choice, and the hosts file with its sudoers rule. Remove the Ansible inventory and the dependency on the Ansible project model (`trellis.Trellis`) |
| `pkg/trust` | | **Keep** the macOS, Linux and NSS stores and the revocation state. Point it at the dev CA instead of Ansible's paths |
| `pkg/server` | 1.1k | **Delete**, with the DigitalOcean and Hetzner libraries. Servers are created outside Trellis (AGENTIC.md) |
| `pkg/db_opener` | | **Keep** |
| `cmd/key_generate.go` | | **Reuse its logic** for `ci github`: the `gh` checks, deploy key and `gh secret set` |
| `github/`, `update/`, `plugin/`, `app_paths/`, `cli_config/`, `command/`, spinner | 4.8k with the rows above | **Keep**. `command/`'s exec helper and `remote.Exec` become one interface. The plugin finder is ported to cobra |
| `trellis/`, `pkg/ansible`, `pkg/doctor`, `digitalocean/` | 3.2k | **Delete** |
| Other `cmd/*.go` | 7.3k | **Delete**. `logs`, `ssh`, `open`, `db` and `new` are rewritten as small commands, reusing their flows |

About 15k lines carry over: the engine plus the support packages. The new
code is the command layer, the use cases and the features below.

These aren't carried over:

- Ansible's vars model, playbooks, Galaxy, Vault and virtualenv;
- doctor-by-playbook (replaced by `status`);
- wp-cli alias generation (replaced by `trellis wp <env>`);
- `server create` and `server dns`, with their providers (AGENTIC.md);
- `dot_env`, Valet, the droplet commands and the Xdebug tunnel. Xdebug
  could come back later as a development setting.

## Part 3: Phases

Each phase lists what to build, the changes needed on the server side, and
when it counts as done. Phases 1, 2 and 3 can run in parallel once phase 0
is in. So can the new site types (STACKS.md steps 4–6).

### Phase 0: Foundation (large)

- Start from an empty tree (done).
- Bring the engine in from the pure core outward, each package with its
  tests: config, manifest, templates, lock, secrets, then compile built on
  stacks from the start (STACKS.md steps 1–3, WordPress as the only type),
  then the server side (host, engine, agent, release with the generic
  spec), then remote, project and deploy. Converge's golden manifests are
  copied too: the new compiler must reproduce them, apart from reviewed
  changes.
- Build the command layer from Part 1: Factory, output, errors and exit
  codes, the type-aware resolver, confirmation, help templates,
  completion, update notifier and plugins.
- Port today's commands to their new names:
  - `plan` and `apply`: several environments connect in parallel, with one
    plan each and one question;
  - `deploy`, `rollback`, `show`, `check`, `lock`, `eject`, `secrets`,
    `server update`;
  - `--host` and `--lima` become hidden overrides.
- Add `exec`.
- Add the Ansible project check.

*Done when* everything converge does today works under the new names, with
golden help and JSON tests, and the fresh-VM scripts pass.

### Phase 1: Development loop (large)

`up`, `down`, `open`, `wp`, `logs`, `ssh`, `db`.

- `up`:
  - creates or starts the VM with the site mounted;
  - adds hosts entries and trusts the dev CA;
  - applies development, and skips the apply when the plan is empty.
- `wp`, `ssh` and `logs` share the SSH session code with `apply` and pass
  the terminal through. `logs` merges nginx (per site), PHP-FPM and WP-Cron
  with prefixes.
- `db` opens an SSH tunnel to your SQL app; `--shell` gives a mysql prompt
  instead.
- **Server side:**
  - development serves the site from the mount instead of releases;
  - `.env` is written into the mount (Bedrock's `.gitignore` already
    ignores it);
  - Mailpit catches mail;
  - certificates come from the dev CA.
- How development serves a site is the stack's `DevServer`. The items
  above are WordPress's. `static` serves its root from the mount, and
  `service` runs its `run:` from the mount.

*Done when* a teammate clones a project, runs `trellis up`, and gets a
trusted https://example.test where edits show up live.

### Phase 2: Status (medium, built)

`status [env]` runs across environments in parallel, and bare `trellis`
shows it for every environment.

- Locally, it checks DNS, and certificates show as pending rather than
  failed until DNS points at the server.
- **Server side:** a read-only status request reports:
  - releases per site and the last deploy;
  - the last apply;
  - pending updates and whether a reboot is needed;
  - certificate expiry, failed units and disk use.

  Plan and upgrade already observe most of this.

*Done when* one screen answers "is production OK?"

### Phase 3: Project lifecycle (medium)

- **Built:** `yamledit` splices text where yaml.v3 says a value is, so
  comments, blank lines and quotes stay as they were (re-encoding yaml.v3's
  nodes loses blank lines and reformats). Every edit is parsed again and
  compared with the change asked for; what it can't edit correctly (an
  alias, say) is an error to edit by hand.
- **Built early:** `new` downloads Bedrock's latest GitHub release
  (`internal/github`), runs `git init` (unless it's inside a repository
  already) and writes `trellis/`:
  - `trellis.yml` with development, staging and production (no hosts yet);
  - your SSH key (or your GitHub keys) in `keys/<you>.pub`;
  - `trellis.lock` (Composer and wp-cli pinned);
  - every environment's generated secrets.

  `init` writes the same into a Bedrock site the stacks' `Detector`
  recognizes, taking its branch and origin from git. Anything else is
  refused until there's a second site type to ask about.
- **Built early:** SSH key detection (`ssh -G`, `ssh-add -L`, including an
  `IdentityAgent` such as 1Password's). A key only in an agent can't
  decrypt secrets, so `new` and `init` also encrypt to your personal age
  key, creating it the first time; it goes in your key file.
- **Built:** `access add`, `access remove` and `access list`.
  - A person is a key file, `keys/<name>.pub`: their SSH keys, and any age
    key they decrypt with (it's left out of `authorized_keys`).
    `github:<user>` keys are fetched into it, marked with a comment; adding
    them again fetches them again and drops the ones that are gone.
  - Roles are admin, deploy and secrets, everywhere or in the environments
    named. Admins can always deploy: `access.deploy` only adds to them, so
    adding an admin or a CI key is one line in one list.
  - Another key for someone never widens where they have access.
  - Secrets are decrypted before anything is written, and only environments
    whose recipients change are re-encrypted. It asks only when you'd lose
    access to secrets yourself.
  - `trellis.yml` doesn't take `github:<user>`: keys pinned in
    `trellis.lock` would change with `trellis lock --refresh`, which is for
    upgrading tools, and without re-encrypting secrets.
- **Built:** generated secrets. Compiling makes up the ones a site lacks, so
  plan, check and status work; `apply` and `up` keep them in the secrets
  file before the server gets them. Apply refuses in CI (the checkout goes
  away) and when a server has been applied but its secrets file isn't
  there: new ones would replace database passwords.
- Environments are listed in `trellis.yml`'s order.

*Done when* `trellis new` followed by `trellis up` works from nothing, and
adding a teammate is one command.

### Phase 4: Content (built)

`pull`, and `db export` and `db import`. There's no `sync`: code goes up,
content comes down. Pushing a database to a live site destroys the orders
and comments made since, so `pull` refuses production as a target; launching,
restoring and moving a site in are `db import`, which asks you to type the
environment's name.

- **The stream.** `pull` is an export piped to an import through your
  machine (agent modes `export` and `import`, protocol 3): servers need no
  access to each other, and nothing is kept on your machine. The dump is one
  transaction, compressed with zstd, in length-prefixed chunks with an
  explicit end, so a connection that's lost never passes for the end.
- **URLs change in the stream** (`internal/rewrite`), value by value: each
  SQL literal is unescaped, rewritten and escaped again, and PHP's
  serialized data, at any depth, gets its lengths fixed. Only whole hosts in
  URLs change. Data it can't rewrite safely (a class's own serialization) is
  left alone; so is base64. An export's first line says which domain its
  URLs are on, so an import needs no telling; `--from-domain` is for other
  dumps. On 413 MB it takes about 1s, and `wp search-replace` 15.6s.
  go-search-replace wasn't used: it's GPL, with open bugs that corrupt
  serialized data.
- **Multisite.** The network's domains (in its blogs and site tables) change
  too; subdomains move together. Domains trellis.yml doesn't have are left,
  with a warning.
- **All or nothing.** The dump goes into a database of its own
  (`<db>__incoming`), loaded by a user who can reach no other, with the
  client's shell commands off: a dump is SQL, and mustn't touch anything
  else whatever it says. It's checked for completeness and prepared there,
  then every table is swapped with the site's in one `RENAME TABLE` (about
  0.1s). What the site had stays in `<db>__previous`: `--undo` swaps back,
  and again returns. It needs disk for another copy, which is checked, and
  refuses databases with triggers or views, which can't be moved.
- **Preparing the copy.** WordPress's database update runs on it, then the
  site's `pull.after`, with the copy as their database (DB_NAME in the
  environment wins over .env; a check makes sure) and without the object
  cache drop-in (it would mix up the two databases' values). `pull.skip`
  leaves out tables' rows; a pattern that matches no table is an error.
  Nothing is anonymized automatically: what's personal depends on each
  plugin. Both settings are the target environment's, and apply to `pull`
  only.
- **Mail.** `pull` refuses a target with `server.mail`: real customers would
  get the copy's mail (`--allow-mail` for a mail catcher).
- **Interruptions.** Ctrl-C, a lost connection or a failure at any point
  before the swap leaves the site as it was and nothing behind. The swap
  itself isn't interrupted.

Uploads aren't copied, as in 1.x. Left for later if people want it: nginx
falling back to production for missing uploads in development, or copying
the missing ones.

### Phase 5: CI (built)

`trellis ci github <env> [site]` shows what it'll set up, asks, then:

- **The deploy key.** An ed25519 key made in memory. Its public half goes in
  `keys/ci-<env>.pub` with the deploy role in that environment; the private
  half goes only to GitHub. Running it again replaces the key.
- **Host keys.** The server's, read over your own (checked) connection, go
  in `known_hosts` beside trellis.yml. ssh reads that file as a global known
  hosts file, so every connection checks them, and CI trusts no others.
- **The secret.** `TRELLIS_SSH_KEY` in the GitHub environment named after the
  Trellis one, which only the site's branch may deploy to (`--any-branch`
  lifts that). Private repositories on GitHub Free have no environment
  secrets: `--repo-secret` stores `TRELLIS_SSH_KEY_<ENV>` on the repository
  instead, an explicit choice with nothing detected. All through `gh`.
- **The workflow.** `.github/workflows/deploy-<env>.yml` (with the site's
  name when the environment has several), written once and the project's
  own after that. It always runs by hand (`workflow_dispatch`); `--push`
  also deploys every push to the site's branch, and in a terminal it asks.
  One deploy per environment at a time. The stack's `CI` adds the build's
  tools (WordPress: the server's PHP and Composer) and secrets
  (`COMPOSER_AUTH`, empty unless you set it).
- **Next steps:** apply (lets the key in), commit, push.

Trellis reads `TRELLIS_SSH_KEY` itself (into a file only you can read,
removed at exit, with shared connections of its own), so no third-party
action sees the key. A missing `~/.ssh` (a fresh runner) is created, since
ssh's shared connections live there.

Not done: `apply` from CI (root and the secrets), OIDC logins without a
stored key (e.g. opkssh: extra software on every server), a GitHub deploy
key (checkout has the code already).

setup-trellis-cli needs a v2 that installs 2.x without Python or Ansible:
the workflow uses `roots/setup-trellis-cli@v2`.

*Done when* a push deploys from GitHub Actions with a single secret. Tested
against a VM with a fake `gh` (strict host keys, the key from the
environment); a real push waits for setup-trellis-cli v2.

### Phase 6: Servers (built)

Trellis doesn't create servers (AGENTIC.md): `create`, `console` and
`destroy` are gone, and so is `provider:` in `trellis.yml`.

- `server reboot <env>`: the agent (protocol 4) takes the apply, deploy and
  import locks, reports the boot it's leaving and schedules the reboot two
  seconds out; the CLI closes the shared SSH connection, waits for a new
  boot ID and `systemctl is-system-running --wait`, then shows status.
- The server contract is `docs/guide/servers.md`: Ubuntu 24.04, 26.04 or
  Debian 13, at least 1 GB of memory (MemTotal ≥ 900 MiB), root SSH with an
  `access.admins` key, ports 22, 80 and 443.
- The connection probe reads the OS and memory, so the first plan explains
  a mismatched or unsupported OS, too little memory, a refused root login,
  and images that send root to another user (AWS's "Please login as the
  user ubuntu"), which `--user` (no longer hidden) gets past once.
- A Let's Encrypt certificate that fails because its domains don't point
  at the server yet says so: the rest is applied, apply again after DNS.
- `status` lists the DNS records to set, and a site that times out asks
  whether the provider's firewall is open.

Verified on fresh 1 GB VMs from the distributions' cloud images (Ubuntu
24.04, 26.04, Debian 13; root by key, own address): apply, deploy, status
and reboot on each, 360–525 MB in use after a deploy and no OOM kills; the
AWS-style root refusal and `--user`; a refused key. Development VMs on
Debian 13 or Ubuntu 26.04 need Lima 2.x's templates (`up` says so).

*Open:* the first apply exits 1 until DNS points at the server, and asks
Let's Encrypt anyway (each failure counts toward its limits). A check
before certbot could skip issuing and keep the placeholder instead.

### Phase 7: Release

- Docs generated from the command tree.
- The migration prompt for Ansible projects.
- goreleaser, Homebrew and `scripts/get`, which already exist.
- A 1.x maintenance branch.

## Part 4: Engineering practices

- **Tests:**
  - **Unit tests** for the pure packages, which already exist.
  - **Command tests** with a fake Factory, checking stdout, JSON and exit
    codes. They use the fake SSH from the remote tests and a fake `gh`.
  - **Golden tests** for every `--help`.
  - **End-to-end tests:** the fresh-VM scripts become `test/e2e/`, run
    nightly on a Linux runner with KVM across ubuntu-24.04, ubuntu-26.04
    and debian-13. That covers the open CI VM-matrix item.
  - **Agent evals** in the same suite: an agent works through tasks
    against a fresh VM, judged by Trellis's own checks (AGENTIC.md).
- **JSON output is an API.** It has a version field and documentation, is
  golden-tested, and only breaks in major versions.
- **Agent protocol.** Each new server request bumps the protocol (4 since
  `server reboot`), and a version mismatch gives a clear message.
- **Platforms.** macOS and Linux; WSL counts as Linux.

## Decisions needed

1. **Framework:** cobra (recommended) or keep hashicorp/cli.
2. **Release:** 2.0 with 1.x maintained for Ansible projects, and for how
   long.
3. **Development HTTPS (decided, built):** one development CA per machine
   (`~/.config/trellis/ca/`), which the first `up` has the System keychain
   trust. Your machine signs each development site's certificate (820
   days: macOS refuses more than 825 from a CA you trust yourself) and
   keeps it for reuse, so plans stay stable; the VM gets plain files.
4. **Development code (decided):** mount the site as `current`, and the
   first `up` runs `composer install` in the VM, as web, after the apply:
   your machine needs neither PHP nor Composer, and the server's PHP checks
   the platform. People who'd rather run Composer locally still can.
5. **`trellis/known_hosts` in git (decided, built):** host keys aren't
   secret, and committing them gives everyone strict host key checking,
   not only CI.
6. **Servers are created outside Trellis (decided).** Providers, DNS,
   backups (for now) and preview environments are recipes for agents and
   people; Trellis checks the result. See AGENTIC.md.
