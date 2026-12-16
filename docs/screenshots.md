# Screenshots

Taken from `tuimgmt` on Debian 13 in a terminal of 100×28 (it also works in 80×24). The test server has four sites: a Rust app behind nginx with PostgreSQL and Redis (shop), a Node.js app with Redis (api), a PHP site with a MariaDB database and a Laravel queue worker (blog), and a static site (docs).

## Dashboard

Server, services, what tuimgmt manages and pending updates. `s` reloads or restarts a service.

<img src="img/dashboard.png" width="836" alt="Dashboard">

## Sites

Each site's domain, HTTPS, type, user, app port and state; below them, the details of the selected site, here with its PostgreSQL database and Redis user. `n` adds a site, `a` adds a database or Redis to it, `h` gets a certificate, `b` opens its backups.

<img src="img/sites.png" width="836" alt="Sites">

## Backups of a site

`b` on the Sites screen: the site's files and database, made with `n`, restored with `f`. Settings `b` turns daily backups on.

<img src="img/backups.png" width="836" alt="Backups of a site">

## Apps

The Supervisor programs: the apps of the sites and a Laravel queue worker with two processes. `D` deploys a new build, `b` rolls back to the previous one, `v` edits the app's `.env`.

<img src="img/apps.png" width="836" alt="Apps">

## MariaDB

Databases made with their sites, with the users that may use them. `c` opens the SQL console.

<img src="img/mariadb.png" width="836" alt="MariaDB">

## SQL console

Read-only unless switched to write mode.

<img src="img/console.png" width="836" alt="SQL console">

## Logs: access log of a site

Following the access log of shop.example.com (`l` on the Sites screen).

<img src="img/accesslog.png" width="836" alt="Access log">

## Logs: statistics

`s` in an access log: status codes, IPs and paths of the last hour.

<img src="img/stats.png" width="836" alt="Access log statistics">

## Firewall

ufw's rules and the ports that listen. tuimgmt won't remove the rule for the SSH port you are connected through.

<img src="img/firewall.png" width="836" alt="Firewall">

## Settings

PHP versions, Let's Encrypt email, app port range, automatic updates, daily backups with their copies (another host, restic), PostgreSQL and Redis.

<img src="img/settings.png" width="836" alt="Settings">

## Making them again

Capture a screen with colours and render it as a PNG (needs Pillow and `fonts-jetbrains-mono`):

```sh
tmux new-session -d -s t -x 100 -y 28 'tuimgmt'   # navigate to the screen with tmux send-keys
tmux capture-pane -e -p -t t > docs/img/src/sites.ans
scripts/ansi2png.py docs/img/src/sites.ans docs/img/sites.png
```
