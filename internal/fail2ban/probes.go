package fail2ban

import "tuimgmt/internal/sys"

// ProbesJail bans who looks for WordPress, phpMyAdmin or secrets that aren't
// there. fail2ban's own nginx-botsearch, which it replaces, reads the error
// logs, but nginx writes nothing there when an app or try_files answers 404.
const ProbesJail = "tuimgmt-probes"

const oldProbesJail = "nginx-botsearch"

// ProbesPath is the filter of ProbesJail.
const ProbesPath = "/etc/fail2ban/filter.d/" + ProbesJail + ".conf"

// JailNotes are longer remarks on a jail, for whoever looks at it.
var JailNotes = map[string]string{
	ProbesJail: "Counts requests for WordPress logins, phpMyAdmin, .env, .git and the like that got a 404: 3 within 10 minutes ban the address from the web ports for 24 hours. " +
		"Behind a CDN or another proxy (Cloudflare …) turn it off in the settings, unless nginx's real_ip is set up: the logs have the proxy's address then, and banning that locks out all its visitors.",
}

// Only a 404 counts: a WordPress site that is really there answers its login
// page with something else. The line is anchored at its start, so a request
// can't make it look like another address's.
const probesFilter = header + `
[Definition]

failregex = ^<HOST> - \S+ \[\] "[A-Z]+ /+(?:[^\s"?]*/)?(?:<wordpress>|<admin>|<secrets>|<exploits>)(?:\?[^\s"]*)? HTTP/[\d.]+" 404\s

ignoreregex =

datepattern = ^[^\[]*\[({DATE})
              {^LN-BEG}

[Init]

wordpress = wp-(?:login|signup|config|cron)\.php[\w.~-]*|wp-admin/?(?:[\w-]+\.php)?|xmlrpc\.php|wlwmanifest\.xml
admin     = (?i:phpmyadmin|mysqladmin|myadmin|pma)/?(?:index\.php)?|adminer[\d.-]*(?:\.php)?
secrets   = \.env(?:\.[\w.-]+)?|\.git/(?:config|HEAD|index)|\.aws/credentials
exploits  = eval-stdin\.php|cgi-bin/[^\s"?]*
`

// Write writes ConfPath and the filter it needs.
func Write(tx *sys.Txn, c Config) (changed bool, err error) {
	filter, err := tx.WriteFile(ProbesPath, []byte(probesFilter), 0o644)
	if err != nil {
		return false, err
	}
	conf, err := tx.WriteFile(ConfPath, Render(c), 0o644)
	return filter || conf, err
}
