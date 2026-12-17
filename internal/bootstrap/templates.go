package bootstrap

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// Header marks files tuimgmt writes and owns.
const Header = "# Managed by tuimgmt. Changes made by hand are overwritten.\n"

// nginxDirectives are http-level defaults. Debian's nginx.conf sets some of
// them already (server_tokens on Debian 13), and nginx refuses duplicates, so
// nginxConf leaves out those that nginx.conf sets.
var nginxDirectives = [][2]string{
	{"server_tokens", "off"},
	{"client_max_body_size", "64m"},
	{"ssl_session_cache", "shared:SSL:10m"},
	{"ssl_session_timeout", "1d"},
	{"gzip_vary", "on"},
	{"gzip_proxied", "any"},
	{"gzip_comp_level", "5"},
	{"gzip_types", "text/plain text/css text/xml text/javascript application/json application/javascript application/xml application/rss+xml image/svg+xml"},
}

// nginxConf builds conf.d/tuimgmt.conf for the given nginx.conf.
func nginxConf(mainConf string) []byte {
	var b strings.Builder
	b.WriteString(Header + "\n")
	for _, d := range nginxDirectives {
		re := regexp.MustCompile(`(?m)^[ \t]*` + d[0] + `[ \t]`)
		if re.MatchString(mainConf) {
			fmt.Fprintf(&b, "# %s: set in nginx.conf\n", d[0])
			continue
		}
		fmt.Fprintf(&b, "%s %s;\n", d[0], d[1])
	}
	b.WriteString(`
# For reverse proxies with websockets: proxy_set_header Connection $connection_upgrade;
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
`)
	return []byte(b.String())
}

// Catch-all server: requests for unknown host names get no answer (444),
// TLS handshakes for them are refused.
var nginxDefaultTmpl = template.Must(template.New("default").Parse(Header + `
server {
    listen 80 default_server;
    listen 443 ssl default_server;
{{- if .IPv6}}
    listen [::]:80 default_server;
    listen [::]:443 ssl default_server;
{{- end}}
    ssl_reject_handshake on;
    server_name _;
    access_log off;
    return 444;
}
`))

func nginxDefault(ipv6 bool) []byte {
	var b bytes.Buffer
	_ = nginxDefaultTmpl.Execute(&b, struct{ IPv6 bool }{ipv6})
	return b.Bytes()
}

const mariadbConf = Header + `
[mysqld]
bind-address         = 127.0.0.1
character-set-server = utf8mb4
collation-server     = utf8mb4_unicode_ci
`

const autoUpgradesConf = `// Managed by tuimgmt.
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
`

func ondrejListContent(codename string) []byte {
	return []byte(Header + "deb [signed-by=" + ondrejKeyring + "] https://ppa.launchpadcontent.net/ondrej/php/ubuntu " + codename + " main\n")
}

func suryListContent(codename string) []byte {
	return []byte(Header + "deb [signed-by=" + suryKeyring + "] https://packages.sury.org/php/ " + codename + " main\n")
}
