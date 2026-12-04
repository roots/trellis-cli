# Site types

Status: steps 1–3 are built on the `rewrite` branch, with WordPress as the
only type; `static`, `service` and `laravel` are next. The CLI side is in
CLI-REWRITE.md.

Trellis stays WordPress hosting. Site types let the same servers also run a
WordPress shop's other apps: a docs site, a small API, a Laravel app.
WordPress is the default, and nothing about a WordPress project changes.

## Decided

- **`type:` on a site picks its stack.** Omitted means `wordpress`.
- **Type-specific settings stay flat on the site** and are validated per
  type.
- **Types:**
  - `wordpress`, `static` and `service` first, then `laravel`.
  - A container type (Podman Quadlet) waits until someone asks.
- **The user brings the build toolchain** (rustup, Go, npm), locally or in
  CI.
- **The user brings the server runtime:** `packages:`, apt repository
  files, or bundled in the release.
- **Apps with native dependencies build in CI.** Converge only checks the
  result: a deploy refuses executables built for another OS or
  architecture.
- **The CLI stays WordPress-first.** `wp` is the only type-specific
  command, `exec` covers the other types, and the wording stays
  WordPress's (see CLI-REWRITE.md).
- **Deploy commands are explicit, per site:** `deploy.build`,
  `deploy.release`, `deploy.after` and `deploy.done`. Each is a one-line
  command, or `file:<path>` to a script in the Trellis project. Nothing
  runs just because a file exists in `deploy-hooks/`.
- **A service's `port:` is required.**

```yaml
sites:
  example.com:                 # type: wordpress
    domain: example.com
    multisite: subdomains

  docs.example.com:
    type: static
    domain: docs.example.com
    root: dist
    deploy:
      build: npm ci && npm run build

  api.example.com:
    type: service
    domain: api.example.com
    run: bin/api               # listens on $PORT
    port: 8080
    health: /up
    db: true
    env:
      STRIPE_KEY: secret:sites.api.example.com.stripe_key
    deploy:
      build: GOOS=linux GOARCH=$TRELLIS_TARGET_ARCH go build -o bin/api ./cmd/api
      release: bin/api migrate
```

## What's coupled to WordPress today

These parts don't know about WordPress:

- the manifest, engine and agent;
- secrets and access;
- the server basics: users, SSH, firewall, swap, mail, updates,
  `server/files` and commands.

Roughly 650 lines of Go and 248 of the 543 template lines do:

| Where | Coupling |
|---|---|
| `config.Site` | `multisite`, `xmlrpc`, `cache`, `object_cache`, `php`, `db`, `deploy.update_db`. `writable` defaults to `web/app/uploads`. `server.php`, `server.mariadb`, `server.fail2ban.wp_login` |
| `compile/web.go` | Always installs nginx, Sury PHP and PHP-FPM. Adds a pool, nginx file, `.env` and WP-Cron timer per site. Downloads wp-cli and Composer. Adds Redis or Memcached with their PHP extensions |
| `compile/db.go` | A MariaDB database and user for every site |
| `compile/base.go` | web's sudo rule reloads PHP-FPM. The WordPress fail2ban jails |
| `secrets` | `secrets init` generates `db_password` and the WordPress salts for every site |
| `release` | `Spec.PHPUnit`, `Multisite`, `UpdateDB`. Steps for Composer's platform check, `wp core update-db`, the theme-roots transient and the PHP-FPM reload. Rollback reloads PHP-FPM |
| `deploy` | Requires `composer.json`, runs `composer install`, warns without `composer.lock` |
| Templates | `nginx/site.conf` (Bedrock rewrites, multisite, cache-skip cookies, xmlrpc), `php/*`, `systemd/wp-cron.*`, `systemd/php-sandbox.conf`, `fail2ban/wordpress-*`, `wordpress/env` |
| Manifest | `database` and `database_user` run MariaDB SQL. That's fine: every type with a database uses MariaDB for now |

## The contract

Converge needs to know seven things about any site:

1. **Code:** what a build needs (files, a default command).
2. **Runtime:** the packages and tools the server needs.
3. **Serving:** what nginx does after the edge: FastCGI to a PHP pool, a
   static root, or a proxy to a port.
4. **Processes:** scheduled jobs and long-running units, in the app
   sandbox.
