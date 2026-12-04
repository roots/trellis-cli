# Servers

Trellis doesn't create servers. Make one wherever you like: a provider's
dashboard, its CLI, Terraform, or an agent with the provider's API. Any
server that meets the requirements below works, and Trellis checks each one
and says what to fix.

## What a server needs

- **One of these images:** Ubuntu 24.04, Ubuntu 26.04 or Debian 13, fresh.
  Set `os:` under `server:` in `trellis.yml` to match (it's `ubuntu-24.04`
  unless you say otherwise).
- **At least 1 GB of memory.** Trellis adds swap when the server has none.
- **Root logs in over SSH with your key.** Most providers ask for a key
  when you create a server, and install it for root. The key must be one of
  yours in `access.admins` (`trellis access list` shows them).
- **Ports 22, 80 and 443 open,** if the provider has a firewall in front of
  the server. Trellis runs the server's own firewall.

Then point the environment at it, and apply:

```yaml
environments:
  production:
    host: 203.0.113.10
```

```sh
trellis apply production
trellis status production
```

The first apply installs everything, gives root the SSH keys in
`access.admins`, and lists the package updates the image was missing
(`trellis server update production` installs them now; otherwise automatic
updates do, overnight). `status` lists the DNS records to set for any
domain that doesn't point at the server yet.

Let's Encrypt can't issue a site's certificate until its domains point at
the server, so before you switch DNS, the first apply ends there: the rest
is applied, and a placeholder certificate serves the site. Apply again once
DNS points at the server.

## When the image doesn't let root in

Some images (Ubuntu on AWS, for example) log in as another user and turn
root away. Trellis says so: run the first apply as that user, once.

```sh
trellis apply production --user ubuntu
```

That user needs passwordless sudo, which these images give it. After this
apply, root has your keys, and you don't need `--user` again.

## If something's wrong

Each problem stops the first apply with what to do:

| Trellis says | What to do |
|---|---|
| can't log in as root | Give the provider your SSH key (one in `access.admins`), or use `--user` as above |
| runs debian-13, but trellis.yml says ubuntu-24.04 | Set `os: debian-13` under `server:`, or reinstall the server with the image `trellis.yml` names |
| runs debian-12, which Trellis doesn't support | Reinstall the server with a supported image |
| has 504 MB of memory | Resize the server at your provider |
| no response from 203.0.113.10: … timeout (is port 443 open…) | Open ports 80 and 443 in the provider's firewall |

## Reboots

Some updates (a new kernel) need a reboot to finish, and `status` says
when. `trellis server reboot production` reboots the server, waits for it
to come back, and shows its status. It refuses while an apply, a deploy or
a database import is running.

## Replacing a server

To move an environment to a new server (a bigger one, or a newer OS):

1. Create the new server.
2. Export the database while `host:` still points at the old one:
   `trellis db export production > production.sql.zst`.
3. Point `host:` at the new server (and `os:`, if it changed), then
   `trellis apply production` and `trellis deploy production`.
4. `trellis db import production production.sql.zst`.
5. Copy the uploads yourself (Trellis doesn't copy them), for example with
   `rsync` between the servers.
6. Switch DNS with the records `status` lists, and delete the old server at
   your provider once the new one is serving.

If CI deploys, run `trellis ci github` again: the new server has new host
keys.
