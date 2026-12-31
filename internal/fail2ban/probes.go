package fail2ban

import "tuimgmt/internal/sys"

// ProbesJail bans who looks for WordPress, phpMyAdmin, Vite dev servers,
// secrets or backups that aren't there. fail2ban's own nginx-botsearch, which
// it replaces, reads the error logs, but nginx writes nothing there when an app
// or try_files answers 404.
const ProbesJail = "tuimgmt-probes"

const oldProbesJail = "nginx-botsearch"

// ProbesPath is the filter of ProbesJail.
const ProbesPath = "/etc/fail2ban/filter.d/" + ProbesJail + ".conf"

// JailNotes are longer remarks on a jail, for whoever looks at it.
var JailNotes = map[string]string{
	ProbesJail: "Counts requests for WordPress logins, phpMyAdmin, Vite's dev server, .env, .git, backups and the like that got a 404: 3 within 10 minutes ban the address from the web ports for 24 hours. " +
		"Behind a CDN or another proxy (Cloudflare …) turn it off in the settings, unless nginx's real_ip is set up: the logs have the proxy's address then, and banning that locks out all its visitors.",
	AttacksJail: "Bans an address for 24 hours that looked for 4 unrelated kinds of holes within an hour, or for 50 missing paths in a minute with 2 kinds among them, 20 different attack requests of any kind in 10 minutes, 30 missing PHP files in a minute with one kind, 40 forms in a minute that the site refused for their token (Laravel's 419: password guessing, SQL injection tools), or 20 different backups or WordPress folders in 10 minutes that all got the same page (apps that answer everything with a 200). " +
		"/var/log/tuimgmt-attacks.log says why; `tuimgmt ban attacks` shows whom it would have banned so far. Behind a CDN or another proxy leave it off, unless nginx's real_ip is set up.",
	AgentsJail: "Bans an address for a week from the web ports after one request whose user agent names an AI attack framework (ARTEX, AntiFox, ScopeWeaver). Whoever renames theirs is left to tuimgmt-attacks. " +
		"Pentests you ordered may use the same tools. Behind a CDN or another proxy leave it off, unless nginx's real_ip is set up.",
}

// Only a 404 counts: a WordPress site that is really there answers its login
// page with something else. Left out is what a site's own pages may ask for in
// vain (/@vite/client of a page built wrongly, main.dist.js, logo.old.png): its
// visitors would be banned after three pages. The line is anchored at its start, so a request
// can't make it look like another address's.
const probesFilter = header + `
[Definition]

failregex = ^<HOST> - \S+ \[\] "[A-Z]+ /+(?:[^\s"?]*/)?(?:<wordpress>|<admin>|<secrets>|<exploits>|<vite>|<backups>)(?:\?[^\s"]*)? HTTP/[\d.]+" 404\s

ignoreregex =

datepattern = ^[^\[]*\[({DATE})
              {^LN-BEG}

[Init]

wordpress = wp-(?:login|signup|config|cron)\.php[\w.~-]*|wp-admin/?(?:[\w-]+\.php)?|xmlrpc\.php|wlwmanifest\.xml
admin     = (?i:phpmyadmin|mysqladmin|myadmin|pma)/?(?:index\.php)?|adminer[\d.-]*(?:\.php)?
secrets   = \.env(?:\.[\w.-]+)?|\.git/(?:config|HEAD|index)|\.git-credentials|\.svn/(?:entries|format|wc\.db)|\.hg/(?:store/)?requires|\.aws/(?:credentials|config)|\.htpasswd
exploits  = eval-stdin\.php|cgi-bin/[^\s"?]*
vite      = @fs/[^\s"?]*|@id/__vite[^\s"?]*
backups   = [\w-]+\.sql(?:\.(?:zip|rar|7z|t?gz|bz2|xz))?|(?i:backup|dump|database|db|www|site|htdocs|public_html|wwwroot)[\d_-]*\.(?:zip|rar|7z|tar|t?gz|bak)(?:\.gz)?|[\w-]+\.(?:php|conf|config|ini)(?:\.(?:bak|old|orig|save|swp)|~)
`

// Write writes ConfPath and the filters it needs.
func Write(tx *sys.Txn, c Config) (changed bool, err error) {
	filter, err := tx.WriteFile(ProbesPath, []byte(probesFilter), 0o644)
	if err != nil {
		return false, err
	}
	agents, err := tx.WriteFile(AgentsPath, []byte(agentsFilter), 0o644)
	if err != nil {
		return false, err
	}
	attacks, err := tx.WriteFile(AttacksPath, []byte(attacksFilter), 0o644)
	if err != nil {
		return false, err
	}
	// fail2ban doesn't start with a jail whose log isn't there.
	if c.Enabled[AttacksJail] && !tx.F.Exists(AttacksLog) {
		if _, err := tx.WriteFile(AttacksLog, nil, 0o640); err != nil {
			return false, err
		}
	}
	conf, err := tx.WriteFile(ConfPath, Render(c), 0o644)
	return filter || agents || attacks || conf, err
}
