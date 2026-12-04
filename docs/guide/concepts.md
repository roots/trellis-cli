# How Trellis works

Trellis runs WordPress sites on servers you own, from one file:
`trellis.yml`. You describe the sites and servers; Trellis makes each
server match, and keeps it that way. This page is the mental model: what
Trellis does, where things are, and why it works the way it does.

## One file, compiled

A project is the `trellis/` directory in the site's repository:

```
trellis/
  trellis.yml      sites, environments and server settings
  trellis.lock     pinned versions of the tools servers get (Composer, wp-cli)
  keys/            people's public keys: who can log in, deploy, decrypt
  secrets/         each environment's secrets, encrypted with age
  server/files/    files of your own, installed on servers (see customizing)
  known_hosts      servers' host keys, for strict checking (CI)
```

`trellis.yml` has a JSON schema, so editors complete and check it, and
`trellis check` validates it offline. Each environment (development,
staging, production, or any you name) inherits the top level and overrides
it key by key.

On your machine, Trellis compiles the project for an environment into a
**manifest**: the complete list of what its server should have. Every
package, file, user, service, database, certificate and command, with
secrets filled in. `trellis show <env>` prints it (secrets hidden).
Compiling never touches the network, and the same inputs always give the
same manifest.

## Converge, don't script

There's no playbook and no list of steps to run. Trellis connects over
SSH, uploads its agent (one static binary, content-addressed in
`/usr/local/lib/trellis/`; no daemon, nothing runs between commands), and
sends it the manifest. The agent:

1. **observes** the server: what's installed, what each file contains,
   what's enabled and running;
2. **plans** the difference: only what doesn't match the manifest, plus
   removing what Trellis put there before and no longer declares;
3. **applies** that plan, only if it's the one you approved (`trellis apply`
   shows it and asks), reloading or restarting only what a change affects;
4. **records** the result as a numbered generation in
   `/var/lib/trellis/generations/`.

So applying twice changes nothing the second time, and `trellis plan` is
always exact: it's what apply would do, computed against the real server.

Trellis manages only what it owns. A file Trellis manages that someone
changed by hand shows up in `plan`, and the next apply puts it back. Files
it doesn't manage are left alone.

## It's systemd

Trellis doesn't run anything itself. It writes ordinary configuration
files and systemd units, and the distribution's packages and systemd do
the running. If you know systemd, you know how a Trellis server works,
and the standard tools are how you look at one (`trellis ssh <env>`, then
`systemctl` and `journalctl`).

| What | How |
|---|---|
| Users (`admin`, `web`) | systemd-sysusers: `/etc/sysusers.d/trellis.conf` |
| Directories (`/srv/www/<site>/…`) | systemd-tmpfiles: `/etc/tmpfiles.d/trellis.conf` |
| nginx, PHP-FPM, MariaDB, fail2ban, nftables | the packages' own units; Trellis writes their config, enables and starts them, and reloads or restarts them when their config changes, after a syntax check (`nginx -t`, `php-fpm -t`, `sshd -t`). A failed check puts the old files back |
| PHP's sandbox | a drop-in, `php<version>-fpm.service.d/50-trellis-sandbox.conf`: PHP can't read home directories (SSH keys, the agent), write system directories, or gain privileges |
| WP-Cron | a timer per site, `wp-cron-<site>.timer`, every 5 minutes, in the same sandbox. Page loads don't run cron (`DISABLE_WP_CRON`) |
| Logs | the journal: nginx's and PHP's errors, PHP-FPM, and WP-Cron, tagged per site. `trellis logs` reads them. Requests go to gzipped access logs in `/srv/www/<site>/logs/` |
| Swap | a swap unit, `swapfile.swap` |
| Updates | unattended-upgrades, on apt's own timers (around 6:00 server time) |
| Reboots | `trellis server reboot` schedules one with `systemd-run` |
| Your own services and jobs | units you add under `server/files/etc/systemd/system/` (see customizing) |

Some commands to start with on a server:

```sh
systemctl status nginx php8.4-fpm mariadb   # is it running, and its latest log lines
systemctl cat php8.4-fpm                    # the unit, with Trellis's drop-ins
systemctl list-timers 'wp-cron-*'           # when WP-Cron last ran, and next
journalctl -u php8.4-fpm --since -1h        # a unit's log
systemd-analyze security php8.4-fpm         # what the sandbox allows
```

## People and access

`access:` in `trellis.yml` lists people by their key files in `keys/`:

- **admins** log in as `root` and as `admin` (passwordless sudo), apply,
  and decrypt secrets;
- **deploy** keys (people or CI) log in as `web` and can only deploy and
  roll back;
- **recipients** are age keys that only decrypt secrets.

`trellis access add`, `list` and `remove` change it. Servers get exactly
these keys in each user's `authorized_keys` on the next apply.

## Secrets

Each environment's secrets (database passwords, WordPress salts, API
keys) are in `secrets/<env>.yml.age`, encrypted with age to the admins'
SSH keys and the recipients. `trellis.yml` refers to them as
`secret:<path>`. They're decrypted on your machine only when compiling,
and servers get them only inside the files that use them (the site's
`.env`). Plans, `show` and the server's history never contain them.
Development's secrets aren't sensitive, so they're plain text.

## Sites and releases

Each site lives in `/srv/www/<site>/` and runs as `web`:

```
/srv/www/example.com/
  releases/20261204182135-d548e11/   one directory per deploy
  current -> releases/…              what's served
  shared/                            kept across releases: .env, uploads
  logs/                              access and error logs
```

`trellis deploy <env>` builds the site's branch on your machine (or in CI):
`composer install`, and the build commands you configure. It uploads the
result, and the agent unpacks it into a new release, links `shared/`, runs
the release steps (database updates), switches `current` in one step, and
reloads PHP-FPM. `trellis rollback <env>` switches back. A deploy never
changes the server's configuration: that's apply's job.

Code goes up; content comes down. `trellis pull` copies a site's database
from production to development (or to staging: `--to`), never into
production. `trellis db export` and `db import` move dumps, and importing
into production asks you to type its name. Each replaces a database all at
once and keeps the one it replaced (`--undo`). Uploads aren't copied.

## Development

`trellis up` runs development on a VM (Lima) built from the same
`trellis.yml` and the same OS as the servers. The site's code is mounted
from your machine as `/srv/www/<site>/current`, so you edit it locally.
Its HTTPS certificates come from a development CA your machine trusts, and
its mail goes to Mailpit instead of anyone's inbox. `trellis wp` runs
WP-CLI there; `trellis exec` runs any command in the site's directory, as
`web`.

## What Trellis leaves to you

Trellis manages what's on a server, not the world around it. It doesn't
create servers (any Ubuntu 24.04, 26.04 or Debian 13 server with root SSH
works: see servers), point DNS at them (`status` lists the records), or
back them up. Those are tasks for you or an agent, with your provider's
tools.

## Checking your work

Every change follows the same loop, and each step is safe to repeat:

```sh
trellis check            # the project is valid (offline, fast)
trellis plan <env>       # exactly what would change; nothing is applied
trellis apply <env>      # make the change
trellis status <env>     # did it work: sites, certificates, services, updates, disk
trellis logs <env>       # why not
```

Every command takes `--json`. Exit codes: 0 done, 1 failed, 2 changes are
pending (`plan --exit-code`), 3 a confirmation was needed but there's no
terminal (`--yes` gives it).