5. **State:** a database, writable shared paths, caches.
6. **Configuration:** the env file and the secrets generated for it.
7. **Lifecycle:** commands before and after the switch, units to reload or
   restart, a health check.

A stack answers these for one type. The core does everything else,
including the pieces several stacks share.

## Code layout

```
internal/config/           Site.Type and the list of types (with static: which settings each owns)
internal/compile/          the core: server basics, the nginx edge, certificates,
                           databases, env files, the app sandbox, web's sudo rule;
                           implements stack.Builder
internal/stack/            the interfaces
internal/stack/php/        shared by wordpress and laravel: Sury, PHP-FPM, ini,
                           pools, Composer, object caches, the platform check
internal/stack/wordpress/
internal/stack/static/
internal/stack/service/
internal/stack/laravel/    later
internal/stacks/           type name → Stack: an explicit map, no init() registration
internal/release/          generic deploy steps (runs in the agent)
internal/deploy/           builds; asks the stack what a build needs
```

Imports go one way:

- `compile`, `deploy` and the CLI import `stacks`.
- Each stack imports `stack`, `config`, `manifest` and `templates`, never
  `compile`.
- `config` owns the shape of trellis.yml: the types' names and (with
  `static`) which settings each type owns, as data the schema also uses.
  Stacks own behaviour, so config never imports a stack.
- Templates stay in one `templates` package so `eject` keeps one namespace.

```go
package stack

// Stack is one site type. Its methods are pure: no network, no clock,
// no host.
type Stack interface {
	// Server adds what the server needs once for this type's sites
	// (never empty): PHP-FPM, wp-cli, fail2ban jails.
	Server(b Builder, sites []config.Site)
	// Site adds one site's resources: its nginx file, pool or unit,
	// timers, env file.
	Site(b Builder, s config.Site)
	// Secrets are generated the first time a site needs them.
	Secrets(s config.Site) []secrets.Generated
	// Build is what a deploy needs locally.
	Build(s config.Site) Build
	// Release is a deploy's part on the server around the switch.
	Release(e *config.Environment, s config.Site) Release
}

type Build struct {
	Requires, Recommends []Requirement // files (composer.json; composer.lock)
	Command              []string      // runs before deploy.build; nil for none
}

type Release struct {
	Shared []release.Link    // linked into every release (.env)
	Before []release.Command // in the new release, before the switch (the platform check)
	Upkeep []release.Command // right after the switch (wp core update-db)
	Units  []release.Unit    // reloaded or restarted next (PHP-FPM)
}

// Builder is what compile lends a stack.
type Builder interface {
	Env() *config.Environment
	Add(rs ...manifest.Resource)
	Pkg(names ...string)
	Repo(r AptRepo)
	Tool(name, defaultVersion string) Tool // pinned in trellis.lock
	Render(template string, data any) string
	Secret(value, where string) string // resolves secret: references
	Required(path ...string) string    // a generated secret
	WebSudo(commands ...string)        // what web may run as root (deploys)
	Errorf(format string, args ...any)
	Warnf(format string, args ...any)
}
```

