# TuiMgmt

A terminal UI for managing a Debian 12/13 or Ubuntu 24.04/26.04 web server over SSH: nginx as a reverse proxy for your (Rust) apps, Supervisor, certbot, ufw, fail2ban, MariaDB (or MySQL on Ubuntu) and/or PostgreSQL, and optionally Redis and PHP.

```
ssh -t server sudo tuimgmt
```

Status: **all milestones M1–M10 done** (setup, dashboard, sites, apps, certificates, firewall, fail2ban, MariaDB, logs, users, PHP, settings, release). The plan, with what is still open, is in [PLAN.md](PLAN.md).

## What it looks like

<img src="docs/img/dashboard.png" width="836" alt="Dashboard: system, services, managed sites and apps, updates">

<img src="docs/img/sites.png" width="413" alt="Sites: domains, HTTPS, type, user, app port and state"> <img src="docs/img/apps.png" width="413" alt="Apps: Supervisor programs with state, port and site">
<img src="docs/img/firewall.png" width="413" alt="Firewall: ufw rules and listening ports"> <img src="docs/img/settings.png" width="413" alt="Settings: PHP versions, email, app ports, updates, backups, PostgreSQL, Redis">

More, with what each screen does: [docs/screenshots.md](docs/screenshots.md).

## Build

Needs Go 1.26 or later.

```
make build       # bin/tuimgmt and bin/tuimgmt-fleet for this machine
make build-all   # bin/tuimgmt-linux-amd64, bin/tuimgmt-linux-arm64
make test
make lint
make run         # development: --dev (no root/OS checks, dry run)
```

## Install on the server

From a release (checks the SHA-256 sum; amd64 or arm64):

```
curl -fsSL https://github.com/ortic/TuiMgmt/releases/latest/download/install.sh | sudo sh
curl -fsSL https://github.com/ortic/TuiMgmt/releases/latest/download/install.sh | sudo sh -s -- v1.0.0
```

The release files are public only if the repository is; for a private one, download them with `gh release download` and run `TUIMGMT_BASE=file:///path/to/files sh install.sh`.

Or the Debian package of a release (puts it into `/usr/bin`; update it the same way):

```
sudo apt install ./tuimgmt_1.0.0_amd64.deb
```

Installed with `install.sh` or by hand, it updates itself: `sudo tuimgmt update` downloads the newest release (or `--version v1.2.0`), checks its SHA-256 sum, its signature (once releases are signed, see Releases) and that it runs, then replaces the binary. `--check` only tells you whether there is a newer one. A binary that came from the `.deb` isn't replaced; update the package instead.

After an update, run `sudo tuimgmt repair` (`--dry-run` shows what it would do). It brings what older versions wrote up to date: nginx configuration, sites that share a program name, database grants that match too much. Running it again changes nothing. `tuimgmt setup` does the same.

**For people and AI assistants on the server**: `tuimgmt help guide` prints a short guide built into the binary: how sites are laid out, the rules (change things with tuimgmt, not by editing its files; own nginx directives go into `/etc/nginx/tuimgmt/custom/<domain>/`), and the common commands. The login banner (`/etc/update-motd.d/90-tuimgmt`) and the head of every generated nginx vhost and Supervisor program point to it, so an assistant that logs in or opens a config file finds it. `repair` adds the banner on servers set up by older versions and rewrites the vhosts; a Supervisor program gets its pointer the next time it changes.

Or a build of your own:

```
scp bin/tuimgmt-linux-amd64 server:/tmp/tuimgmt
ssh server sudo install -m 755 /tmp/tuimgmt /usr/local/bin/tuimgmt
```

### Starting it over SSH

The TUI needs a terminal, so pass `-t`:

```
ssh -t server sudo tuimgmt
```

Or put this in `~/.ssh/config` and just run `ssh myserver-admin`:

```
Host myserver-admin
    HostName myserver.example.com
    User anna
    RequestTTY yes
    RemoteCommand sudo tuimgmt
```

Log in as your own user with sudo, not as root: tuimgmt knows you from `SUDO_USER` and won't let you lock yourself out (your SSH port in the firewall, your account, sudo and last SSH key). Only one TUI runs at a time, and changes wait for each other: a command like `tuimgmt site add` waits up to two minutes while another one, or the TUI, changes something. Quitting the TUI while a change runs needs a second `q`. Every change is written to `/var/log/tuimgmt.log` with who made it and from which address.

## Several servers: tuimgmt-fleet

`tuimgmt-fleet` is a second program, for **your own computer** (Linux or macOS). It lists your servers with load, memory, disk, sites, apps, certificates, pending updates and problems, and `enter` opens tuimgmt on one of them; quitting it brings you back to the list. It only uses your `ssh` (config, keys, known hosts): the servers need nothing but tuimgmt, don't know about each other, and no port is opened.

Download `tuimgmt-fleet-<darwin|linux>-<arm64|amd64>` from a release, `chmod +x` it and put it into your PATH as `tuimgmt-fleet`; or `make build` (`bin/tuimgmt-fleet`).

```
tuimgmt-fleet                                      # the list; a adds a server, ? shows all keys
tuimgmt-fleet add web1 --name shop --group production   # web1: an alias from ~/.ssh/config, or user@host
tuimgmt-fleet status [name…] [--json]              # for scripts; exit code 1 when a server needs attention
tuimgmt-fleet open shop
tuimgmt-fleet rm shop                              # off the list; nothing changes on the server
```

- **The list** is `~/.config/tuimgmt/fleet.toml` (`[[server]]` with `ssh`, `name`, `group`). Address, port, user and key stay in `~/.ssh/config`.
- **SSH** must work without a question: key in the agent, host key known. `s` opens a shell, also to accept a host key once. After a refused login a server isn't asked again until you press `r`, so that its fail2ban doesn't ban you. An entry with `RemoteCommand sudo tuimgmt` (above) works too.
- **sudo**: the list is refreshed every 2 minutes, so asking for the status must not need a password. When it does, `p` writes this rule to `/etc/sudoers.d/tuimgmt-fleet` on the server (it allows reading the status, nothing else): `anna ALL=(root) NOPASSWD: /usr/local/bin/tuimgmt status --json`. Opening tuimgmt still asks for the password.
- **`/`** finds a server by its name, its group or one of its sites.
- **`i`** installs the newest release on a server without tuimgmt and starts its setup.

