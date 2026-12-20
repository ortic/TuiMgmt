# When the server is lost

Backups on the server die with it. What you can get back depends on what you set up in Settings: an rsync copy on another host (`o`), a restic repository (`s`), or both. This page says what to keep elsewhere **now**, and how to restore later, on a new TuiMgmt server or on any machine without TuiMgmt.

## Keep these elsewhere now

The rsync copy is not encrypted: you only need a way to log in to the target host. The restic repository is encrypted, and the key is on the server. Without a copy of it, nobody can read the snapshots, you included.

| What | Where on the server | Needed for |
|---|---|---|
| restic password | `sudo tuimgmt backup restic password` (`/etc/tuimgmt/restic.pass`) | restic: **without it the snapshots are lost** |
| repository address, S3 keys | `/etc/tuimgmt/restic.env` | restic |
| SSH key TuiMgmt logs in with | `/root/.ssh/tuimgmt_backup` | `sftp:` repositories and the rsync copy, unless you can log in to the target with a key of your own |

Put them in a password manager. Then try a restore from your own computer once (see [Without TuiMgmt](#without-tuimgmt)). That shows you have everything you need.

What's in a backup: each site's folder, `.env` included (so the backup holds the app's secrets), and its database. Not in it: Redis data, nginx and Supervisor configuration, certificates, users. A new server gets those again when you add the sites.

## On a new TuiMgmt server

1. Install TuiMgmt and run the setup.
2. Add the sites again with the same domains (and their databases).
3. Bring the backups back:

**From restic:** put the old password back first, then connect the old repository:

```sh
sudo install -m 600 /dev/stdin /etc/tuimgmt/restic.pass   # paste the password, then ctrl-d
sudo tuimgmt backup restic set sftp:backup@nas.example.com:/srv/restic/web1
sudo tuimgmt backup restic list shop.example.com
sudo tuimgmt backup restic fetch shop.example.com 20261216-033012
sudo tuimgmt backup restore shop.example.com 20261216-033012 --files --replace --db
```

For `sftp:`, the target must accept the new server's key (`sudo tuimgmt backup remote key`), or put the old `/root/.ssh/tuimgmt_backup` back.

**From the rsync copy:** copy the site's folder back to `/var/backups/tuimgmt/sites/<domain>/` (root's, mode 700), then restore it as usual:

```sh
sudo rsync -a backup@nas.example.com:/srv/web1/shop.example.com/ /var/backups/tuimgmt/sites/shop.example.com/
sudo tuimgmt backup list
sudo tuimgmt backup restore shop.example.com 20261216-033012 --files --replace --db
```

Don't point the new server's rsync copy (`backup remote set`) at the old folder before that: it's a mirror and would remove the old backups there.

## Without TuiMgmt

Any machine with restic or rsync will do. Nothing in a backup needs TuiMgmt to be read.

**restic.** Each site has its own snapshots: `/<domain>.files.tar` (the folder as a plain tar) and `/<domain>.mariadb.sql` or `/<domain>.pg.sql` (a plain dump).

```sh
export RESTIC_REPOSITORY='sftp:backup@nas.example.com:/srv/restic/web1'   # or a folder, s3:…, rest:…
export RESTIC_PASSWORD_FILE=~/restic.pass
# S3 also: export AWS_ACCESS_KEY_ID=… AWS_SECRET_ACCESS_KEY=…

restic snapshots --tag tuimgmt-site
restic dump --path /shop.example.com.files.tar latest /shop.example.com.files.tar > files.tar
restic dump --path /shop.example.com.mariadb.sql latest /shop.example.com.mariadb.sql > db.sql
```

`--path` is needed with `latest`: without it, `latest` is the newest snapshot of any site. Use a snapshot ID from `restic snapshots` instead of `latest` for an older one.

**The rsync copy.** It holds `<domain>/<time>/files.tar.gz` and `db.sql.gz` (or `pg.sql.gz`):

```sh
rsync -a backup@nas.example.com:/srv/web1/shop.example.com/20261216-033012/ .
```

**Then** unpack the files and load the database. The dumps don't create the database, so make it first:

```sh
mkdir shop && tar xf files.tar -C shop           # tar xzf files.tar.gz for the rsync copy
mariadb -e 'CREATE DATABASE shop'
mariadb shop < db.sql                            # zcat db.sql.gz | mariadb shop
psql -d shop -f pg.sql                           # PostgreSQL: into an existing database
```

## Older restic snapshots

Repositories filled by versions before 2026-12-17 hold a tar.gz backup folder per snapshot (tag `tuimgmt`, not `tuimgmt-site`). `sudo tuimgmt backup restic fetch <snapshot> <domain> <time>` still brings one back. Without TuiMgmt, `restic restore <snapshot> --target out --include /var/backups/tuimgmt/sites/<domain>/<time>` gives the `files.tar.gz` and `db.sql.gz` from above, below `out/var/backups/tuimgmt/sites/`.
