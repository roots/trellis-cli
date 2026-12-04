# Trellis

This site's servers, deploys and development environment are managed by
Trellis 2 (trellis-cli 2.x), from the `trellis/` directory. Trellis 2 has
no Ansible. If you know Trellis 1 (`group_vars/`, `wordpress_sites.yml`,
`vault.yml`, `ansible-playbook`, `trellis provision`), none of it applies
here, and old answers about it will mislead you.

## Ask Trellis, don't guess

This file is the same in every Trellis project. What's specific to this
one (its environments, servers, sites and settings, and what's on each
server) comes from the CLI, which every command can give as JSON:

```sh
trellis status --json       # environments, their servers and sites, and what needs attention
trellis show <env>          # everything Trellis puts on that environment's server
trellis docs [topic]        # the docs for the installed version: concepts, customizing, servers
trellis <command> --help
```

Read `trellis docs concepts` before changing anything you don't already
understand.

## The model

- **`trellis/trellis.yml` declares everything:** sites, environments
  (development, staging, production, …) and server settings. Each
  environment inherits the top level and overrides it key by key. It has
  a JSON schema, so `trellis check` and editors catch mistakes.
- **Trellis compiles it into a manifest** on this machine: every package,
  file, user, service, database, certificate and command a server should
  have.
- **Servers converge to the manifest.** An agent Trellis uploads over SSH
  (no daemon) compares the server with the manifest, changes only what
  differs, removes what Trellis put there and no longer declares, and
  records a numbered generation. Applying twice changes nothing the second
  time.
- **Trellis manages only what it owns.** A hand change to a file Trellis
  manages shows up in `trellis plan`, and the next apply reverts it. So
  never fix a server by editing it over SSH: change the project and apply.

## It's systemd

Trellis runs nothing itself. It writes standard config files and systemd
units; the distribution's packages and systemd run everything. What you
know about systemd and Debian/Ubuntu applies directly:

- Users and directories: systemd-sysusers and systemd-tmpfiles.
- nginx, PHP-FPM, MariaDB, fail2ban and nftables: the packages' own units.
  Config changes reload or restart them after a syntax check, and a failed
  check puts the old files back.
- PHP-FPM and WP-Cron run sandboxed (a drop-in on the PHP-FPM unit).
  WP-Cron is a systemd timer per site, not page loads.
- Logs are in the journal, tagged per site; `trellis logs <env>` reads them.
- Updates are unattended-upgrades on apt's timers.
- Your own services, timers and containers are units under
  `trellis/server/files/etc/systemd/system/` (or Podman Quadlet files).

To look at a server: `trellis ssh <env>`, then `systemctl` and
`journalctl` as usual. Look, don't change.

## Changing things

| To change | Edit |
|---|---|
| Settings (PHP, nginx, MariaDB, sites, domains, HTTPS, mail, firewall…) | `trellis/trellis.yml`; its schema documents every key |
| Any other file on servers | `trellis/server/files/<path>`, installed at `/<path>`; the path decides what a change does (`trellis docs customizing`) |
| Extra packages, one-off commands | `server.packages`, `server.commands` in `trellis.yml` |
| A built-in template | `trellis eject <template>` copies it to `trellis/server/ejected/` (prefer a drop-in directory) |
| Secrets | `trellis secrets set <env> <path>`; they're age-encrypted in `trellis/secrets/`. Refer to them as `secret:<path>`; never write their values anywhere else |
| Who can log in, deploy or decrypt | `trellis access add`, `remove` |

Use a tool's own config file for anything `trellis.yml` doesn't set up
itself; don't look for a Trellis option.

Then check your work, in this order:

```sh
trellis check            # valid? (offline, fast)
trellis plan <env>       # exactly what would change; applies nothing
trellis apply <env>      # make the change
trellis status <env>     # did it work?
trellis logs <env>       # why not
```

## Code and content

- **Code goes up.** `trellis deploy <env>` builds the site's branch here,
  uploads it as a new release in `/srv/www/<site>/releases/`, and switches
  `current` to it in one step. `trellis rollback <env>` switches back. A
  deploy never changes a server's configuration.
- **Content comes down.** `trellis pull` copies a site's database from
  production to development. `trellis db export` and `db import` move
  dumps. Uploads aren't copied.
- **Development is a local VM** (`trellis up`), built from the same
  `trellis.yml` and OS as the servers, with the site's code mounted from
  this repository. `trellis wp` runs WP-CLI there; `trellis exec` runs other
  commands.

## Ask first

Ask the person before running anything that changes a server or runs
arbitrary commands on one, for any environment but development, unless
they've told you to go ahead:

- `apply`, `deploy`, `rollback`, `db import`, `pull --to`, `server update`,
  `server reboot`;
- `wp`, `exec`, `ssh` and `db` on any environment but development.

These only read, and are always fine: `status`, `plan`, `check`, `show`,
`logs`, `access list`, `docs`, `--help`.

Without a terminal, a command that needs a confirmation exits 3 instead of
asking; `--yes` confirms. Exit codes: 0 done, 1 failed, 2 changes pending
(`plan --exit-code`), 3 confirmation needed.

## Not Trellis's job

Trellis doesn't create servers, change DNS or make backups. It checks any
server you or the person creates (`trellis docs servers`: Ubuntu 24.04,
26.04 or Debian 13, root SSH by key, 1 GB of memory), and `trellis status`
lists the DNS records to set. Do those with the provider's own tools, and
end by checking with `trellis status`.