The pieces several stacks will share (the nginx edge, env files in
systemd's format, the app sandbox) join the Builder with `static` and
`service`.


The CLI's hooks are optional interfaces, so a stack implements only what
applies to it:

```go
type DevServer interface{ Dev(s config.Site) Dev }                // how `up` serves the mount
type Importer interface{ Import(s config.Site) Import }             // pull, db import
type LogSources interface{ Logs(s config.Site) []LogSource }       // beyond nginx
type Detector interface{ Detect(fsys fs.FS) bool }                  // init
type CI interface{ CI(e *config.Environment, s config.Site) CISetup } // ci github: tools and secrets for the build
```

## Core changes

### Config

- **`Site.Type`** defaults to `wordpress`. An unknown type is an error
  that lists the known ones.
- **Defaults and validation per type** come from config's table of types.
  The default `writable: [web/app/uploads]` becomes WordPress's.
- **Every type-specific setting has owners,** listed in one table that
  both validation and the schema use. A setting on a type that doesn't own
  it is an error:
  `sites.docs.example.com: multisite applies only to WordPress sites (this site is type: static)`.
- **PHP settings belong to both PHP types.** `php`, `cache` and
  `object_cache` are owned by `wordpress` and `laravel`.
- **Server-level settings apply only when a site uses them.** That covers
  `server.php`, `server.mariadb` and `server.fail2ban.wp_login`. Setting
  one when no site uses it is a warning.
- **The schema** gets `if`/`then` on `type`, generated from the same table.

### Compile

```
base()                        users, SSH, firewall, swap, mail, journald (unchanged)
for each type in use          stack.Server(b, its sites)
for each site                 certificate and log directory (core), then stack.Site(b, s)
databases()                   only for sites that have one
autoUpdates(), serverFiles(), commands()   (unchanged)
```

- The core installs nginx whenever there's a site, which means always.
- PHP is installed only by `stack/php`, MariaDB only when a site has a
  database, and the WordPress fail2ban jails only by `stack/wordpress`.
- `Finalize` sorts resources, so moving code between packages doesn't
  change the manifest. The golden manifests prove it.

### nginx: edge and app block

Today `nginx/site.conf` is one template. It splits into:

- `nginx/site.conf` (the core): `server_name` and redirects, HTTP to
  HTTPS, ACME, TLS, HSTS, logs, `includes.d/<site>/`, then the app block.
- `wordpress/nginx.conf`: `root …/web`, Bedrock rewrites, multisite, the
  deny rules, xmlrpc, FastCGI and its cache.
- `static/nginx.conf`: `root …/<root>` and
  `try_files $uri $uri/ $uri.html =404`.
- `service/nginx.conf`: `proxy_pass` to the site's port, with forwarded
  headers and WebSocket upgrades.

Each site still gets one rendered file, so servers keep their layout and
WordPress's output stays byte-identical.

### App sandbox

`systemd/php-sandbox.conf` becomes `systemd/app-sandbox.conf` and applies
to everything that runs site code:

- PHP-FPM and WP-Cron;
- service units;
- Laravel's scheduler and workers.

### web's sudo rule

Today the rule names PHP-FPM directly. Instead, it's built from
`AllowUnit` calls: one line listing exactly the units deploys may reload or
restart. `stack/php` keeps the `service php<v>-fpm reload` form that
existing deploy hooks use.

### Release (built)

`release.Spec` replaces `PHPUnit`, `Multisite` and `UpdateDB` with the
stack's `Before`, `After`, `Units` and `Health`:

```
create, unpack, link shared paths
Before commands        (php: the platform check)
deploy.release
switch current
After commands         (wordpress: wp core update-db, the theme-roots transient)
Units                  (php: reload PHP-FPM; service: restart its unit)
Health                 (on failure: switch back, run Units again, fail the deploy)
deploy.after, prune
```

- **WordPress's steps come out in today's order.** The database update
  runs before the reload, while the old code still serves from PHP's
  cache.
- **Rollbacks** send `Units` instead of the PHP unit.
- **The agent stays generic.** It runs argument lists as web, and sudo
  allows only the units `apply` put in web's rule, so a deploy key can't
  widen that.

### Deploy build

- **The stack says what a build needs.** `Requires` (WordPress:
  `composer.json`), `Recommends` (`composer.lock`) and `Command`
  (`composer install …`). `static` and `service` have no command, so
  their `deploy.build` is the build.
- **Per-site deploy commands.** Each hook has a key on the site:

  | Key | Runs | Where | As |
  |---|---|---|---|
  | `deploy.build` | After the stack's command | Locally or in CI, in the build directory (the exact commit) | You |
  | `deploy.release` | Before the switch; a failure aborts the deploy | On the server, in the new release | web, with the site's env file |
  | `deploy.after` | After the switch | On the server, in `current` | web, with the site's env file |
  | `deploy.done` | After the server has switched | Locally or in CI, in the project | You |

  ```yaml
  sites:
    example.com:
      deploy:
        build: file:deploy-hooks/build.sh       # a script in trellis/, run locally
        release: file:deploy-hooks/release.sh   # sent to the server and run there
    api.example.com:
      type: service
      deploy:
        build: go build -o bin/api ./cmd/api    # a command, in the build directory
        release: bin/api migrate                # a command, in the new release
  ```

  - **A plain value is a one-line command,** run with `sh -ec` where that
    step runs. A multi-line value is an error that suggests `file:`. A
    script in the site's own repository needs nothing special:
    `release: bin/release.sh` is a command.
  - **`file:<path>` is a script in the Trellis project,** relative to
    `trellis.yml`, like `file:` for access keys and certificates. `build`
    and `done` run the file locally. For `release` and `after`, the CLI
    reads it and sends its contents, because `trellis/` isn't in releases.
    Scripts run with their shebang, so bash works.
  - **Only what's listed runs.** No step is discovered from
    `deploy-hooks/`, so `trellis show` can list every command a deploy
    runs. Ansible Trellis did the same: `deploy_build_before` and the
    other hooks were lists of files in the deploy role's defaults.
  - **Sharing a script** across sites means each site names it.
  - **`trellis new` writes the lines** for the hooks it creates, for
    example `build: file:deploy-hooks/build.sh` for a theme build.
  - **Release and after commands load the site's env file,** so
    `bin/api migrate` sees `DATABASE_URL`. WordPress reads `.env` itself,
    as now.

  This replaces today's `deploy-hooks/*.sh` discovery. Converge is
  unreleased, so nothing needs migrating.
- **Deploys connect before building** (today they build first), so build
  commands get `TRELLIS_TARGET_OS` and `TRELLIS_TARGET_ARCH`. An unreachable
  server also fails before a long build.
- **The binary check.** After the build and before uploading, read the
  header of every executable file, `.so` and `.node`. A Mach-O file, or an
  ELF built for another architecture, stops the deploy. The error names the
  file and suggests building in CI or cross-compiling. It runs for every
  type; WordPress releases rarely contain any.

### Secrets

`secrets init`, and generation the first time a secret is needed, ask each
site's stack:

| Type | Generated |
|---|---|
| WordPress | `db_password` and the salts |
| Service | `db_password` with `db: true` |
| Laravel | `db_password` and `app_key` |
| Static | Nothing |

### Env files

- **WordPress and Laravel** keep phpdotenv's format at `shared/.env`
  (today's file).
- **Service** gets systemd's `EnvironmentFile=` format at the same path,
  with:
  - `PORT`;
  - with `db: true`, `DATABASE_URL` and `DB_HOST`, `DB_PORT`, `DB_NAME`,
    `DB_USER` and `DB_PASSWORD`;
  - its `env:`.

The two formats quote differently, so `EnvFile` takes the format.

## The types

### wordpress

The WordPress code moves; it doesn't change:

| Today | Moves to |
|---|---|
| `webStack`'s PHP half, `phpINI`, `objectCaches`, Composer in `tools` | `stack/php` |
| The pool in `site()` | `stack/php` |
| `site()`'s nginx rules, WP-Cron, `dotenv` | `stack/wordpress` |
| wp-cli in `tools` | `stack/wordpress` |
| `fail2ban()`'s WordPress jails | `stack/wordpress` (`Server`) |
| The PHP-FPM sudo rule | `stack/php` (`AllowUnit`) |
| The platform check step | `stack/php` (`Release.Before`) |
| `update-db` and the transient steps | `stack/wordpress` (`Release.After`) |
| `composer.json` check and `composer install` | `stack/php` (`Build`) |
| Salts | `stack/wordpress` (`Secrets`) |
| `multisite`, `xmlrpc`, `update_db`, the `writable` default | `stack/wordpress` |
| `php`, `cache`, `object_cache` | Owned by both PHP types |

*Done when* `compile/testdata/*.golden` is unchanged without `-update`, and
a WordPress site's release steps are the same list.

### static

- **Settings:** `root`, the directory nginx serves (default: the release
  root).
- **Nothing else on the server:** no PHP, database, env file or processes.
  `env:` and `writable:` are errors.
- **Release:** nothing around the switch. nginx serves the new files
  immediately.
- **Build:** `deploy.build`, for example `npm ci && npm run build`.
- **Development:** serves `root` from the mount.

### service

- **Settings:**
  - `run` (required): a command relative to the release.
  - `port` (required): what the app listens on, passed as `$PORT`. It
    must be 1024–65535 and unique on the server. A port that's also in
    `firewall.allow` gets a warning: it would be public.
  - `health`: a path.
  - `db`: `true` for a database and user, or `{name, user}` to name them
    (see Open).
- **Unit:** `<site>.service`, running as web with:
  - `WorkingDirectory=…/current`;
  - `EnvironmentFile=…/shared/.env`;
  - `ExecStart=…/current/<run>`;
  - the app sandbox;
  - `Restart=always`.

  A `.path` unit on `current` starts it, so a new server doesn't start it
  before the first deploy (the pattern in CUSTOMIZING.md).
- **nginx** proxies to `127.0.0.1:<port>`.
- **Release:**
  - `deploy.release` (migrations, for example) runs before the switch;
  - then the unit restarts;
  - then the health check hits `http://127.0.0.1:<port><health>`. On
    failure the deploy switches back and restarts again.
- **Logs:** the unit's journal.
- **Runtime:** the user's: `packages:`, apt repository files, or bundled
  in the release. CUSTOMIZING.md gets a Node recipe shaped like the
  Tailscale one.
- **Development:** runs `run` from the mount, which must be a Linux build.
  Or leave the site out of development (`sites.<name>: null`).

### laravel (later)

Laravel shares `stack/php` with WordPress. It differs in:

- the `public/` docroot;
- `APP_KEY`;
- a timer running `php artisan schedule:run` every minute;
- `workers:` (queue workers as sandboxed units);
- `php artisan migrate --force` and the config and route caches before the
  switch;
- `php artisan queue:restart` after it.

### container (deferred)

The exploration's design, kept for when someone asks:

- **Ownership.** The site's own container runs rootless under web, as a
  Quadlet `.container` in web's user systemd instance.
- **Images.** CI builds and pushes an image tagged with the commit, and
  deploys pull it by digest.
- **Switching and rollback.** Re-tagging switches a release, and rollback
  re-tags the previous digest.
- **What `apply` adds:** Podman, a subuid range, lingering for web, and
  the registry login as a secret.
- **The trade-off.** It solves runtimes, but automatic updates stop at the
  image, and a registry becomes required.

## Steps

1. **Split the stacks (done).** The interfaces, the registry and
   `type:`; WordPress lives in `stack/php` and `stack/wordpress`.
   Converge's golden manifests are reproduced, except that the WordPress
   fail2ban jails moved to their own file.
2. **Generic release spec (done).** Site types and the explicit deploy
   commands fill it in; the agent protocol restarted at 1.
3. **Install only what's used (done for what exists).** PHP, the
   WordPress jails and web's sudo rule come only from WordPress sites.
   MariaDB follows sites with databases once a type without one exists.
4. **`static`,** with a fixture and a VM script.
5. **`service`,** with the binary check and target variables (deploys
   connect before building). A fixture and a VM script that deploys a Go
   binary.
6. **`laravel`.**

Steps 1–3 are part of CLI-REWRITE.md's phase 0, so the new commands are
built on stacks from the start. Steps 4–6 are a parallel track after it.

## Testing

- **The golden manifests guard WordPress.** Steps 1–3 never run `-update`
  on the existing ones.
- **A mixed fixture** (wordpress, static, service) gets its own golden
  manifest.
- **Release steps** get a golden list per type.
- **End-to-end:** a VM script per type in `test/e2e/`.

## Open

1. **Databases: `db:` takes `true`, `false` or `{name, user}`.** It
   defaults to true for WordPress and Laravel, false for services, and is
   an error for static sites. This follows the existing `https:` shape
   (true, false or an object) and Ansible Trellis's `db_create`. The
   alternative is a top-level `databases:` list that sites reference by
   name (how Render and DigitalOcean App Platform do it). That only pays
   off when several sites share a database. Recommended: `db:`.
2. **`exec` in the sandbox.** For admins, `exec` runs through
   `systemd-run` with the app sandbox, the site's env file, `User=web` and
   `WorkingDirectory=…/current`. It uses `--pty` from a terminal and
   `--pipe` otherwise. It behaves exactly like the site's own processes,
   and each command is logged in the journal.
   - **What breaks:** writing to web's home (`ProtectHome`), so wp-cli's
     cache, `wp package install` and psysh history. Also sudo
     (`NoNewPrivileges`).
   - **Fixes:** `stack/wordpress` points `WP_CLI_CACHE_DIR` at a shared
     directory. `trellis ssh` stays the unsandboxed way in.
   - **Deploy keys** (CI) log in as web and can't start sandboxed units,
     so their `exec` runs plainly as web, like deploy commands do.

   Recommended: sandboxed. WP-Cron already runs wp-cli in the sandbox.
