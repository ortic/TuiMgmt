# Screenshots
Captured from `tuimgmt` on Debian 13 in a terminal of 100×28 (it also works in 80×24). These are text, as the terminal shows them; colours are left out.

## Dashboard

Server, services, what tuimgmt manages and pending updates. `s` reloads or restarts a service.

```
 TuiMgmt c9a4e1e-dirty · Debian GNU/Linux 13 (trixie)
╭──────────────────╮╭──────────────────────────────────────────────────────────────────────────────╮
│ 1 Dashboard      ││ System                                                                       │
│ 2 Sites          ││   Host      web1                                                             │
│ 3 Apps           ││   OS        Debian GNU/Linux 13 (trixie)                                     │
│ 4 Logs           ││   Kernel    7.0.0-48-generic                                                 │
│ 5 Users          ││   Uptime    3h 10m                                                           │
│ 6 MariaDB        ││   Load      1.16 1.00 0.94 (4 CPUs)                                          │
│ 7 Firewall       ││   Memory    █░░░░░░░░░ 1.6 GiB / 19.5 GiB                                    │
│ 8 Fail2ban       ││   Disk /    ███████░░░ 318.6 GiB / 483.9 GiB                                 │
│ 9 Certificates   ││                                                                              │
│ 0 Settings       ││ Services                                                                     │
│                  ││   ● nginx            running                                                 │
│                  ││   ● Supervisor       running                                                 │
│                  ││   ● MariaDB          running                                                 │
│                  ││   ● fail2ban         running                                                 │
│                  ││   ● certbot renewal  waiting                                                 │
│                  ││   ● php8.6-fpm       running                                                 │
│                  ││   ● Firewall (ufw)   active                                                  │
│                  ││                                                                              │
│                  ││ Managed                                                                      │
│                  ││   4 sites · 3/3 apps running · 2 databases · 0 banned IPs                    │
│                  ││                                                                              │
│                  ││ Updates                                                                      │
│                  ││   5 packages can be upgraded · updated 10:58:40                              │
│                  ││                                                                              │
╰──────────────────╯╰──────────────────────────────────────────────────────────────────────────────╯
 ↑/k up • ↓/j down • enter open • tab switch panel • ? help • q quit
```

## Sites

A Rust app behind nginx (shop), a Node.js app (api), a PHP site (blog) and a static one (docs).

```
 TuiMgmt c9a4e1e-dirty · Debian GNU/Linux 13 (trixie)
╭──────────────────╮╭──────────────────────────────────────────────────────────────────────────────╮
│ 1 Dashboard      ││ Sites                                                                        │
│ 2 Sites          ││ DOMAIN                    ON  HTTPS   TYPE      USER       APP / PHP         │
│ 3 Apps           ││ api.example.com           on  –       proxy     api        :8001 RUNNING     │
│ 4 Logs           ││ blog.example.com          on  –       php       blog       PHP 8.6           │
│ 5 Users          ││ docs.example.com          on  –       static    docs                         │
│ 6 MariaDB        ││ shop.example.com          on  –       proxy     shop       :8000 RUNNING     │
│ 7 Firewall       ││                                                                              │
│ 8 Fail2ban       ││ Folder    /home/api/htdocs/api.example.com                                   │
│ 9 Certificates   ││ HTTPS     off (h to get a certificate)                                       │
│ 0 Settings       ││ App       127.0.0.1:8001, program api-example-com (see Apps)                 │
│                  ││ Logs      /var/log/nginx/api.example.com.{access,error}.log                  │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
╰──────────────────╯╰──────────────────────────────────────────────────────────────────────────────╯
 ↑↓ select • n new • e enable/disable • h HTTPS • c change • l/L access/error log • p PHP version •…
```

## Apps

The Supervisor programs: the apps of the sites and a Laravel queue worker with two processes.

```
 TuiMgmt c9a4e1e-dirty · Debian GNU/Linux 13 (trixie)
╭──────────────────╮╭──────────────────────────────────────────────────────────────────────────────╮
│ 1 Dashboard      ││ Apps (Supervisor)                                                            │
│ 2 Sites          ││ NAME               STATE    PORT  SITE                                       │
│ 3 Apps           ││ api-example-com    RUNNING  8001  api.example.com    pid 16772, 0:00:31      │
│ 4 Logs           ││ blog-example-com-… RUNNING        blog.example.com   pid 16804, 0:00:31      │
│ 5 Users          ││ shop-example-com   RUNNING  8000  shop.example.com   pid 16737, 0:00:34      │
│ 6 MariaDB        ││                                                                              │
│ 7 Firewall       ││ Command   /usr/bin/node /home/api/htdocs/api.example.com/app/server.js       │
│ 8 Fail2ban       ││ User      api                                                                │
│ 9 Certificates   ││ Env       /home/api/htdocs/api.example.com/.env (v to edit)                  │
│ 0 Settings       ││ Logs      /var/log/supervisor/api-example-com.out.log, /var/log/supervisor/… │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
╰──────────────────╯╰──────────────────────────────────────────────────────────────────────────────╯
 ↑↓ select • s start • x stop • t restart • D deploy • v .env • l/o stderr/stdout • A restart all •…
```