It reads `tuimgmt status --json`, which you can use for your own monitoring as well; the servers need a tuimgmt that has it (`sudo tuimgmt update`).

## Releases

`VERSION=v1.0.0 make release` puts the binaries, the `.deb` packages (`scripts/mkdeb.sh`, needs `dpkg-deb`), `install.sh` and `SHA256SUMS` in `dist/`. `test/itest-dist.sh 12|13` tests the package and `tuimgmt update` against them. Pushing a tag `v*` to GitHub makes the release workflow (`.github/workflows/release.yml`) build them and publish a GitHub release. `make check` runs staticcheck and govulncheck on top of `make lint`.

Releases can be signed, so that a changed file on GitHub isn't installed by `tuimgmt update`. To turn it on, once:

```
go run ./cmd/relsign keygen ~/tuimgmt-release.key     # prints the public key: add it to internal/selfupdate/release.pub
gh secret set TUIMGMT_SIGN_KEY < ~/tuimgmt-release.key   # the release workflow signs with it
```

Keep the private key offline too, not in the repository. Without the secret, the workflow then fails instead of publishing an unsigned release. A tuimgmt built with the key only accepts signed releases (so `--version` can't go back to one from before). `install.sh` checks only the checksum.

## First start

On a server that isn't set up yet, tuimgmt opens a setup wizard. It checks the server first (root, Debian 12/13 or Ubuntu 24.04/26.04, disk space, internet, ports 80/443 free, SSH port). Then it installs nginx, Supervisor, certbot, ufw and fail2ban, the databases you tick (MariaDB is on by default; PostgreSQL and Redis are off; with none ticked sites get no database until you install one in Settings — `tuimgmt setup --no-mariadb --postgres` does the same without the TUI; on Ubuntu, space on the MariaDB row again or `--mysql` picks Ubuntu's MySQL instead), plus PHP if you choose it (the latest version, or every version from 8.3 on side by side — press space twice on the PHP row; from packages.sury.org, which builds for Debian and Ubuntu). Running it again only fixes what is missing.

Without the TUI, e.g. from a script:

```
sudo tuimgmt setup --yes [--php [--php-versions 8.3,8.5|all]] [--postgres] [--redis] [--no-firewall] [--no-auto-updates] [--email you@example.com]
sudo tuimgmt setup --dry-run      # list the changes only
```

Files it replaces are copied to `/var/backups/tuimgmt/<time>/` first. Changes are logged in `/var/log/tuimgmt.log`. The state is in `/etc/tuimgmt/state.json`.

After the setup the **Dashboard** (1) shows the server, its services and what needs attention. `s` reloads, restarts, starts or stops a service; for nginx and PHP-FPM the configuration is tested first (`nginx -t`, `php-fpmX.Y -t`) and nothing happens if the test fails.

## Sites and apps

A site lives in `/home/<user>/htdocs/<domain>/` (`app/`, `public/`, `.env`) and belongs to its own Linux user. The usual kind is a reverse proxy: nginx passes the requests to your app on `127.0.0.1:<port>`, Supervisor runs it as the site user with `PORT` and the `.env` values in its environment.

Deploying a new build of a Rust app:

```
cargo build --release
ssh server sudo tuimgmt app deploy <program> - < target/release/myapp   # one step: the binary comes on stdin
# or upload first:
scp target/release/myapp server:/tmp/myapp
ssh -t server sudo tuimgmt          # Apps → D, enter /tmp/myapp
```

tuimgmt copies the binary into place, keeps the previous one as `.prev`, restarts the app and checks it reaches RUNNING and that its health path answers below 500. If not, the previous binary goes back. If a deploy passed the checks but misbehaves, `b` on the Apps screen (or `tuimgmt app rollback <program>`) swaps back to the previous binary; doing it again goes forward again.

Without the TUI:

```
tuimgmt site add --domain shop.example.com --aliases www.shop.example.com [--type proxy|static|php] [--user shop] [--port 8001] [--health /health] [--static-path /static/]
tuimgmt site list | enable | disable | rm [--files] [--user] <domain>
tuimgmt app list | start | stop | restart <name> | deploy <name> [<binary>|-] | rollback <name>
```

All of them take `--dry-run`.

Changing a site later: `c` in Sites, or

```sh
tuimgmt site edit shop.example.ch --aliases www.shop.example.ch --redirect-to www.shop.example.ch
tuimgmt site edit shop.example.ch --port 8100 --static-path /assets/
tuimgmt site edit shop.example.ch --redirect-to none
```

