# Customizing servers

Trellis configures nginx, PHP, MariaDB and the base system from
`trellis.yml`. Everything else is customized with four primitives, the
same kinds of resources Trellis plans, compares and removes for itself.
There's no task language: you write the files a server should have, in
their own formats.

## The primitives

| Primitive | Where | What happens |
|---|---|---|
| **File** | `trellis/server/files/<path>` → `/<path>` on the server | Installed, compared on every plan, removed when you remove it |
| **Package** | `server.packages` in `trellis.yml` | Installed; removed when you remove it |
| **Service** | a unit file with an `[Install]` section | Enabled and started; restarted when its file changes; stopped and disabled when the file is removed |
| **Command** | `server.commands` in `trellis.yml` | Runs once, again when it or a file it watches changes; never undone |

Two ways to vary them:

- **Per environment:** `server/env/<env>/files/<path>` is installed only on
  that environment's server, in place of `server/files/<path>`.
- **Templates:** a file ending in `.tmpl` is rendered (Go templates)
  without the suffix. It sees `.Env`, `.Host`, `.Server` (the server
  settings), `.Sites`, `.Site` (for files in
  `/etc/nginx/includes.d/<site>/`) and `{{ secret "path" }}`. A file that
  uses a secret is sensitive: mode 0600 (0640 with the group of the service
  that reads it), and its content stays out of plans and history.

## Rules

1. **Whole files, one owner per path.** Trellis never edits lines in a
   file. If the distribution owns a file, use its `.d` directory. If
   Trellis owns it, use a drop-in directory, or `trellis eject <template>`
   to take it over (an explicit, tracked takeover: you stop getting
   Trellis's fixes to it).
2. **Effects come from paths.** What a file does when it changes (reload
   nginx, restart a unit, run `apt-get update`) comes from where it goes:
   see the table below. There's no ordering to write; commands run last.
3. **No logic in config.** No conditions or loops: environment overlays and
   templates are the only variations.
4. **Use the tool's own config.** `trellis.yml` has options only for what
   Trellis itself sets up and many sites tune (PHP, nginx, MariaDB). For
   anything else, write the tool's own file; don't look for a Trellis
   option.
5. **Trellis touches only what it owns.** Files it doesn't manage are left
   alone, so other tools and hand changes to them coexist with Trellis.

## What a path does

The first match applies. Other paths are installed with no effect (mode
0755 if the project file is executable, otherwise 0644), and a command can
watch them.

| Path | When | On change |
|---|---|---|
| `/etc/apt/{keyrings,sources.list.d,preferences.d,apt.conf.d,trusted.gpg.d}/*`, `/usr/share/keyrings/*` | before packages | `apt-get update` |
| `/etc/nginx/**` | files | `nginx -t`, then reload |
| `/etc/nginx/includes.d/<site>/*` | files | as above; skipped on servers without that site |
| `/etc/php/<version>/{fpm,mods-available}/**` | files | `php-fpm -t`, then reload (the version must be the server's) |
| `/etc/mysql/**` | files | restart MariaDB, if it runs on the server |
| `/etc/ssh/sshd_config.d/*` | files | `sshd -t`, then reload |
| `/etc/sudoers.d/*` | files | mode 0440, checked with `visudo -c` first; no dots in names |
| `/etc/cron.d/*` | files | none (cron reads it); no dots in names |
| `/etc/sysctl.d/*` | files | `sysctl --system` |
| `/etc/systemd/{journald,timesyncd,resolved}.conf.d/*` | files | restart that daemon |
| `/etc/systemd/system/<unit>.d/*` | files | `daemon-reload`, restart the unit |
| `/etc/systemd/system/<unit>` | files | `daemon-reload`, and restart if it's running. With `[Install]`, enabled and started. Removing the file stops it |
| `/etc/containers/systemd/<name>.{container,volume,network,…}` | files | installs Podman, `daemon-reload`; a `.container` restarts, and with `[Install]` starts |
| `/etc/fail2ban/**` | files | check, then restart fail2ban |
| `/usr/local/{bin,sbin}/*` | files | mode 0755 |

When a check fails (`nginx -t`), the files that changed are put back, so
a typo never takes a service down. A started unit also restarts when a file
it reads with `EnvironmentFile=` changes, if Trellis manages that file.

Not allowed: `/proc`, `/sys`, `/dev`, `/run`, `/tmp`, `/boot`, `/srv/www`
(deploys own it) and Trellis's own state. A path Trellis already manages is
refused, with the drop-in directory or template to use instead
(`trellis eject --list`).

## Commands

```yaml
server:              # or an environment's server:
  commands:
    - run: fc-cache -f
      on: [/usr/local/share/fonts/]
    - name: tailscale-up
      run: tailscale up --auth-key="$TS_AUTHKEY"
      env: { TS_AUTHKEY: secret:tailscale_authkey }
```

- `run` runs with `/bin/sh -c`, as root, after everything else.
- It runs once, then again when `run` or `env` changes, or when a file
  under one of its `on:` paths changes. `on:` paths must be files Trellis
  manages (yours or its own), so they're in place before the command runs.
- `env` values may be `secret:<path>`, kept out of plans and history.
- A failure is reported, and the command runs again on the next apply.
  Removing a command stops tracking it; nothing is undone.

Prefer a file whenever there is one: a command can't be planned, compared
or removed.

## Checking a customization

`trellis show <env>` lists every file with what it does; `trellis plan
<env>` shows what applying would change, including which units restart.
On the server, a unit you added is an ordinary one: `systemctl status`,
`systemctl cat` and `journalctl -u` show it.