## MariaDB

Databases made with their sites, with the users that may use them. `c` opens the SQL console.

```
 TuiMgmt c9a4e1e-dirty · Debian GNU/Linux 13 (trixie)
╭──────────────────╮╭──────────────────────────────────────────────────────────────────────────────╮
│ 1 Dashboard      ││ MariaDB  Databases | Users  (v switches)                                     │
│ 2 Sites          ││ DATABASE                 SIZE       TABLES USERS                             │
│ 3 Apps           ││ blog_example_com         0 B        0      blog_example_com@localhost        │
│ 4 Logs           ││ shop_example_com         0 B        0      shop_example_com@localhost        │
│ 5 Users          ││                                                                              │
│ 6 MariaDB        ││                                                                              │
│ 7 Firewall       ││                                                                              │
│ 8 Fail2ban       ││                                                                              │
│ 9 Certificates   ││                                                                              │
│ 0 Settings       ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
╰──────────────────╯╰──────────────────────────────────────────────────────────────────────────────╯
 ↑↓ select • v databases/users • n new • c SQL console • p dump • i import • / filter • d delete • …
```

## Logs: access log of a site

Following the access log of shop.example.com (`l` on the Sites screen).

```
 TuiMgmt c9a4e1e-dirty · Debian GNU/Linux 13 (trixie)
╭──────────────────╮╭──────────────────────────────────────────────────────────────────────────────╮
│ 1 Dashboard      ││ Sites · shop.example.com access  /var/log/nginx/shop.example.com.access.log  │
│ 2 Sites          ││ ● following                                                                  │
│ 3 Apps           ││ 127.0.0.1 - - [16/Dec/2026:10:58:30 +0000] "GET / HTTP/1.1" 200 55 "-" "cur… │
│ 4 Logs           ││ 127.0.0.1 - - [16/Dec/2026:10:58:30 +0000] "GET /missing HTTP/1.1" 200 55 "… │
│ 5 Users          ││ 127.0.0.1 - - [16/Dec/2026:10:58:30 +0000] "GET / HTTP/1.1" 200 55 "-" "cur… │
│ 6 MariaDB        ││ 127.0.0.1 - - [16/Dec/2026:10:58:30 +0000] "GET /missing HTTP/1.1" 200 55 "… │
│ 7 Firewall       ││ 127.0.0.1 - - [16/Dec/2026:10:58:30 +0000] "GET / HTTP/1.1" 200 55 "-" "cur… │
│ 8 Fail2ban       ││ 127.0.0.1 - - [16/Dec/2026:10:58:30 +0000] "GET /missing HTTP/1.1" 200 55 "… │
│ 9 Certificates   ││                                                                              │
│ 0 Settings       ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││ 6 lines                                                                      │
╰──────────────────╯╰──────────────────────────────────────────────────────────────────────────────╯
 ↑↓ select • pgup/pgdn page • g/G top/end • space follow/pause • / n N search • f filter • t time r…
```

## Logs: statistics

`s` in an access log: status codes, IPs and paths of the last hour.

```
 TuiMgmt c9a4e1e-dirty · Debian GNU/Linux 13 (trixie)
╭──────────────────╮╭──────────────────────────────────────────────────────────────────────────────╮
│ 1 Dashboard      ││ Sites · shop.example.com access  /var/log/nginx/shop.example.com.access.log  │
│ 2 Sites          ││ ● following                                                                  │
│ 3 Apps           ││ Last hour: 6 requests (of the 6 lines loaded)                                │
│ 4 Logs           ││                                                                              │
│ 5 Users          ││ Status codes                                                                 │
│ 6 MariaDB        ││        6  200                                                                │
│ 7 Firewall       ││                                                                              │
│ 8 Fail2ban       ││ Top IPs                                                                      │
│ 9 Certificates   ││        6  127.0.0.1                                                          │
│ 0 Settings       ││                                                                              │
│                  ││ Top paths                                                                    │
│                  ││        3  /                                                                  │
│                  ││        3  /missing                                                           │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││                                                                              │
│                  ││ 6 lines                                                                      │
╰──────────────────╯╰──────────────────────────────────────────────────────────────────────────────╯
 s stats • esc back • esc menu • tab switch panel • ? help • q quit
```
