# tuimgmt: how this server is managed

This server is managed by tuimgmt (https://github.com/ortic/TuiMgmt). It set up
nginx, Supervisor, certbot, ufw, fail2ban and the databases, and it owns their
configuration. This guide is for people and AI assistants working on the server.

## Rules

- Make changes with tuimgmt, not by editing its files. The nginx vhosts
  (/etc/nginx/sites-available/<domain>.conf) and Supervisor programs
  (/etc/supervisor/conf.d/*.conf) start with "# Managed by tuimgmt" and carry
  tuimgmt's metadata in a JSON comment ("# tuimgmt-site:", "# tuimgmt-app:").
  Edits by hand are overwritten, and a broken metadata line makes tuimgmt lose
  track of the site.
- Own nginx directives for a site go into /etc/nginx/tuimgmt/custom/<domain>/*.conf
  (or: tuimgmt site nginx <domain> --set file|-). They stay when tuimgmt rewrites
  the vhost; nginx -t checks them first.
- Every command runs as root (sudo). Most take --dry-run: run that first; it
  prints what would change and changes nothing.
- Commands that only read: status (the server at a glance, --json), site list, app list, cert list, fw list, ban list,
  user list, db list, backup list, storage list, settings list, audit show.
- Interactive use: sudo tuimgmt (the TUI; over SSH: ssh -t <server> sudo tuimgmt).
  From scripts and assistants, use the commands below.
- Each command without arguments prints its full usage: tuimgmt site, tuimgmt app, ...

## Layout

- A site lives in /home/<user>/htdocs/<domain>/ and belongs to its own Linux user:
  app/ (the app's binary or files), public/ (served by nginx), .env (settings
  and secrets of the app: DATABASE_URL etc.). The user is often the domain's
  first label.
- Site types: proxy (nginx passes requests to an app on 127.0.0.1:<port>, run by
  Supervisor as the site user with PORT and .env in its environment; the usual
  kind, mostly Rust binaries), php (PHP-FPM pool of its own), static, redirect.
- Supervisor program name: usually the domain with dots as dashes; tuimgmt app list
  shows the real one.
- Logs: /var/log/nginx/<domain>.access.log and .error.log,
  /var/log/supervisor/<program>.out.log and .err.log, /var/log/tuimgmt.log (audit).
- Backups: /var/backups/tuimgmt/sites/<domain>/; database dumps /var/backups/tuimgmt/db/.
- Certificates: Let's Encrypt via certbot, renewed by certbot.timer; challenges
  from /var/www/acme.
- tuimgmt's own state: /etc/tuimgmt/ (state.json, restic.pass: secret).
- Folders may be bind mounts from another disk (tuimgmt storage list): the
  paths above stay valid; don't unmount them.

## Common tasks

    tuimgmt site list
    tuimgmt site add --domain api.example.com [--type proxy|php|static|redirect] [--port 8001] [--health /health] [--db|--pg|--redis] [--https]
    tuimgmt site edit api.example.com --aliases www.api.example.com --port 8100
    tuimgmt site https api.example.com            # certificate (DNS must point here)
    tuimgmt site https --per-domain api.example.com  # one certificate for each domain of the site: one with wrong DNS stays on HTTP, the others work; run it again to get the missing ones
    tuimgmt site https --dns intern.example.com    # internal server: prints TXT records, waits until a person made them; renewed by hand (tuimgmt cert renew)
    tuimgmt site rm [--files] [--user] [--db] api.example.com

    tuimgmt app list
    tuimgmt app deploy <program> - < target/release/myapp   # new binary on stdin; checked, rolled back if it fails
    tuimgmt app restart <program>
    tuimgmt app rollback <program>

    tuimgmt db list
    tuimgmt db query <db> "select ..."             # read-only unless --write
    tuimgmt db dump <db>

    tuimgmt task add <domain> <name> --schedule daily --command "..."   # cron-like, as the site user
    tuimgmt task list                              # also the sites' cron jobs; task adopt makes one a task
    tuimgmt backup run <domain>|--all ; tuimgmt backup list ; tuimgmt backup restore <domain> <time> --files|--db [--to <other site>]
    tuimgmt cert list ; tuimgmt fw list ; tuimgmt ban list ; tuimgmt user list
    tuimgmt storage list ; tuimgmt audit show -n 20

After updating tuimgmt (sudo tuimgmt update), run sudo tuimgmt repair.
Full documentation: https://github.com/ortic/TuiMgmt#readme
