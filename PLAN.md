# TuiMgmt – Plan

A terminal UI (TUI) for managing **one** Debian server over SSH. When it starts for the first time it installs the web stack: nginx, Supervisor, certbot, ufw and fail2ban, MariaDB (on by default) and PostgreSQL/Redis if chosen, plus PHP-FPM if you want it. After that it opens a simple keyboard-driven interface for **sites, apps (Supervisor), logs, users, MariaDB, firewall, fail2ban and certificates**.

Most web apps will be **Rust binaries** behind nginx as a **reverse proxy**. PHP is optional.

---

## 0. Decisions

| Topic | Decision |
|---|---|
| Language | **Go** with [Bubble Tea](https://github.com/charmbracelet/bubbletea), Bubbles and Lip Gloss. One static binary, nothing else to install on the server |
| How it is started | `ssh -t server sudo tuimgmt`. No daemon and no open port; it uses SSH authentication |
| Scope | **One server**, the one it runs on. `tuimgmt-fleet` on the admin's computer only lists servers and opens their TUI over SSH (section 31) |
| Privileges | Runs as root (via sudo) and refuses to start otherwise |
| Target OS | Debian 12 (bookworm) and Debian 13 (trixie); Ubuntu 24.04 (noble) and 26.04 (resolute), amd64 + arm64. Not Ubuntu 22.04: its nginx 1.18 has no `ssl_reject_handshake` |
| Database | **MariaDB** from Debian (optional since 2026-12-17; PostgreSQL instead or as well) |
| PHP | **Optional** (off by default). If chosen: the **latest** PHP version from the [sury.org](https://packages.sury.org/php/) repo (8.5 at the moment). It can also be installed later from the TUI |
| Main site type | **Reverse proxy** to an app (usually Rust) that Supervisor runs on `127.0.0.1:<port>` |
| Security tools | **certbot, ufw and fail2ban** are installed in the first version, and each has its own screen in the TUI |
| Where sites live | **In the home folder**: `/home/<user>/htdocs/<domain>/` |
| State | `/etc/tuimgmt/` (config + `state.json`), audit log `/var/log/tuimgmt.log` |
| Source of truth | **The files on the server** (nginx confs, Supervisor confs, pools). The tool reads them back and marks its own files with a header comment, so changes made by hand are not overwritten without a warning |

---

## 1. Project setup

- [x] `go mod init`, folder layout (packages are added with their milestone):
  ```
  cmd/tuimgmt/          main.go (flags: --version, --dry-run, --bootstrap, --no-bootstrap)
  internal/sys/         command runner (real, dry-run, fake for tests), safe file writer with backup, OS/root checks
  internal/bootstrap/   first-start installer
  internal/sites/       site model: domain, user, type, app, PHP; folder layout under /home
  internal/nginx/       vhost templates, enable/disable, nginx -t
  internal/supervisor/  programs (conf.d + XML-RPC socket / supervisorctl)
  internal/phpfpm/      optional: PHP install, pool per site
  internal/mariadb/     databases, users, grants, dump/import
  internal/users/       Linux users, SSH keys
  internal/logs/        log sources, tail/follow, search
  internal/certs/       certbot
  internal/firewall/    ufw
  internal/fail2ban/    fail2ban-client
  internal/ui/          Bubble Tea app, screens, shared components
  templates/            embedded text/template files (go:embed)
  ```
- [x] Makefile: static builds (`CGO_ENABLED=0`) for linux/amd64 and linux/arm64, `make test`, `make lint`
- [x] Linting (`go vet`, gofmt, staticcheck, govulncheck), `go test ./...`
- [x] README: install, usage, screenshots (text captures, `docs/screenshots.md`)

## 2. Core / system layer

- [x] `Runner` interface with three implementations: real, dry-run (only logs) and fake (for tests)
- [x] Never build shell strings. Commands always get an argv list, so domain or user names can't inject anything
- [x] Input validation: domain names, Linux user names, DB names, ports, paths (must stay inside the allowed folders)
- [x] Safe file writes: temp file + `rename`. The previous version is kept in `/var/backups/tuimgmt/<timestamp>/…`
- [x] Config changes are transactions: write → check (`nginx -t`, `php-fpm -t`, `supervisorctl reread`) → reload. **If the check fails, the backup is restored**
- [x] Audit log: time, SSH user (`SUDO_USER`, `SSH_CLIENT`), action, result
- [x] OS detection (`/etc/os-release`), root check
- [x] Lock file (`/run/tuimgmt.lock`) so two sessions can't change things at the same time
- [x] Port allocation for apps: next free port in a range (default 8000–8999), checked against the ports in use (`ss -ltn`) and the ones already given to apps

## 3. First start: bootstrap

Runs when `/etc/tuimgmt/state.json` is missing (or with `--bootstrap`). A wizard in the TUI with progress and the apt output live.

- [x] Pre-checks: root, supported Debian version, apt reachable, free disk space, ports 80/443 free (e.g. no Apache)
- [x] Wizard:
  - [x] Always installed: nginx, Supervisor, certbot (+ python3-certbot-nginx), ufw, fail2ban
  - [x] Checkboxes for MariaDB (on), PostgreSQL, Redis; filled in from what the server has when run again
  - [x] Checkbox **PHP** (off by default): adds the sury repo and installs the latest `phpX.Y-fpm` with the usual extensions (`cli mysql curl gd intl mbstring xml zip bcmath opcache`) + composer
  - [x] Checkboxes: unattended-upgrades (on), email address for Let's Encrypt
  - [x] Shows the current SSH port and warns before ufw is turned on, so you can't lock yourself out
- [x] Also without the TUI: `tuimgmt setup --yes [--php] [--no-firewall] [--no-auto-updates] [--email …]`
- [x] `apt-get update` + `DEBIAN_FRONTEND=noninteractive apt-get install -y …`, streamed into the UI
- [x] nginx: remove the `default` site; add `conf.d/tuimgmt.conf` (only directives nginx.conf doesn't set already; Debian 13 sets server_tokens) (server_tokens off, gzip, proxy defaults, websocket `map`), plus a catch-all default server that returns 444
- [x] MariaDB: like `mysql_secure_installation` (no anonymous users, no test DB, root only via unix_socket), bind to 127.0.0.1
- [x] Supervisor: enabled, `conf.d` included
- [x] ufw: allow the SSH port (detected from `sshd -T`), 80 and 443; deny everything else incoming; enable
- [x] fail2ban: `jail.d/tuimgmt.conf` with `sshd`, `nginx-http-auth` and `tuimgmt-probes`; backend systemd
- [x] certbot: check that the renewal timer is active
- [x] PHP (if chosen): keeps the default `www` pool (PHP-FPM won't start without a pool); sites get their own pools in M3
- [x] `systemctl enable --now` for all services
- [x] Write `state.json` (versions, choices, date)
- [x] Idempotent: a second run on a half-installed server finishes the job and doesn't touch what is already correct
- [x] Summary screen at the end (versions, open ports, next steps)

## 4. TUI shell (navigation and shared components)

- [x] Layout: sidebar menu, main panel, status bar with key hints (most used first, cut to fit, only what the selected row can do; `?` lists all keys of the screen; action menu on `enter`/`space`)
  - Menu: **Dashboard, Sites, Apps, Logs, Users, MariaDB, Firewall, Fail2ban, Certificates, Settings**
- [x] Keys: `↑↓/jk` move, `enter` open, `esc` back, `/` filter (Sites, Apps, Users, MariaDB, Logs), `n` new, `e`/`c` edit, `d` delete, `r` refresh, `?` help, `q` quit
- [x] Shared components: table, list filter (`listFilter`), form (text, select, checkbox, password) with validation, confirm dialog (for destructive actions you type the name), messages, spinner, scrollable viewport
- [x] Works in 80×24 and adapts when the window is resized; works in a plain SSH terminal (16-color fallback, `NO_COLOR`)
- [x] Long jobs run in a goroutine and report back via `tea.Msg`; the UI never freezes
- [x] **Dashboard** (read-only): hostname, OS, kernel, uptime, load, RAM, swap, disk; status of the services (nginx, supervisor, mariadb, php-fpm if installed, ufw, fail2ban, certbot timer); pending apt updates, reboot required; refreshes every 5 s; scrolls on small terminals
- [x] Dashboard: numbers of sites, apps (running), DBs, banned IPs; certificates that expire within 14 days
- [x] Dashboard: restart/reload/start/stop of services (`s`: choose an installed unit and an action; `nginx -t` / `php-fpmX.Y -t` run first, reload is `systemctl reload-or-restart`)

## 5. Sites (nginx)

Folder layout per site:
```
/home/<user>/htdocs/<domain>/
├── app/        Rust binary (or other app), e.g. app/<name>
├── public/     static files (served by nginx directly, optional) / PHP docroot
└── .env        environment of the app (mode 600)
```

- [x] List all sites: domain, enabled, type, user, upstream port + app state / PHP version, details of the selected one. Sites the tool didn't create are shown as "unmanaged" (only enable/disable)
- [x] List: HTTPS days left
- [x] Create site form:
  - [x] Primary domain + aliases
  - [x] Option to redirect www ↔ non-www (any name of the site as target; certbot's challenges are exempt)
  - [x] Type:
    - [x] **Reverse proxy / app** (default): proxies to `127.0.0.1:<port>` (next free port of 8000–8999); creates the Supervisor program (see 6)
    - [x] **Static**: serves `public/`
    - [x] **PHP** (only if PHP is installed): own PHP-FPM pool per site (`/run/php/<site>.sock`, ondemand, open_basedir), Laravel-style `try_files`
  - [x] System user (new or existing, user name suggested from the domain); new users get no login shell; home 750, www-data joins the user's group to read `public/`
  - [x] Optional: create a MariaDB database + user at the same time and write `DATABASE_URL` into `.env` (M6); deleting the site can drop both
  - [x] Optional: get a certificate right away
- [x] Reverse proxy template: `proxy_pass`, `Host`, `X-Real-IP`, `X-Forwarded-For/Proto`, websocket upgrade, timeout; optional static path served from `public/`; `/.well-known/acme-challenge/` from `public/` for certbot; dot files (`.env`, `.git`) denied
- [x] Other templates: static, PHP; separate access/error logs per site
- [x] HTTP→HTTPS redirect
- [x] Change a site (`c`, `tuimgmt site edit`): other names (HTTPS: certificate extended), redirect, app port (app restarted), static path. Domain, user and type stay — `test/itest-edit.sh 12|13`
- [x] Own nginx directives per site instead of editing the raw config (`x`, `tuimgmt site nginx`): `/etc/nginx/tuimgmt/custom/<domain>/site.conf`, included in the serving server block, checked with nginx -t and rolled back; the site stays managed
- [x] Enable / disable (symlink in `sites-enabled`)
- [x] Delete site (nginx config, Supervisor program, pool); asks separately whether to delete the files and the user (refused while the user has other sites); the domain must be typed to confirm
- [x] Delete: also the certificate
- [x] Every change: write → `nginx -t` / `php-fpmX.Y -t` → reload, or roll back on error
- [x] Also without the TUI: `tuimgmt site list|add|rm|enable|disable`

## 6. Apps (Supervisor)

An app is a Supervisor program, usually the Rust binary of a site.

- [x] List programs: name, state (RUNNING, STOPPED, FATAL, …), port, site, pid, uptime; refreshes every 5 s (`supervisorctl status`; XML-RPC not needed so far)
- [x] Start / stop / restart a program (all of its processes)
- [x] Restart all apps at once (`A`)
- [x] Create program: **Rust app** preset with the site (binary `app/<name>`, `PORT`, `HOME`, `USER`, `.env` in the environment); generic program (name, user, command, directory, processes) on the Apps screen
- [x] Edit program (`e`, `tuimgmt app edit`: command, directory, user, processes, stop wait); presets Node app (`site add --node`, starts once app/server.js is there) and Laravel queue worker (`tuimgmt app queue <php site>`, removed with its site)
- [x] Write `/etc/supervisor/conf.d/<name>.conf` (mode 600, it holds the environment) → `supervisorctl reread && update`; rolled back if reread fails
- [x] A program whose binary isn't there yet gets `autostart=false`; the first deploy turns it on
- [x] **Deploy helper**: copies the uploaded binary (any path, default `app/<bin>.new`) into place, keeps `<bin>.prev`, restarts, waits for RUNNING and checks the health path (< 500); **rolls back** to `.prev` otherwise. Also `tuimgmt app deploy <name> <file>`
- [x] Edit `.env` of an app in `$EDITOR` (or editor/nano/vim/vi), then the config is rewritten and the app restarted
- [x] Delete program (stops it first; type the name to confirm)
- [x] View stdout/stderr (last 200 lines); FATAL/BACKOFF state shown with a hint to the error log

## 7. Logs

- [x] Sources (only those that exist): nginx global + per site (access/error), app stdout/stderr per program, Supervisor, MariaDB (file or `journalctl -u mariadb`), PHP-FPM, fail2ban, certbot, ufw (`/var/log/ufw.log` or the kernel journal), SSH logins (`journalctl _COMM=sshd/sshd-session/sshd-auth`), tuimgmt audit log, syslog, the whole journal
- [x] Viewer: last 2000 lines, **follow** (polls every second, survives rotation and truncation), pause (space; scrolling pauses, `G` follows again), scroll, search with highlighting (`/`, `n`/`N`), filter (`f`), errors/warnings only (`e`), wrap on/off (`w`)
- [x] Reads big files from the end instead of loading them into memory (at most 32 MiB back, 4 MiB per poll); older rotated files incl. `.gz` with `[` / `]`
- [x] Highlighting: HTTP 4xx/5xx, `error`/`warn`, fail2ban bans/unbans, SSH logins; escape sequences and control characters in log lines are neutralised
- [x] Access log statistics (`s`): top IPs, paths, status codes in the last hour (of the loaded lines)
- [x] Sites (`l`/`L`) and Apps (`l`/`o`) open their logs in the viewer
- [x] `journalctl -u <unit>` for any unit (`u` in the list)
- [x] Picking a time range (`t`: 1h, 2d, today, yesterday, 10:00..11:30, 2026-12-16 08:00..; journalctl gets --since/--until, files are filtered by the times in their lines)

## 8. Users

- [x] List users with UID 1000–59999: shell, home, groups, sudo, number of SSH keys, password set or not, sites they own, locked or not
- [x] Create user (`useradd --create-home`, shell from /etc/shells or nologin, optional `sudo` group, optional first SSH key, generated password shown once or none); home mode 750
- [x] SSH keys (`~/.ssh/authorized_keys`): list with type, bits, SHA256 fingerprint, comment, options; add (parsed and checked in Go: type matches the data, RSA ≥ 2048 bits, no duplicates), remove; 700/600. Read and written **as the user** (`runuser`), so a symlink can't make root read or overwrite another file; comments and unknown lines are kept
- [x] Set/reset password (`chpasswd` over stdin), lock/unlock (`usermod --lock --expiredate 1`: also stops key logins), change shell, sudo on/off, groups
- [x] Delete user (refused while they own sites: delete those with their user in Sites); with or without home
- [x] **Lockout protection**: the person running tuimgmt (`SUDO_USER`) can't delete, lock, take sudo or the shell from themselves or remove their own last SSH key
- [x] Also without the TUI: `tuimgmt user list|add|rm|passwd|lock|unlock|shell|sudo|groups|keys|key-add|key-rm`
- [x] The setup installs `sudo` (minimal images lack it)
- [x] Optional: SFTP-only user (chroot) for one site: `f` in Users / `tuimgmt sftp on|off`; group tuimgmt-sftp, chroot /srv/sftp/<user> with htdocs bind-mounted (never through a symlink), boot unit tuimgmt-sftp.service

## 9. MariaDB

- [x] Connects as root over the unix socket (no stored root password)
- [x] Databases: list (size, number of tables), create (`utf8mb4`, `utf8mb4_unicode_ci`), drop (type the name to confirm); optionally with a user of the same name
- [x] Users: list (`user@host`), create with a generated password (shown once), change password, drop
- [x] Grants: all rights on one DB or read-only (`SELECT, SHOW VIEW`); list; revoke. Custom grants: not planned
- [x] Dump (`mariadb-dump --single-transaction --routines --triggers --events`) to `/var/backups/tuimgmt/db/<db>-<date>.sql.gz`
- [x] Import `.sql` / `.sql.gz` into a DB (defaults to the newest dump). Progress: not shown (spinner only)
- [x] Optional: small query console (`c`, `tuimgmt db query`): read-only by default (SELECT/SHOW/DESCRIBE/EXPLAIN/WITH, one statement, read-only transaction rolled back, 30 s); ctrl+t write mode, audited with passwords masked; client in --sandbox
- [x] Names are checked against `^[A-Za-z0-9_]{1,64}$` and quoted, strings escaped; SQL with passwords goes in over stdin (never in `ps`), passwords are masked in logs and the audit log
- [x] Also without the TUI: `tuimgmt db list|users|create|drop|dump|import|user-add|passwd|user-rm|grant|revoke`

## 10. Firewall (ufw)

- [x] Status (active/off, default policies) and the rules as `ufw status numbered` shows them (v4/v6, action colored, comment)
- [x] Add a rule: allow/deny/limit/reject, port or range, tcp/udp/any, from (IP/CIDR or anywhere), comment
- [x] Delete a rule (checked against a fresh `ufw status`, so a shifted number can't delete the wrong rule); turn ufw on / off
- [x] **Lockout protection**: deleting the last rule that lets SSH in (for this session's address, or IPv4 from anywhere when unknown) is refused; deny/reject rules hitting the SSH port for you are refused; turning ufw on always allows the SSH ports first
- [x] Listening ports (`ss -ltnp`): open / restricted / blocked / local
- [x] Also without the TUI: `tuimgmt fw list|allow|deny|limit|reject|rm|enable|disable`

## 11. Certificates (certbot)

- [x] List certificates (`certbot certificates`): name, days left (yellow under 14, red under 7), expiry date, domains, which site uses it, status
- [x] Request a certificate for a site (`certbot certonly --webroot`, cert name = domain, all names of the site); before that, check that each domain resolves to an address of this server (can be skipped for NAT/proxies)
- [x] Renew one (`certbot renew --cert-name`, only if due) and test the renewal (`--dry-run`)
- [x] Renew all at once (`A`, `tuimgmt cert renew --all`); force a renewal (`F`, `--force`)
- [x] Delete a certificate (type the name; a site using it goes back to HTTP first). Revoking: not planned
- [x] Status of the renewal timer (`certbot.timer`) and its next run
- [x] Result of the last automatic renewal (certbot.service via systemd: time, ok/failed, its output from the journal when it failed); shown in Certificates, on the Dashboard when it failed and in `cert list`
- [x] After a certificate is issued: the site is served over HTTPS (HTTP/2), HTTP redirects with 301 except `/.well-known/acme-challenge/`; HSTS optional
- [x] Deploy hook `/etc/letsencrypt/renewal-hooks/deploy/tuimgmt-reload-nginx` reloads nginx after renewals (written by the setup and on every request)
- [x] Sites screen: HTTPS column with days left, `h` to get a certificate, renew it or turn HTTPS off; "HTTPS" checkbox when creating a site; deleting a site deletes its certificate
- [x] Also without the TUI: `tuimgmt site https|nohttps <domain>`, `site add --https`, `tuimgmt cert list|renew|test|rm`
- [x] nginx < 1.25.1 (Debian 12) gets `listen 443 ssl http2`, newer `http2 on;`
- [x] Dashboard: certificates that expire within 14 days

## 12. Fail2ban

- [x] Jails with their numbers: banned now, banned in total, failures now, what the jail does
- [x] Banned IPs per jail (enter); **unban** one, or an IP in all jails; ban an IP by hand (never your own or loopback)
- [x] Settings: bantime, findtime, maxretry, ignoreip, written to `jail.d/tuimgmt.conf` → `fail2ban-client --test` → reload, rolled back on failure; running the setup again keeps them
- [x] Turn jails on/off (sshd, nginx-http-auth, tuimgmt-probes, tuimgmt-agents, tuimgmt-attacks, nginx-limit-req, recidive)
- [x] `tuimgmt-probes`: bans who gets 404s for WordPress logins, phpMyAdmin, `.env`, `.git`, backups, Vite … (access logs; replaces `nginx-botsearch`, which only reads the error logs)
- [x] `tuimgmt-agents` (off by default): bans AI attack frameworks (ARTEX …) that name themselves in the user agent, after one request, for a week
- [x] `tuimgmt-attacks` (off by default): bans for what an address requests (`internal/attacks`): 4 kinds of attack in an hour, 50 missing paths in a minute with 2 kinds, 20 different attack requests of one kind in 10 minutes (also SQL injection in the user agent or referer), 30 missing PHP files in a minute with 1 kind, 40 forms refused with a 419 in a minute, or 20 different backups or WordPress folders in 10 minutes that all got the same page with a 200; `tuimgmt ban attacks` replays the logs without banning
- [x] Warns if the IP of the current SSH session is banned (u unbans it) or not in ignoreip
- [x] Also without the TUI: `tuimgmt ban list|ban|unban|settings`
- [x] Dashboard: number of banned IPs

## 13. Settings

- [x] Install PHP later (sury repo; the latest or a chosen version; several side by side, the newest is the default) and remove a version (refused while sites use it; purges `phpX.Y-*` and `/etc/php/X.Y`)
- [x] PHP 8.3 and later only (older versions are refused and not listed as available); install all of them at once: `all` in Settings `i`, `tuimgmt php install all|8.3 8.4`, setup `--php-versions 8.3,8.5|all`, wizard (space twice on PHP)
- [x] Move a PHP site to another installed version (Sites `p`, `tuimgmt site php`): the pool moves to the other FPM, same socket, short downtime; rolled back if `php-fpmX.Y -t` fails
- [x] Email for Let's Encrypt (also updates the certbot account), port range for new apps (kept in state.json; a setup run keeps both)
- [x] Limits per site (`m` in Sites, `tuimgmt site limits`): upload size (nginx `client_max_body_size` + PHP), PHP `memory_limit`, requests per second from one address (nginx `limit_req`); unset = the defaults, configs unchanged
- [x] unattended-upgrades on/off; run `apt-get dist-upgrade` with live output in the UI; show pending updates and whether a reboot is needed; reboot (type `reboot` to confirm)
- [x] Also without the TUI: `tuimgmt php list|install|remove`, `tuimgmt settings list|email|ports|auto-updates|upgrade`

## 14. Security

- [x] All input validated (see 2); commands only as argv, never through a shell
- [x] Destructive actions need an explicit confirmation (type the name); `--dry-run` shows what would be done
- [x] Generated passwords use `crypto/rand`; passwords go over stdin (never argv) and never into logs or the audit log; `--password -` reads from stdin
- [x] Files with secrets get mode 600 (`.env`, supervisor confs, state.json); a rollback keeps the old mode
- [x] Sites are isolated: own user, home 750, apps run as the site user, never as root; apps only listen on 127.0.0.1; nginx `disable_symlinks if_not_owner`
- [x] **Root never works through a site user's symlinks** (security review, M10): everything inside a user's folders (deploy, new site folders and starter files, deleting files, `.env` write-back, authorized_keys) runs as that user (`runuser`); `.env` is read with O_NOFOLLOW and owner check; the `.env` editor works on a private copy (like sudoedit)
- [x] SQL imports run with `mariadb --sandbox` (no shell escapes)
- [x] Admins (sudo members, you) never become site users nor get deleted with a site
- [x] The SSH client address is found also under `sudo` (parent processes' `SSH_CONNECTION`); with an unknown address the last SSH allow rule can't be deleted
- [x] Escape sequences from untrusted text (logs, key comments, command output) are neutralised
- [x] HTTP challenges come from the root-owned `/var/www/acme`, not a site's `public/` (certbot never writes into a user's folder); the setup migrates older sites (vhosts rewritten, renewal configs pointed there) — `test/itest-acme.sh` upgrades from an older build

## 15. Tests

- [x] Unit tests: validation, templates, parsers (`supervisorctl status`, `ufw status numbered`, `fail2ban-client status`, `certbot certificates`, `/etc/passwd`, os-release)
- [x] Tests with the fake `Runner`: each action produces the expected commands and files
- [x] UI tests for the main flows (own harness: keys in, view checked against the terminal size)
- [x] Integration tests in **Debian 12/13 and Ubuntu 24.04/26.04 containers with systemd** (Incus or a systemd Docker image): bootstrap from scratch, create a site with a small test app (a tiny Rust/Go HTTP server) and request it with curl, DB + user, ufw rule, fail2ban unban, user with SSH key, delete everything
- [x] Sites + apps: `test/itest-sites.sh 12|13` (proxy site, deploy v1/v2, broken build rolls back, static files, `.env` denied, static site, disable, PHP site, delete with user)
- [x] PHP + settings: `test/itest-settings.sh 12|13` (install PHP later, two versions, site switches and really runs the other version, removal refused while used, port range used by new apps, email, auto updates, setup keeps settings, upgrade)
- [x] Users: `test/itest-users.sh 12|13` (SSH login with the key, 700/600, sudo with the generated password, key add/remove, lock stops key logins, nologin, self-protection, symlinked authorized_keys doesn't touch /etc/shadow, users with sites aren't deleted)
- [x] MariaDB: `test/itest-db.sh 12|13` (grants, read-only can't write, revoke, passwd, dump/import round trip, site with `--db`, password not in `ps` or audit log)
- [x] Firewall + fail2ban: `test/itest-fw.sh 12|13` (rules, lockout refusals with a faked SSH_CONNECTION, off/on, ban/unban, settings incl. recidive, setup keeps them)
- [x] Certificates: `test/itest-certs.sh 12|13` against Pebble (Let's Encrypt's test CA) on a Docker network (`$TUIMGMT_ACME_SERVER`)
- [x] Bootstrap twice (idempotent) — `test/itest.sh 12|13 [--php]`
- [x] Interrupted setup (killed during dpkg), then run again: `test/itest-interrupt.sh 12|13`; the setup finishes a cut-off dpkg run first
- [x] Attacks by a site user: `test/itest-security.sh 12|13` (deploy and `.prev` symlinks to /etc/shadow and /etc/cron.d, `.env` symlink to another site's, new site folder symlinked to /etc, nginx symlink to another site's file, rm through a symlinked htdocs, SQL file with shell escapes, sudo user as site user)
- [x] Static checks: `make check` (go vet, gofmt, staticcheck, govulncheck); CI workflow on GitHub

## 16. Release and distribution

- [x] Release with binaries + checksums (`make release`; GitHub workflow on tags `v*`)
- [x] `install.sh` (downloads the right binary into `/usr/local/bin`, checks SHA256SUMS)
- [x] Optional `.deb` package (`scripts/mkdeb.sh` with dpkg-deb, part of `make release`; /usr/bin/tuimgmt, no dependencies)
- [x] Optional self-update (`tuimgmt update [--check] [--version v…]`: SHA256SUMS of the release, new binary must run, atomic rename; refused for the .deb binary)
- [x] Docs: SSH setup (`ssh -t host sudo tuimgmt`, or a host entry in `~/.ssh/config` with `RequestTTY yes` and `RemoteCommand sudo tuimgmt`)

## 17. Backups (after v1 plan)

- [x] Back up a site: folder as tar.gz made by the site user (symlinks stay links), database with mariadb-dump; `/var/backups/tuimgmt/sites/<domain>/<time>/`, root-only; no half backups on failure; one per second at most
- [x] Keep the newest N per site (default 7, `backup_keep` in state.json)
- [x] Daily schedule: `tuimgmt-backup.timer` (03:30 ± 30 min, Persistent), Settings `b` / `tuimgmt backup schedule on|off`; a failed run shows on the Dashboard
- [x] Restore files as the site user next to the site or in its place (old folder kept, app restarted); restore the database (import)
- [x] Sites `b`: list, back up now, restore; CLI `tuimgmt backup run|list|restore|schedule`
- [x] Restore into another site (`t`, `--to`): files as the target's user, the target keeps its `.env`, MariaDB definers rewritten to the target's user; the backup's own site may be gone
- [x] Tests: unit tests, `test/itest-backup.sh` (incl. a symlink to /etc/shadow in the site, folder mode after restore, keep, timer run)
- [x] Copy backups to another host: rsync over SSH with a key of its own, mirror after each daily run (`o` in Settings, `tuimgmt backup remote set|key|sync|off`); target validated against option injection; tested with sshd in the container
- [x] Optional restic target (encrypted, deduplicated): local folder, sftp, s3, rest; password and S3 keys in root-only files (never on argv); snapshot after the daily run with daily/weekly/monthly retention; `fetch` brings a backup of a snapshot back for the usual restore; Settings `s`, `tuimgmt backup restic …`; `test/itest-restic.sh` (local + sftp, wrong password, option injection)
- [x] restic incremental (2026-12-17): each site streamed into `restic backup --stdin` (uncompressed tar made by the site user, plain SQL dumps) instead of the tar.gz files; a snapshot of a failed source is forgotten; keep-last 3; `restic list`, `restic fetch <domain> <time>` rebuild a local backup; old snapshots still readable

## 18. PostgreSQL and Redis (optional, after v1 plan)

- [x] Install from Debian's packages: setup `--postgres` / `--redis`, Settings `P` / `K`, `tuimgmt settings postgres|redis on`; localhost only; Dashboard shows the services when installed
- [x] PostgreSQL per site: role + database it owns, `REVOKE ALL … FROM PUBLIC`, password only via stdin; `DATABASE_URL`; one database per site (MariaDB or PostgreSQL)
- [x] Redis per site: ACL user limited to `<name>:*` keys and channels, `-@dangerous` and no name-listing commands (`SCAN`, `RANDOMKEY`, `DBSIZE`, `PUBSUB CHANNELS/NUMSUB` would show other sites' key names); the setup updates an older ACL file; default user off; tuimgmt owns the ACL file (hashes only), admin password in a root-only file, passed via the environment; `REDIS_URL`, `REDIS_PREFIX`
- [x] Existing sites: `a` on Sites / `tuimgmt site attach <domain> mariadb|postgres|redis` (appends to `.env` as the site user, restarts a running app)
- [x] Backups: `pg_dump` into `pg.sql.gz`, restored as the site's role; delete with data drops database, role, Redis user and keys
- [x] Tests: unit tests, `test/itest-pgredis.sh` (cross-site access refused in both, FLUSHDB refused, no passwords in logs, setup idempotent)

- [x] MariaDB optional: setup `--no-mariadb` (kept out on later runs, `no_mariadb` in state.json) / `--mariadb`, Settings `M`, `tuimgmt settings mariadb on`; screens, CLI and site forms show only installed databases — `test/itest-nomariadb.sh`

## 19. Alerts (after v1 plan)

- [x] Check every 5 minutes (systemd timer): failed services, crashed apps, disk ≥ 90%, certificates < 10 days, failed daily backup
- [x] Webhook (json for Slack/Discord/Mattermost/Rocket.Chat, text for ntfy); only changes are sent (new problem, resolved); state saved only after a successful send, so a webhook that was down gets it later
- [x] URL with token in a root-only file, sent with net/http (never argv); a test message must succeed before anything is saved
- [x] Settings `w`, `tuimgmt alerts set|off|test|status|check`; `test/itest-alerts.sh` with a receiver in the container

## 20. Scheduled tasks (after v1 plan)

- [x] Per-site tasks as systemd timers (`tuimgmt-task-<site>--<name>`): run as the site user in its folder with `.env` loaded by the user's shell; no overlapping runs; output in the journal; metadata as a JSON comment in the unit
- [x] Schedules checked with `systemd-analyze calendar`; command escaped for the unit (`%`, `$`, quotes); Laravel scheduler preset
- [x] Sites `t` (n new, enter change, s run now, l output, e on/off, d delete), `tuimgmt task list|add|rm|run|log|enable|disable`; deleting a site removes its tasks; failed tasks are alerts
- [x] Tests: unit tests (escaping), `test/itest-tasks.sh` (timer fires, failure → alert, `.env` → /etc/shadow symlink doesn't leak)
- [x] Cron jobs of the site next to its tasks, `c` / `task adopt` moves one; `KillMode=process`, so `runInBackground` jobs survive (`repair` updates old units)

## 21. Password protection (after v1 plan)

- [x] HTTP basic auth per site: `/etc/nginx/tuimgmt/auth/<domain>.htpasswd` (root:www-data 0640, SHA-512 crypt via `openssl passwd -6 -stdin`); ACME challenges stay open
- [x] Sites `u`, `tuimgmt site auth <domain> list|add|rm|off`; last user removed → off; site delete removes the file
- [x] Allowed IPs per site (`site edit --allow`, Sites `c`): `allow …; deny all;`, with a password `satisfy any` (listed addresses skip it); validated with net/netip so nothing can be injected
- [x] Tests: unit tests, `test/itest-auth.sh`

## 22. Redirect sites (after v1 plan)

- [x] Site type `redirect`: `return 301|302 <target>[$request_uri]`; no user, folder, app, database, backups or tasks; HTTPS and allowed IPs work as for other sites
- [x] Target checked and normalized (`NormTarget`: http(s), host, path; no query, user, `$`, `;`, quotes), no redirect to the site's own names
- [x] Sites `n`/`c`, `site add --type redirect --target … [--drop-path] [--temporary]`, `site edit --target --drop-path yes|no --temporary yes|no`
- [x] Tests: unit tests, `test/itest-redirect.sh`

## 23. Review fixes (2026-12-16)

- [x] Sites whose names differ only in `.`/`-` get their own program and PHP pool; a port belongs to one site
- [x] Database grants escape `_`; nginx checks symlinks from the home on; dotfiles below a static path are blocked; fail2ban reloads for new sites
- [x] Deploy never changes the owner of a file through a symlinked folder; `.env` values with ` #`, ` ;`, quotes and backslashes reach the app as they are, or are refused
- [x] No time limit for changes; quitting while one runs asks first; TUI and CLI changes wait for each other
- [x] Backups are written to `<time>.partial` and renamed when complete
- [x] A site made again on its old folder gets the new DATABASE_URL; a removed name leaves the certificate; `site nginx --dry-run` writes nothing
- [x] `tuimgmt repair` (also part of the setup) brings older servers up to date: `test/itest-upgrade.sh 12|13`
- [x] `tuimgmt update` checks an Ed25519 signature of SHA256SUMS when `internal/selfupdate/release.pub` has a key
- [x] A PostgreSQL restore logs in with a temporary role that can only become the site's: functions in the dump could make themselves superuser before
- [ ] Make the release key and set the secret (`cmd/relsign`, see README)

## 24. Review of tasks, passwords, redirects, Redis (2026-12-16)

- [x] Redis: no `FUNCTION`, `SCRIPT FLUSH|KILL` for site users (a site could replace another's function)
- [x] Changes start from the site as it is on the server, not from the list of an open TUI (`Manager.current`, `merge`)
- [x] Tasks get `.env` as the app does (`tuimgmt env-run`), stay off when changed, follow the site's PHP version; deleting asks first
- [x] Password and allowed addresses work for redirects; the app doesn't see the password; the last user can't be removed; `--allow ""` is refused
- [x] Deleting a site goes on when certbot can't delete the certificate; its tasks go first

## 25. Import from RunCloud (started 2026-12-19)

Move a RunCloud server (Ubuntu, nginx-rc, apache2-rc, php*rc, distro MariaDB/Supervisor/fail2ban, firewalld) into tuimgmt's layout on the same machine. RunCloud keeps serving until a single cutover. First server: the one with `demo-app` (see `.agora/memory.md`). PHP versions older than `MinPHP` become MinPHP (8.2 → 8.3, accepted by the user).

- [x] `internal/runcloud`: scan web apps from `/etc/nginx-rc/conf.d/<app>*`, `/etc/php<XY>rc/fpm.d/<app>.conf`, `.env`; stack (hybrid/native/proxy/static), domains (preview `*.runcloud.link` dropped), certificates, limits, deploy key links, crontabs, `extra.d` files, Supervisor programs, `.htaccess` lines beyond Laravel's. Test data: the real server's configs
- [x] `tuimgmt import runcloud`: the plan (only reads)
- [x] `tuimgmt import runcloud copy [app…]`: files into `/home/<user>/htdocs/<domain>` as the user (rsync, again before the cutover syncs), deploy key link → file, `<dbuser>@localhost` with the password hash and grants of `@'%'`. Test: `test/itest-runcloud.sh V` after itest.sh
- [x] `stage`: tuimgmt's setup with `Options.Staged` (nginx-common instead of nginx, no ufw/MariaDB/fail2ban changes, nginx not started; policy-rc.d keeps dpkg from starting it), nginx/ufw downloaded for the cutover and the packages it removes for a rollback, nginx unpacked to test configs (`StageRunner` swaps the binary, skips nginx reloads and `chmod 750 /home/<user>`), PHP extensions RunCloud's PHP had (`PHPExtras`: imagick, redis, soap, …), ImageMagick's PDF policy kept; copy + sites (`s.DB` set when DB name = user)
- [x] `check`: tuimgmt's vhosts on 127.0.0.1:18080/18443 (staging main conf in /etc/nginx for relative includes), both servers asked per name
- [x] Certificates before the cutover via `/opt/RunCloud/letsencrypt` (StageRunner rewrites certbot's `-w`); `MigrateWebroots` moves them to /var/www/acme at the cutover's setup
- [x] `cutover`: records RunCloud's units, home modes, firewalld; stops RunCloud, last sync, sets aside `99-server.cnf` and `jail.local`, installs nginx/ufw (apt removes nginx-rc, runcloud-agent), chmod 750 homes, full setup, firewalld off, sites asked; automatic rollback on failure
- [x] `rollback`: files synced back, RunCloud's debs installed again, settings and modes restored, services as they were
- [x] `cleanup`: purge RunCloud's packages (+ firewalld), apt sources, set-aside files, /opt/RunCloud and logs → /var/backups/tuimgmt/runcloud, app folders, ACLs, users-rc, user runcloud, `'%'` DB users
- Tests: `test/itest-runcloud-cutover.sh V` (own container; fake RunCloud packages with the real relations from a local apt repo; covers a failing cutover). Not covered in a container: certificates through RunCloud's webroot (unit test of the rewrite only), firewalld.
- [x] Real server (the first server), 2026-12-20: backup in /root/runcloud-backup-20261220 (app.tar, DB dump, DB user, configs; DB + configs also in ~/backups on the dev env), stage, check (identical answers), cutover. Bug found: stopping firewalld stopped fail2ban (PartOf=firewalld.service) and ufw's rules → cutover now restarts both and checks them; the test runs a real firewalld
- [ ] Clean-up on the real server, once the site has run on tuimgmt for a while (rollback stays possible until then)
- [x] Second real server (the second server, Ubuntu 24.04, MariaDB 10.11, app second-app-test), 2026-12-21: backup in /root/runcloud-backup-20261221, stage, check, cutover. Found: Laravel's cached config (`bootstrap/cache/config.php`) held the old folder's paths → 500 under open_basedir; `CopyFiles` now removes such cache files after every sync. Site commands/TUI while staged failed on the missing nginx → `baseRunner` uses the StageRunner in phase staged
- [ ] Clean-up on the second server (rollback stays possible until then)
- [x] Apps with the same folder become one site with all their domains (`runcloud.Merge`; seen: 21 apps for one Laravel project); `import runcloud skip/unskip <app|domain>…`; the plan checks the names' DNS; the cutover asks every name, not only the first
- [x] One certificate per domain as a choice per site (`site https --per-domain`, Sites `h`): a name with wrong DNS stays on HTTP, the others get and renew theirs; joined RunCloud apps get it by themselves
---

## 26. MySQL as an alternative to MariaDB (2026-12-20)

- [x] `mariadb.Flavor` (MariaDB, MySQL): programs, service, conf folder, client safety options, console time limit, user query; detected from the installed server program (`mariadbd` first)
- [x] Ubuntu only (`mysql-server` from Ubuntu); `bootstrap.CheckDB` refuses it on Debian and next to an installed MariaDB (and the reverse)
- [x] Setup `--mysql`, wizard (space on the MariaDB row cycles MariaDB → MySQL → none on Ubuntu), `tuimgmt settings mysql on`, Settings `M` repairs whichever is installed
- [x] Imports and console with `--commands=OFF` (the client's shell, tee, source are off), `max_execution_time`; MySQL's `IDENTIFIED WITH … BY` and `SET PASSWORD = '…'` masked in logs
- [x] Backups (local and restic) with `mysqldump`; dashboard, logs, screen titles name MySQL
- [x] Tests: unit tests for both; `test/itest.sh 24.04|26.04 --mysql` + `itest-db.sh`, `itest-backup.sh`, `itest-restic.sh`
- [x] Settings `M` offers MariaDB or MySQL on Ubuntu when no server is installed
- [x] RunCloud import on a MySQL server: the installed server's client, hashes as hex (`print_identified_with_as_hex`), setup keeps the installed server. Unit tests only
- [x] Setup (and so the RunCloud cutover): MySQL whose `my.cnf` leads to `mariadb-common`'s file gets its own `mysql.cnf` back; otherwise it doesn't start once apt has removed that package (`test/itest-mysqlconf.sh`)
- [ ] RunCloud import against a real MySQL 8.0/8.4 (`test/itest-runcloud.sh 24.04` after `itest.sh 24.04 --mysql`: switch its `db()` helper and login check to `mysql`); where RunCloud puts its bind-address file on MySQL (`/etc/mysql/mysql.conf.d/99-server.cnf` is a guess)

## 27. Release 1.1 (2026-12-21)

- [x] Licence: MIT or Apache-2.0
- [x] `.github/workflows/itest.yml`: `itest-all.sh` on 12, 13, 24.04, 26.04 and the MySQL tests on Ubuntu, nightly, for tags, by hand
- [x] Found by its first run: a new PHP site answered 502 until the pool's socket was there (`reloadPool` waits for it); the restic size check depended on where restic cut the first chunk
- [x] `internal/sites/sites.go` split by topic
- [x] Tests: validate and postgres 100 %, runcloud's cutover/rollback/cleanup; `cmd/tuimgmt/classify_test.go` fails for a subcommand that is neither in `reads` nor takes the change lock
- [x] Audit log: `tuimgmt audit show [-n N] [--user U] [--grep TEXT] [--json]`, a record for every CLI change that writes none itself (arguments masked: `sys.MaskArgs`), logrotate (monthly, 12)
- [ ] Audit records without duration and origin (TUI/CLI): the line format would change

## 28. Data on another disk (2026-12-21)

- [x] `tuimgmt storage list|move|clean`, Settings `d`: /home, /var/lib/mysql, /var/lib/postgresql, /var/backups/tuimgmt copied to `<disk>/<name>` and bind-mounted back (fstab, `nofail`, `x-tuimgmt`), also on a server in use; services stopped only for the second rsync; undone on failure; old content in `<path>.tuimgmt-old` until `clean`
- [x] `RequiresMountsFor=` drop-ins for the database servers, Supervisor and the SFTP unit; the admins' `~/.ssh` stays in the empty /home mount point; SFTP chroots mounted again
- [ ] Moving a folder back to the system disk (by hand for now: see `test/itest-storage.sh`)

## 29. Guide for people and AI assistants (2026-12-21)

- [x] `tuimgmt help guide` (cmd/tuimgmt/guide.md, embedded): layout, rules, common commands
- [x] Pointer to it in the login banner (`/etc/update-motd.d/90-tuimgmt`, setup step and `repair`) and in the head of the vhosts and Supervisor programs

## 30. Docker apps (2026-12-21)

- [x] `tuimgmt settings docker on` / Settings `D`: `docker.io`, `/etc/docker/daemon.json` gets `"ip": "127.0.0.1"` (merged; Docker's rules bypass ufw)
- [x] App kind "Docker image" for proxy sites (`site add --docker <image>`, Sites form): Supervisor runs `tuimgmt docker-run <program>` as root → `docker run --rm --network host --init --log-driver none --security-opt no-new-privileges`; `.env` read as the site user, values via docker's environment (`-e KEY`); a container left by a KILL is removed first
- [x] Deploy from stdin (`docker save`), a file or a registry; previous image as `tuimgmt/<program>:prev`, health check, rollback on failure; `app rollback` swaps; `Remove` removes the container
- [x] Tests: `internal/docker`, `internal/supervisor/docker_test.go`, `test/itest-docker.sh V` (Docker inside the itest container)
- [ ] Volumes (only below the site folder, `--user` of the site) and their backups
- [ ] Containers in the Dashboard / audit (published ports not on 127.0.0.1, containers tuimgmt doesn't know); `docker image prune` in Settings
- [ ] Streaming a large image from stdin to `docker load` instead of reading it into memory
- [ ] Rootless Docker per site user

## 31. Several servers: tuimgmt-fleet (2026-12-23)

- [x] `tuimgmt status [--json]` (`internal/status`: the format, shared; certificates read from their files, because certbot's lock would get in the way of a renewal)
- [x] `cmd/tuimgmt-fleet`, a separate program for the admin's computer (Linux, macOS): list with details, search by site, add with a first try, remove, install, sudo rule for the status, shell, open; CLI `add|rm|list|status|open`
- [x] `internal/uikit`: colors and text helpers of both programs
- [x] Tests: `internal/fleet`, `internal/fleetui`, `test/itest-fleet.sh V`
- [ ] The same command on several servers (update, unban, SSH keys): one after the other, stop at the first failure, nothing destructive
- [ ] Moving or copying a site to another server (on top of the backups)
- [ ] Website: a section about it with a screenshot, once it is released

## Milestones

- [x] **M1 – Skeleton**: project setup, Runner, root/OS check, TUI shell with menu and dashboard (read-only)
- [x] **M2 – Bootstrap**: wizard + installation on a clean Debian 12/13 (incl. ufw, fail2ban, certbot, optional PHP), idempotent
- [x] **M3 – Sites + Apps**: reverse proxy sites with their own user, Supervisor programs, Rust deploy helper, enable/disable/delete, rollback
- [x] **M4 – Certificates**: certbot screen, HTTPS for sites
- [x] **M5 – Firewall + Fail2ban**: both screens with lockout protection
- [x] **M6 – MariaDB**: databases, users, grants, dump/import
- [x] **M7 – Logs**: viewer with follow/search
- [x] **M8 – Users**: Linux users + SSH keys
- [x] **M9 – PHP (optional) + Settings**
- [x] **M10 – Hardening & release**: security review, integration tests, release builds, docs