With HTTPS, new names are added to the certificate (or get their own, see [HTTPS](#https)). The domain, user and type of a site can't change.

**Your own nginx directives**: `x` in Sites opens `/etc/nginx/tuimgmt/custom/<domain>/site.conf` in your editor. Its directives go into the server block that serves the site: extra `location`s, headers, IP restrictions, redirects. tuimgmt keeps managing the rest of the vhost. After you save, `nginx -t` checks the file; if the check fails, the previous version stays. Without the TUI: `tuimgmt site nginx <domain>` shows the file, `--set file|-` replaces it, and an empty file removes it.

**Password protection**: `u` in Sites asks for a user and password before anything of the site is shown (HTTP basic auth, e.g. for a staging site; use it with HTTPS). Let's Encrypt's checks still get through. Passwords are stored as SHA-512 crypt hashes in `/etc/nginx/tuimgmt/auth/<domain>.htpasswd` (root:www-data, 0640). Without the TUI: `tuimgmt site auth <domain> add <user> [--password p|-]` (without `--password` one is generated and printed once), `list`, `rm <user>`, `off`. The last user can't be removed, since that would open the site to everyone; `off` does that. The app behind it doesn't get the password (other `Authorization` headers, such as bearer tokens, it does).

**Allowed addresses**: "Allowed IPs" in the change form (`c` in Sites), or `tuimgmt site edit <domain> --allow 203.0.113.7,10.0.0.0/8` (`--allow none` removes the list). Only these addresses and networks may open the site; others get 403. With a password as well, the listed addresses get in without it and everyone else has to sign in (e.g. your office skips the prompt). Let's Encrypt's checks still get through. Behind a proxy like Cloudflare, nginx sees the proxy's address, not the visitor's.

**Redirects**: a site of type "redirect" sends every request to another address, e.g. an old domain to the new one: `n` in Sites → type redirect, or `tuimgmt site add --domain old.example.com --aliases www.old.example.com --type redirect --target https://new.example.com`. The requested path is appended (`/a?b=1` → `https://new.example.com/a?b=1`) unless you set `--drop-path`; `--temporary` answers 302 instead of 301. A redirect has no Linux user, folder, app or database, but can get HTTPS (`h`) like any site so `https://old…` redirects too. Change it with `c` or `site edit <domain> --target URL --drop-path yes|no --temporary yes|no`.

**Node.js apps**: choose "Node.js" as the app of a proxy site, or run `tuimgmt site add --domain api.example.com --node [--binary main.js]`. Debian's `nodejs` gets installed if it's missing. Supervisor runs `/usr/bin/node app/server.js`; copy the files into `app/`, then start the app (`s` in Apps, or `tuimgmt app start <program>`). It turns on autostart once the script is there.

**Docker apps**: an app that comes as an image runs as a container. Install Docker once (`D` in Settings, or `tuimgmt settings docker on`: Debian's/Ubuntu's `docker.io`; published ports then bind to 127.0.0.1 by default, since Docker's rules bypass ufw). Then choose "Docker image" as the app of a proxy site, or:

```sh
sudo tuimgmt site add --domain ki.example.com --docker ki:latest --pg --health /health --https
docker save ki:latest | ssh server sudo tuimgmt app deploy ki-example-com -     # the image on stdin
ssh server sudo tuimgmt app deploy ki-example-com /tmp/ki.tar                     # or a file made with docker save
ssh server sudo tuimgmt app deploy ki-example-com registry.example.com/ki:1.4    # or pulled
sudo docker build -t ki . && sudo tuimgmt app deploy ki-example-com ki:latest    # or built on the server
```

Supervisor runs `tuimgmt docker-run <program>` as root, which becomes `docker run --rm --network host --init` in the foreground: the Apps screen, logs, alerts, start/stop and restart work as for other apps. The container uses the host's network, so it reaches PostgreSQL, MariaDB and Redis on 127.0.0.1 as the site's `DATABASE_URL` says, and it must listen on `PORT` (nginx passes the requests there; ufw keeps the port closed from outside). It gets `PORT` and the site's `.env`; the values go to docker through its environment, never the command line. An image name without a `/` (`ki:latest`) that is on the server is used as it is; others are pulled. A deploy gives the new image the app's name (`ki:latest`), keeps the one before as `tuimgmt/<program>:prev`, restarts the container and runs the health check; if it fails, the previous image goes back. `b` / `tuimgmt app rollback` swaps the two. There are no volumes: keep data in the site's database (which the backups include). Docker Compose isn't supported. Images on stdin are read into memory first (up to 2 GB); use a file or a registry for larger ones.

**Laravel queue workers**: in Apps, `n` → kind "Laravel queue worker", or `tuimgmt app queue blog.example.com [--procs 2] [--queue high,default]`. This runs `php artisan queue:work` in the PHP site's folder, as the site's user, and gives running jobs up to an hour to finish on stop. Deleting the site removes its worker.

**Editing a program**: `e` in Apps, or `tuimgmt app edit <name> [--command …] [--dir …] [--user …] [--procs n] [--stop-wait s]`. This changes the command, folder, user, number of processes and stop wait. The app of a site keeps its command; its port changes with `site edit`.

## Scheduled tasks

Cron jobs of a site, such as the Laravel scheduler, a cleanup or an import, are systemd timers: `t` on a site in Sites, or `tuimgmt task`. A task runs as the site user in the site's folder, with its `.env` loaded: the same values the app gets, read as the site user, so root never reads the user's files. A new run doesn't start while the previous one is still running. The output goes to the journal (`l` in the view, or `tuimgmt task log`). A failed run shows in the list and, with alerts on, is reported. Changing a task that is off leaves it off. If a PHP site moves to another PHP version, its tasks that call the old one (`php8.6`) follow. Deleting a site removes its tasks.

**Cron jobs that tuimgmt didn't make** (in `/etc/crontab`, `/etc/cron.d` or the site user's crontab) are listed below the site's tasks. `c` on one, or `tuimgmt task adopt`, makes it a task: the schedule and command are translated and shown first, the line in the cron file becomes a comment, and if the task can't be added the line comes back. What can't be translated exactly (another user, `@reboot`, `CRON_TZ`, days of the month together with weekdays, …) is refused with the reason. A second Laravel scheduler next to cron's is refused too.

What a run starts in the background (Laravel's `runInBackground()`) goes on after the run ends, as with cron. Tasks made by v1.6.0 and older kill it: `tuimgmt repair` changes them.

The schedule is a systemd calendar expression: `minutely`, `*:0/5` (every 5 minutes), `hourly`, `daily`, `Mon *-*-* 04:00`, … It is checked with `systemd-analyze calendar` before it is saved.

```sh
tuimgmt task add blog.example.com scheduler --laravel          # php artisan schedule:run every minute
tuimgmt task add shop.example.com cleanup --schedule '*-*-* 03:00' --command './app/shop cleanup --days 30'
tuimgmt task list                                               # all sites: schedule, last run, result
tuimgmt task run|log|enable|disable|rm shop.example.com cleanup
tuimgmt task adopt blog.example.com scheduler --cron /etc/cron.d/blog:4   # a cron job becomes a task
```

## Backups

`b` on a site in Sites shows its backups: `n` backs up now, `f` restores the files, `D` restores the database, `t` restores both into another site. Daily backups of all sites are turned on in Settings (`b`), at about 03:30, keeping the newest 7 per site by default.

A backup is `/var/backups/tuimgmt/sites/<domain>/<time>/` with `files.tar.gz` (the site's folder, incl. `.env`) and `db.sql.gz` (its database, if it has one); only root can read them. tar runs as the site user, so a symlink in the site stays a symlink and never pulls in files of others. Restoring files unpacks them as the site user next to the site (`<domain>.restored-<time>`); with "Replace", the current folder is kept as `<domain>.before-restore-<time>` and the app restarts. Backups stay when a site is deleted.

**Into another site** (a copy for staging, or the backup of a deleted site): add the target site first (with a database of the same kind), then restore with `t` or `--to`. The files are unpacked as the target's user; the target keeps its own `.env` (the backup's is put beside it as `.env.from-<domain>`), so the copy never talks to the other site's database. A MariaDB/MySQL dump gets the target's database user as the definer of its views, triggers and routines.

```sh
tuimgmt backup run shop.example.com        # or --all; --keep N
tuimgmt backup list
tuimgmt backup restore shop.example.com 20261216-033012 --files --replace --db
tuimgmt backup restore shop.example.com 20261216-033012 --to staging.shop.example.com --files --replace --db
tuimgmt backup schedule on --keep 14       # off turns it off
```

**Copies on another host**: backups on the same server don't help if the server is lost. In Settings, `o` sets a target `user@host:/path`. After each daily run, tuimgmt copies the backups there with rsync over SSH, as a mirror, so backups pruned here are pruned there too. The target only needs SSH and rsync. tuimgmt makes an SSH key of its own (`/root/.ssh/tuimgmt_backup`); put its public key into the target user's `authorized_keys` first. The target's host key is remembered on the first login. A failed backup or copy shows on the Dashboard.

```sh
sudo tuimgmt backup remote key                                  # the public key, on one line
sudo tuimgmt backup remote set backup@nas.example.com:/srv/web1 [--port 2222]   # tests the login
sudo tuimgmt backup remote sync                                 # copy now; off stops copying
```

Use a dedicated user on the target that owns only that folder. Restricting the key with rrsync is not supported, because the test login runs a short shell command there.

**restic** (optional, alongside or instead of the copy): in Settings, `s` sets a restic repository. After each daily run each site goes into it, encrypted and **incremental**: the folder as an uncompressed tar stream made by the site user and the database as a plain dump, straight into `restic backup --stdin`, so restic only stores the parts that changed since the last snapshot (a small change to a 20 MB site adds well under 1 MB). Each site has its own snapshots (`<domain>.files.tar`, `<domain>.mariadb.sql` / `.pg.sql`); one whose source failed is forgotten again. The repository keeps the last 3 runs, one snapshot per day (at least 7 days, or the backup count if that is higher), one per week for 8 weeks and one per month for 12 months. Repositories can be a local folder (e.g. a mounted disk), `sftp:user@host:/path` (logs in with the key above; the target needs only SFTP), `s3:https://host/bucket/prefix` (any S3 storage; the secret key is read from stdin) or `rest:https://host/path` (restic's REST server). restic is installed when needed. tuimgmt makes the repository password (`/etc/tuimgmt/restic.pass`); together with the S3 keys, it stays in root-only files and is never on a command line. **Keep a copy of the password elsewhere**: without it the snapshots can't be read.

```sh
sudo tuimgmt backup restic set sftp:backup@nas.example.com:/srv/restic/web1
echo "$SECRET" | sudo tuimgmt backup restic set s3:https://s3.eu-central-1.amazonaws.com/my-bucket/web1 --s3-id AKIA…
sudo tuimgmt backup restic password                  # write it down
sudo tuimgmt backup restic sync                      # snapshot now
sudo tuimgmt backup restic list [shop.example.com]   # the backups in the repository
sudo tuimgmt backup restic fetch shop.example.com 20261216-033012   # back as a local backup, then:
sudo tuimgmt backup restore shop.example.com 20261216-033012 --files --db
```

Repositories filled by versions before 2026-12-17 hold snapshots of the tar.gz folder; they age out with the same retention and can still be read: `restic snapshots` marks them, `restic ls <snapshot>` lists their backups, `restic fetch <snapshot> <domain> <time>` brings one back.

On a new server, `restic set` with the old repository and the old password (`/etc/tuimgmt/restic.pass` put back first) opens the existing snapshots.

**When the server is lost**: [docs/recovery.md](docs/recovery.md) lists what to keep elsewhere now (the restic password, the repository address and keys) and how to restore on a new server or on any machine without TuiMgmt.

## Alerts

tuimgmt can tell you when something goes wrong instead of waiting for you to open the Dashboard. Every 5 minutes a systemd timer (`tuimgmt-alerts.timer`) checks:
- services that should run but don't (nginx, MariaDB, PHP-FPM, PostgreSQL, Redis, …)
- apps that crashed (Supervisor FATAL, BACKOFF or EXITED; apps you stopped yourself don't count)
- the disk `/`, from 90% full
- certificates with fewer than 10 days left (renewal starts at 30, so this means renewal keeps failing)
- the daily backup, when its last run failed
- scheduled tasks whose last run failed

A message goes to a webhook when a problem appears and once more when it is resolved, not every 5 minutes. If the webhook can't be reached, the message is sent on a later check. Set it in Settings (`w`) or:

```sh
sudo tuimgmt alerts set https://hooks.slack.com/services/…          # json: Slack, Discord, Mattermost, Rocket.Chat
sudo tuimgmt alerts set https://ntfy.sh/<your-topic> --format text   # ntfy (phone notifications)
sudo tuimgmt alerts status        # current problems
sudo tuimgmt alerts test          # send a test message; off turns alerts off
```

A test message is sent first, and nothing is saved if it fails. The URL usually contains a token, so it is kept in `/etc/tuimgmt/alerts.json` (root only) and sent by tuimgmt itself, never on a command line.

## HTTPS

On the Sites screen, `h` gets a Let's Encrypt certificate for all domains of the selected site, or a site gets one when it is created. tuimgmt first checks that the domains point to this server; behind NAT or Cloudflare, tick "Skip DNS check". Then HTTP redirects to HTTPS. certbot's timer renews the certificates, and a hook reloads nginx afterwards. The Certificates screen lists them with the days left, and can test a renewal or delete a certificate.

```
tuimgmt site https [--hsts] [--skip-dns-check | --dns] [--per-domain] <domain>
tuimgmt site nohttps [--delete-cert] <domain>
tuimgmt cert list | renew <name> | test <name> | rm <name>
```

### One certificate per domain

Normally a site has one certificate for all its domains. If a single one stops pointing to the server, Let's Encrypt refuses the whole certificate, also at the next renewal. For a site with many domains, or domains of different customers, tick "One per domain" (`h` in Sites) or:

```
tuimgmt site https --per-domain <domain>          # --per-domain=false: back to one for all
```

It stays one site, with a certificate for each of its domains. A domain that can't get one is reported and served over HTTP; the others aren't affected. Run `tuimgmt site https <domain>` (or `h`) again once its DNS is right: valid certificates are kept, only the missing ones are requested. `tuimgmt cert rm <alias>` takes a single domain back to HTTP. Works with HTTP validation only. Let's Encrypt allows 50 new certificates a week per registered domain (all of `*.example.org` together).

### Internal servers: DNS validation

When the internet doesn't reach the server, tick "DNS validation" (or `tuimgmt site https --dns <domain>`). The domain has to be a public one (not `.local` or `.lan`), but it needs no public address record. tuimgmt shows a TXT record (`_acme-challenge.…`) for each name of the site; you create them at your DNS provider, without any API. tuimgmt asks the domain's name servers every few seconds and goes on by itself once they all have the records (`c`, or enter in the shell, goes on at once; use it when `_acme-challenge` is a CNAME). It waits up to an hour, and other changes wait meanwhile. If you stop (`x`, ctrl+c), Let's Encrypt gives the same records on the next try within a few days, so a provider that enters them for you is fine, too.

**These certificates aren't renewed automatically**, because every renewal needs new TXT records. Renew them from 30 days before they expire: `w` on the Certificates screen or `tuimgmt cert renew <name>`. Alerts remind you 21 days before. `tuimgmt site https --dns=false <domain>` goes back to HTTP validation.

Certbot's HTTP challenges are served for every site from `/var/www/acme` (root's), never from a site's own folder. Renew all due certificates with `A` (or `tuimgmt cert renew --all`), force one with `F` (`--force`; Let's Encrypt allows 5 certificates a week for the same names).

The Certificates screen and `tuimgmt cert list` also show how the last automatic renewal (certbot's timer) went. When it failed, they show what certbot printed, and the Dashboard shows a warning.

## Firewall and fail2ban

The Firewall screen lists the ufw rules and which listening ports the internet reaches. tuimgmt refuses changes that would lock you out: deleting the last rule that lets your SSH session in, or a deny rule on the SSH port that hits your address. Turning ufw on allows SSH first.

The Fail2ban screen lists the jails and banned IPs (enter), unbans (u), bans (b), and changes the ban settings and jails (s). It warns when your own address is banned or not on the never-ban list.

The `tuimgmt-probes` jail (on by default) bans bots that look for things you don't have: 3 requests within 10 minutes for `wp-login.php`, `xmlrpc.php`, `/.env`, `/.git/config`, phpMyAdmin, backups (`/backup.zip`, `/db.sql`), Vite's dev server and the like that got a **404** block the address on the web ports for 24 hours. A real WordPress site answers its login page with something else, so its visitors aren't counted (they are when a plugin hides the login behind a 404), nor are the probes of apps that answer everything with 200 (`tuimgmt-attacks` finds some of these). **Behind a CDN or another proxy** (Cloudflare …) turn it off with `tuimgmt ban settings --jails tuimgmt-probes=off`, unless nginx's `real_ip` is set up: the logs have the proxy's address, and a ban would lock out all its visitors. It replaces fail2ban's `nginx-botsearch`, which never saw these requests; a server set up earlier gets it with the next `tuimgmt setup`.

The `tuimgmt-agents` jail (off by default; `s` on the Fail2ban screen or `tuimgmt ban settings --jails tuimgmt-agents=on`) bans AI attack frameworks such as ARTEX for a week after one request, as long as they name themselves in the user agent. Renaming that takes an attacker a minute, so it only catches the careless; the next jail doesn't care about names, and a request limit per site (`tuimgmt site limits <domain> --rate 10`) slows everybody down. Leave it off while someone tests your sites with such a tool on your behalf. Behind a CDN the same applies as above.

The `tuimgmt-attacks` jail (off by default) judges addresses by **what they request**, on all sites together, and bans for 24 hours:

- requests for 4 unrelated kinds of holes within an hour (secrets like `.env`, repositories, WordPress, database admin tools, debug pages, API descriptions, backups, SQL or script injection, file access …), however slowly, or
- 50 different missing paths within a minute, with at least 2 of these kinds among them, or
- 20 different requests of these kinds within 10 minutes, even if all are of one kind (WordPress scanners; SQL injection tools, also when they put it in the user agent or the referer), or
- 30 different missing PHP files within a minute, with at least one of these kinds among them: a search for back doors others left, or
- 40 forms within a minute that the site refused for their token (status 419, Laravel's CSRF check): tools that guess passwords or try injections on a login form, or
- 20 different backups or WordPress folders within 10 minutes that all got a page of the same size: apps that answer every path with their start page and a 200 would hide this search otherwise. Names that differ only in their numbers count once.

Otherwise looking for a page that exists doesn't count, nor do missing pages alone, so broken links, crawlers and link checkers aren't banned. Before you turn it on, `sudo tuimgmt ban attacks` shows whom it would have banned, from the access logs the server still has. On a server that tuimgmt doesn't manage, tell it where they are: `tuimgmt ban attacks --logs '/home/*/logs/nginx/*_access.log'` (RunCloud); `tuimgmt attack-watch '<the same>'` follows them and prints whom to ban, for a service and jail made by hand. `/var/log/tuimgmt-attacks.log` (also in Logs) says why an address was banned. A service without any rights (`tuimgmt-attacks.service`) reads the logs; fail2ban does the banning. It can't see what is in a POST body, attacks from many addresses with few requests each, or a login being misused. An address that many people share (a company, a VPN) is banned for all of them, and a hostile web page could make its visitors' browsers send such requests. Put your own address on the never-ban list before you test your sites with a scanner. Behind a CDN leave it off without `real_ip`.

```
tuimgmt fw list | allow|deny|limit|reject --port 8080 [--proto tcp] [--from 10.0.0.0/8] [--comment x] | rm <num> | enable | disable
tuimgmt ban list | attacks | ban <jail> <ip> | unban [--jail j] <ip> | settings [--bantime 1h] [--maxretry 5] [--ignoreip "…"] [--jails recidive=on]
```

## MariaDB

tuimgmt talks to MariaDB as root over the unix socket; no root password is stored.

**MySQL instead (Ubuntu only):** `tuimgmt setup --mysql`, the wizard (space on the MariaDB row), Settings (`M` on a server without a database server asks which of the two) or `tuimgmt settings mysql on` installs Ubuntu's `mysql-server` instead of MariaDB. Debian has no MySQL packages, so there it is refused. A server has one of the two (they conflict and share port 3306); tuimgmt tells which by the installed server program and won't install the other one next to it. Everything below works the same on MySQL: the screen is called MySQL, `--db`/`site attach … mariadb` (or `mysql`) make the site's database, dumps and backups use `mysqldump`, imports and the console run the client with `--commands=OFF` (MariaDB: `--sandbox`), so SQL can't run a shell or write files through it. MySQL accounts use `caching_sha2_password`; PHP and current Rust drivers (sqlx, mysql_async) handle it. The **MariaDB** screen (6) has two views (`v` switches): databases (`n` new, `d` drop, `p` dump, `i` import) and users (`n` new, `g` grant, `x` revoke, `w` new password, `d` drop). Generated passwords are shown once. Dumps go to `/var/backups/tuimgmt/db/<db>-<date>.sql.gz`.

```sh
tuimgmt db create shop --user            # database + user "shop", prints the password
tuimgmt db user-add report --db shop --read
tuimgmt db dump shop
tuimgmt db import shop /var/backups/tuimgmt/db/shop-….sql.gz
tuimgmt site add --domain shop.example.ch --type proxy --db   # writes DATABASE_URL into the app's .env
tuimgmt db query shop "select count(*) from orders"
tuimgmt db query shop "update orders set state='done' where id=7" --write
```

**SQL console**: `c` opens it for the selected database (or for none, in the users view). It is read-only by default: one `SELECT`, `SHOW`, `DESCRIBE`, `EXPLAIN` or `WITH` statement at a time, in a read-only transaction that is rolled back, for at most 30 s. `ctrl+t` switches to write mode; statements in write mode go into the audit log, with passwords masked. `↑↓` browse the history, `pgup`/`pgdn` and `shift+←→` scroll the result (at most 5000 lines). The client runs with `--sandbox`, so client commands such as `\!` are refused.

## PostgreSQL and Redis

Both are optional and come from Debian's own packages (PostgreSQL 15 on Debian 12, 17 on Debian 13; Redis 7.0 and 8.0). They listen on localhost only. Install them with `--postgres` and `--redis` in the setup, or later in Settings (`P`, `K`) or with `tuimgmt settings postgres on` / `tuimgmt settings redis on`.

**PostgreSQL**: a site gets a database instead of a MariaDB one (one database per site). It gets a role of the same name with a random password, owns the database, and no other role may connect to it. `DATABASE_URL=postgres://…@127.0.0.1:5432/<name>` goes into `.env`. Site backups include it (`pg.sql.gz`, made with `pg_dump`). A restore loads it as the site's role, so the tables keep belonging to the site. Deleting the site with its data drops the database and the role.

**Redis**: the passwordless default user is turned off (except after a RunCloud import, until `tuimgmt settings redis shared off`). Each site gets an ACL user that may only use keys and channels starting with its prefix. `REDIS_URL=redis://<name>:…@127.0.0.1:6379/0` and `REDIS_PREFIX=<name>:` go into `.env`; Laravel uses `REDIS_PREFIX` as it is, and other apps put it in front of their keys. Commands that reach all keys (`FLUSHDB`, `FLUSHALL`, `KEYS`, `CONFIG`, …) are refused for site users, so clear a cache by deleting its keys, not with `FLUSHDB`. So are commands that list key or channel names (`SCAN`, `RANDOMKEY`, `DBSIZE`, `PUBSUB CHANNELS`/`NUMSUB`): Redis's ACL doesn't filter them, so they would show a site the names of the other sites' keys. Apps that need `SCAN` (e.g. Laravel's `cache:prune-stale-tags`) can't use it here. Redis functions (`FUNCTION`, `SCRIPT FLUSH`) are refused too, since all users share them; `EVAL`/`EVALSHA` work. Redis data isn't in the backups: use it for caches, sessions and queues. tuimgmt keeps the ACL file (`/etc/redis/users.acl`, password hashes only) and administers Redis as the user `tuimgmt`, whose password is in `/etc/tuimgmt/redis.pass`.

```sh
tuimgmt site add --domain shop.example.com --pg --redis       # or --db for MariaDB
tuimgmt site attach blog.example.com postgres                  # or mariadb, redis: for an existing site (a in Sites)
REDISCLI_AUTH=$(cat /etc/tuimgmt/redis.pass) redis-cli --user tuimgmt info keyspace   # as root, by hand
sudo -u postgres psql shop_example_com                                                # likewise
```

## Logs

The **Logs** screen (4) lists the logs this server has: nginx (global and per site), the apps' stdout/stderr, Supervisor, MariaDB, PHP-FPM, fail2ban, certbot, the firewall, SSH logins, the tuimgmt audit log and the journal. `l`/`L` on a site and `l`/`o` on an app open its log directly.

In the viewer: `space` follow/pause (scrolling pauses, `G` follows again), `/` search and `n`/`N`, `f` filter, `e` errors and warnings only, `w` wrap, `[`/`]` older/newer rotated file (also `.gz`), `s` statistics of an access log (top IPs, paths and status codes of the last hour), `r` reload.

`t` picks a time range: `1h`, `30m`, `2d`, `today`, `yesterday`, `10:00..11:30`, `2026-12-15..2026-12-16`, `2026-12-16 08:00..` (local time; empty clears it). Journal logs are asked again with `--since`/`--until`. Files are filtered by the times in their lines; a line without one belongs to the line before. Only the loaded lines are searched, and older ones are in the rotated files (`[`).

## Audit log

Every change made with the TUI or a command leaves a line in `/var/log/tuimgmt.log` (root only): the time, who (the sudo user and the address of the SSH client), what, and whether it worked. Reads aren't logged; a dry run writes nothing. Passwords, tokens, `.env` values and webhook URLs never go into it. The setup has logrotate keep twelve months.

```sh
sudo tuimgmt audit show                      # the last 50 changes
sudo tuimgmt audit show -n 0 --user anna     # everything anna did, rotated files included
sudo tuimgmt audit show --grep example.com --json
```

In the TUI it is "tuimgmt audit" on the Logs screen, with the viewer's search, filter and time range.

## Users

The **Users** screen (5) lists the login and site users (UID ≥ 1000) with shell, sudo, number of SSH keys, password, lock state and the sites they own. Keys: `enter` SSH keys (`a` add, `d` remove), `n` new, `s` shell, `u` sudo on/off, `g` groups, `w` password, `l` lock/unlock (stops key logins too), `d` delete. You can't lock, delete or take sudo from yourself, nor remove your own last key.

```sh
tuimgmt user add anna --sudo --key "$(cat anna.pub)"   # prints the generated password once
tuimgmt user key-add anna bob.pub        # a line, a .pub file or - for stdin
tuimgmt user keys anna
tuimgmt user lock anna
```

**SFTP-only** (`f` on a site user, or `tuimgmt sftp on|off <user>`, `tuimgmt sftp list`): SSH logins of that user then only give SFTP, locked into its `htdocs`, with no shell and no port forwarding. Members of the group `tuimgmt-sftp` get `ChrootDirectory /srv/sftp/<user>` (`/etc/ssh/sshd_config.d/tuimgmt-sftp.conf`), and their `htdocs` is bind-mounted there. Files keep their owner, so sites and apps keep working. `tuimgmt-sftp.service` mounts the folders again at boot (`tuimgmt sftp mount`); a `htdocs` that is a symlink is never mounted. Add an SSH key (`enter`) or set a password (`w`), then: `sftp web1@server`. It isn't available for sudo users or users without sites.

## PHP and settings

PHP is optional. The **Settings** screen (0) installs it later (`i`: the latest, a chosen version, or `all`; several can be installed side by side, from PHP 8.3 on; the newest is the default for new sites) and removes versions no site uses (`x`). A PHP site moves to another version with `p` in Sites. Settings also has the Let's Encrypt email (`e`), the port range for new apps (`p`), automatic security updates (`a`), installing all updates with live output (`u`) and a reboot when one is needed (`R`).

Each site can get its own limits with `m` in Sites (or `tuimgmt site limits <domain> --upload 300 --memory 256 --rate 10`): the largest upload in MB (nginx and PHP), for PHP sites `memory_limit`, and the requests per second from one address (off by default; bursts of 4 times as many get through, the rest get a 429). Don't set `--rate` behind a CDN unless nginx's `real_ip` is set up: all its visitors would share one limit. Limits you don't name stay; without any option all go back to the defaults.

```sh
tuimgmt php install            # the latest; or: tuimgmt php install 8.3 8.4; or: tuimgmt php install all (8.3 and later)
tuimgmt site php shop.example.ch 8.4
tuimgmt php remove 8.5
tuimgmt settings email ops@example.ch
tuimgmt settings ports 9000 9099
tuimgmt settings auto-updates off
tuimgmt settings upgrade
```

## Data on another disk

When the system disk is small and the data is meant to live on a volume (say `/dev/sdb` mounted at `/mnt/data`), the folders that grow can move there, also on a server that is already in use: the site homes (`home`: `/home`), the MariaDB/MySQL files (`mysql`: `/var/lib/mysql`), PostgreSQL's (`postgresql`) and the backups and dumps (`backups`: `/var/backups/tuimgmt`). Settings (`d`) or:

```sh
tuimgmt storage move all /mnt/data --dry-run   # checks: another disk, enough space, not moved yet
tuimgmt storage move home mysql backups /mnt/data
tuimgmt storage list --size
tuimgmt storage clean all                       # once everything works: removes the old content
```

Each folder is copied to `<disk>/<name>` (`/mnt/data/home`, `/mnt/data/mysql`, …) with rsync and mounted back at its old path by a bind mount in `/etc/fstab`, so every path stays the same: nginx, Supervisor, the sites' `.env` and tuimgmt itself see no difference. The first copy runs while everything keeps running; for the second one, which only copies what changed since, the services that use the folder are stopped for a moment (Supervisor and PHP-FPM for `home`, the database server for `mysql`/`postgresql`) and started again afterwards. If a step fails, everything is put back as it was. The old content stays in `<path>.tuimgmt-old` (e.g. `/home.tuimgmt-old`) until `storage clean` (or Settings, `d`) removes it.

The fstab entries are `nofail`, so a missing disk doesn't stop the boot and the server stays reachable over SSH. The database servers and Supervisor get `RequiresMountsFor=` (drop-ins `tuimgmt-storage.conf`), so they don't start on an empty folder then. The empty mount point under `/home` keeps a copy of the admins' (sudo group) `~/.ssh`, so they can still log in when the disk is missing; keys added later aren't copied there.

## Moving a server off RunCloud

`tuimgmt import runcloud` moves the web apps of a server RunCloud manages (Ubuntu; nginx-rc, apache2-rc, php*rc) into tuimgmt's layout on the same machine. RunCloud keeps serving until one short cutover, and the cutover can be undone:

```
sudo tuimgmt import runcloud            # the plan: what goes where, what changes (only reads)
sudo tuimgmt import runcloud stage      # setup without nginx's package, PHP (+ the extensions RunCloud's PHP had),
                                        # files → /home/<user>/htdocs/<domain>, sites, certificates
sudo tuimgmt import runcloud check      # tuimgmt's nginx on 127.0.0.1:18080/18443 next to RunCloud's, both asked
sudo tuimgmt import runcloud cutover    # RunCloud stops, last sync, nginx + ufw installed, setup; rolled back if it fails
sudo tuimgmt import runcloud rollback   # back to RunCloud (files written since go back too)
sudo tuimgmt import runcloud cleanup    # for good: RunCloud's packages, folders, ACLs, users-rc, DB users for '%'
```

What to know:

- RunCloud apps with the same folder (a project with an app per domain) become one site with all their domains, one PHP pool and a certificate for each domain. A domain that doesn't point to the server stays on HTTP without holding up the others; the plan says which those are. (An app that isn't joined gets one certificate for all its domains, as usual: there, every one must point to the server.) `import runcloud skip <app|domain>…` leaves apps or single domains out, `unskip` takes them back in; both only before `stage`.
- RunCloud's `nginx-rc` conflicts with Ubuntu's `nginx`, and `runcloud-agent` needs `nginx-rc`. So `stage` downloads nginx and ufw (and, for a rollback, the RunCloud packages the cutover removes) to `/var/lib/tuimgmt/runcloud`, and unpacks nginx there only to test the configuration. Until the cutover, nginx isn't started, home folders keep their mode (RunCloud's web servers read them), and certbot uses RunCloud's challenge folder `/opt/RunCloud/letsencrypt`. That way HTTPS has no gap; the setup at the cutover points the renewals at `/var/www/acme`.
- PHP versions older than 8.3 become 8.3. Apps on the hybrid stack lose Apache, and with it `.htaccess`: the plan lists the lines beyond Laravel's standard ones that need an nginx equivalent (`tuimgmt site nginx`).
- The database stays where it is. Its user gets a twin for `localhost` with the same password, and MariaDB listens on 127.0.0.1 after the cutover. `cleanup` drops the `'%'` accounts.
- RunCloud's deploy key (`~/.ssh/id_rsa` → `/opt/RunCloud/.ssh/…`) becomes a file in `~/.ssh`. Crontabs, Supervisor programs and files in `/etc/nginx-rc/extra.d` are listed in the plan, not moved.
- Redis: `stage` leaves it alone. The cutover sets up tuimgmt's accounts but keeps the access the apps have (without an account, or with `requirepass`'s password), also through later setups. Then move the apps one by one: `tuimgmt site attach <domain> redis` writes `REDIS_URL` and `REDIS_PREFIX` into `.env`. Laravel needs `'url' => env('REDIS_URL')` (or `username` and `password`) in the Redis connections of `config/database.php`; with a new prefix it no longer sees jobs that wait under the old one, so let the queue run empty first. When all apps have an account: `tuimgmt settings redis shared off`.
- `cleanup` keeps the old logs and `/opt/RunCloud` in `/var/backups/tuimgmt/runcloud`.
- A RunCloud server with MySQL instead of MariaDB stays on MySQL: the setup is run for the server that is installed, and the app's database user gets its `localhost` account with the same password hash (asked for as hex, since `caching_sha2_password` hashes hold unprintable bytes) and grants. This path has unit tests only; it hasn't run on a real RunCloud server with MySQL yet.

## Integration tests

They run in Debian or Ubuntu containers with systemd (needs Docker). The version is the first argument: `12`, `13` (Debian), `24.04`, `26.04` (Ubuntu). The images are built from `test/Dockerfile` the first time (`test/image.sh`).

```
test/itest-all.sh 13            # everything below, with a summary (logs in /tmp/tuimgmt-itest-13-*.log)
test/itest-all.sh 24.04         # the same on Ubuntu 24.04
```

Or one at a time:

```
make build-all && test/itest.sh 13 --php && test/itest-sites.sh 13 && test/itest-certs.sh 13 && test/itest-fw.sh 13 && test/itest-db.sh 13 && test/itest-users.sh 13 && test/itest-settings.sh 13
test/itest-interrupt.sh 13       # setup killed in the middle of apt, then run again
test/itest-security.sh 13        # a site user's symlink attacks etc. (after itest.sh)
test/itest-edit.sh 13            # change names, www redirect, port (with Pebble)
test/itest-upgrade.sh 13         # upgrade from 4f2ba00 with `tuimgmt repair`: program names, grants, symlinks, locks, backups (after itest.sh --php)
test/itest-acme.sh 13            # upgrade from an older build: challenges move to /var/www/acme
test/itest-backup.sh 13          # backups, restore (also into another site), schedule, rsync copy (after itest.sh)
test/itest-restic.sh 13          # restic: local and sftp repository, incremental, failed source, fetch + restore, old snapshots (after itest.sh)
test/itest-storage.sh 13         # /home, MariaDB files and backups moved to another disk (loop-mounted ext4) and back (after itest.sh --php)
test/itest-pgredis.sh 13         # PostgreSQL and Redis: isolation between sites, backup, attach (after itest.sh)
test/itest-alerts.sh 13          # alerts to a test webhook: once per problem, resolved, retry (after itest.sh)
test/itest-fleet.sh 13           # tuimgmt status, tuimgmt-fleet over SSH: sudo rule, errors, the TUI in tmux (after itest.sh)
test/itest-tasks.sh 13           # scheduled tasks: user, folder, .env, timer, failure → alert (after itest.sh)
test/itest-auth.sh 13            # password protection and allowed IPs: 401/403/200, acme passes, users, off (after itest.sh)
test/itest-redirect.sh 13        # redirect sites: path kept/dropped, 301/302, no user, injection refused (after itest.sh)
test/itest.sh 12 && test/itest-sites.sh 12 && test/itest-certs.sh 12 && test/itest-fw.sh 12 && test/itest-db.sh 12 && test/itest-users.sh 12 && test/itest-settings.sh 12
```

`itest-certs.sh` starts Pebble (Let's Encrypt's test CA) in a container `tuimgmt-pebble` on the network `tuimgmt-net`; `TUIMGMT_ACME_SERVER` points certbot at it. Remove both afterwards with `docker rm -f tuimgmt-pebble; docker network rm tuimgmt-net`.

The RunCloud import: `test/itest-runcloud.sh 26.04` (copy, after `itest.sh 26.04`) and `test/itest-runcloud-cutover.sh 26.04` (stage to clean-up, in its own container `tuimgmt-itest-rc-<V>` with fake RunCloud packages).

GitHub runs `itest-all.sh` on all four versions (plus the MySQL tests on Ubuntu) every night, for every release tag and by hand: `.github/workflows/itest.yml` (`gh workflow run itest`).

The container is `tuimgmt-itest-<V>`; with `ITEST_NAME=<name>` every script uses that one instead, so several test runs can go on at the same time.

## Flags

`tuimgmt help` lists the commands; `tuimgmt <command>` without arguments shows how to use it.

| Flag | |
|---|---|
| `--dry-run` | show what would change, change nothing |
| `--dev` | no root/OS checks, implies `--dry-run`, state in a temp folder |
| `--force` | start on an OS that isn't Debian 12/13 or Ubuntu 24.04/26.04 |
| `--bootstrap` | open the setup wizard even if the server is set up |
| `--no-bootstrap` | don't open the wizard on a server that isn't set up |
| `--no-mouse` | leave the mouse to the terminal, for plain text selection |
| `--version` | print the version |

## Keys

`↑↓`/`jk` move · `enter` open · `esc` back to the menu · `tab` switch panel · `1`…`9`, `0` jump to a screen · `r` refresh · `?` all keys of the screen · `q` quit

The status bar shows the screen's most used keys that fit, only those that apply to the selected row. `?` lists all of them. `enter` on a row (or `space`, where `enter` already does something, as on Users) opens a menu of the row's actions: pick one with `↑↓` and `enter`, or press its letter.

Mouse: click a menu entry to open its screen, click a row of a list to select it and click it again to open it (like `enter`); the wheel scrolls the menu or the screen under the pointer. While tuimgmt has the mouse, hold `shift` (on macOS: `fn` or `option`, depending on the terminal) to select text, or start it with `--no-mouse`.

In the lists of Sites, Apps, Users, MariaDB and Logs, `/` filters: the list narrows with each key you type, `enter` keeps the filter, and `esc` clears it (a second `esc` goes back to the menu).

## License

MIT or Apache-2.0, at your option: see `LICENSE-MIT` and `LICENSE-APACHE`.
