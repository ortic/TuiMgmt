package sites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"text/template"

	"tuimgmt/internal/sys"
)

// vhostTmpl: with HTTPS a server block on port 80 that redirects, then the one
// that serves the site; with a certificate per name one for each name, and
// one over HTTP for the names without. A shared block for all needs one
// certificate, and nginx can only pick one by name if its workers may read
// the keys.
var vhostTmpl = template.Must(template.New("vhost").Parse(`{{.Header}}# Change the site with tuimgmt, not here: sudo tuimgmt site edit {{.S.Domain}} (how: sudo tuimgmt help guide).
# Own nginx directives: /etc/nginx/tuimgmt/custom/{{.S.Domain}}/*.conf (kept when this file is rewritten).
{{.MetaLine}}{{.Meta}}
{{- if .S.Rate}}

limit_req_zone $binary_remote_addr zone=tm_{{.S.ProgramName}}:10m rate={{.S.Rate}}r/s;
{{- end}}
{{- if .TLSNames}}
{{template "redirect" .}}{{end}}
{{- range $i, $s := .Servers}}
{{- if $i}}

{{else}}
{{end}}
{{- template "server" $s}}
{{- end}}
{{define "redirect"}}server {
    listen 80;
{{- if .IPv6}}
    listen [::]:80;
{{- end}}
    server_name {{.TLSNames}};
{{- if .S.HasFiles}}
    # A symlink a site user planted must not serve another site's files;
    # checked from the home on, since htdocs and the site folder are theirs too.
    disable_symlinks if_not_owner from=/home/{{.S.User}};
{{- end}}

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/acme;
        default_type text/plain;
    }

    location / {
        return 301 {{if .S.Canonical}}{{.CanonicalURL}}{{else}}https://$host{{end}}$request_uri;
    }
}
{{end}}
{{- define "server"}}{{if .Cert -}}
server {
    listen 443 ssl{{if not .HTTP2On}} http2{{end}};
{{- if .IPv6}}
    listen [::]:443 ssl{{if not .HTTP2On}} http2{{end}};
{{- end}}
{{- if .HTTP2On}}
    http2 on;
{{- end}}
    server_name {{.Names}};
{{- if .S.HasFiles}}
    # A symlink a site user planted must not serve another site's files;
    # checked from the home on, since htdocs and the site folder are theirs too.
    disable_symlinks if_not_owner from=/home/{{.S.User}};
{{- end}}

    ssl_certificate     /etc/letsencrypt/live/{{.Cert}}/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/{{.Cert}}/privkey.pem;
{{- if .S.Canonical}}
    if ($host != {{.S.Canonical}}) {
        return 301 {{.CanonicalURL}}$request_uri;
    }
{{- end}}
{{- if .S.HSTS}}
    add_header Strict-Transport-Security "max-age=31536000" always;
{{- end}}
{{- else -}}
server {
    listen 80;
{{- if .IPv6}}
    listen [::]:80;
{{- end}}
    server_name {{.Names}};
{{- if .S.HasFiles}}
    # A symlink a site user planted must not serve another site's files;
    # checked from the home on, since htdocs and the site folder are theirs too.
    disable_symlinks if_not_owner from=/home/{{.S.User}};
{{- end}}
{{- end}}

{{- if .S.UploadMB}}
    client_max_body_size {{.S.UploadMB}}m;
{{- end}}
{{- if .S.Rate}}
    # Requests per second from one address: tuimgmt site limits {{.S.Domain}} --rate
    limit_req zone=tm_{{.S.ProgramName}} burst={{.S.RateBurst}} nodelay;
    limit_req_status 429;
{{- end}}
    access_log /var/log/nginx/{{.S.Domain}}.access.log;
    error_log  /var/log/nginx/{{.S.Domain}}.error.log;
{{- if .S.Auth}}

    # Password protection: tuimgmt site auth {{.S.Domain}}
    auth_basic "{{.S.Domain}}";
    auth_basic_user_file {{.S.AuthFile}};
    # The site's app doesn't get to see the password.
    set $tm_authorization $http_authorization;
    if ($http_authorization ~* "^Basic ") {
        set $tm_authorization "";
    }
{{- end}}
{{- if .S.Allow}}

    # Only these addresses{{if .S.Auth}}; others need the password{{end}}: tuimgmt site edit {{.S.Domain}} --allow
{{- range .S.Allow}}
    allow {{.}};
{{- end}}
    deny all;
{{- if .S.Auth}}
    satisfy any;
{{- end}}
{{- end}}
{{- if not .Cert}}

{{- if .S.Canonical}}
    # The other names redirect to {{.S.Canonical}}, except certbot's challenges.
    set $tm_redirect "";
    if ($host != {{.S.Canonical}}) {
        set $tm_redirect 1;
    }
    if ($uri ~ "^/\.well-known/acme-challenge/") {
        set $tm_redirect "";
    }
    if ($tm_redirect) {
        return 301 {{.CanonicalURL}}$request_uri;
    }
{{- end}}

    # Let's Encrypt (certbot --webroot)
    location ^~ /.well-known/acme-challenge/ {
        root /var/www/acme;
        default_type text/plain;
{{- if .S.Auth}}
        auth_basic off;
{{- end}}
{{- if .S.Allow}}
        allow all;
{{- end}}
    }
{{- end}}

    # Your own directives for this site: tuimgmt site nginx {{.S.Domain}}
    include /etc/nginx/tuimgmt/custom/{{.S.Domain}}/*.conf;

    location ~ /\.(?!well-known) {
        return 404;
    }
{{- if eq .Type "proxy"}}
{{- if .S.StaticPath}}

    location ^~ {{.S.StaticPath}} {
        alias {{.Public}}/;
        expires 7d;
        location ~ /\.(?!well-known) {
            return 404;
        }
    }
{{- end}}

    location / {
        proxy_pass http://127.0.0.1:{{.S.Port}};
        proxy_http_version 1.1;
        proxy_set_header Host $host;
{{- if .S.Auth}}
        proxy_set_header Authorization $tm_authorization;
{{- end}}
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_read_timeout 60s;
    }
{{- else if eq .Type "redirect"}}

{{- if or .S.Auth .S.Allow}}
    # "return" answers before nginx checks passwords and addresses, so it
    # comes one step later.
    location / {
        try_files /.tuimgmt-none @redirect;
    }
    location @redirect {
        return {{.S.RedirectCode}} {{.S.RedirectURL}};
    }
{{- else}}
    location / {
        return {{.S.RedirectCode}} {{.S.RedirectURL}};
    }
{{- end}}
{{- else if eq .Type "static"}}

    root {{.Public}};
    index index.html;

    location / {
        try_files $uri $uri/ =404;
    }
{{- else}}

    root {{.Public}};
    index index.php index.html;

    location / {
        try_files $uri $uri/ /index.php?$query_string;
    }

    location ~ \.php$ {
        include snippets/fastcgi-php.conf;
{{- if .S.Auth}}
        fastcgi_param HTTP_AUTHORIZATION $tm_authorization;
{{- end}}
        fastcgi_pass unix:{{.Socket}};
    }
{{- end}}
}{{end}}`))

// CustomDir holds a site's own nginx directives, included in its server block.
func (s Site) CustomDir() string  { return "/etc/nginx/tuimgmt/custom/" + s.Domain }
func (s Site) CustomFile() string { return s.CustomDir() + "/site.conf" }

// Custom returns the site's own nginx directives ("" when there are none).
func (m *Manager) Custom(s Site) (string, error) {
	b, err := m.F.ReadFile(s.CustomFile())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// SetCustom replaces the site's own nginx directives (empty: removes them).
// They go into the server block that serves the site; nginx -t must pass,
// otherwise the previous ones come back.
func (m *Manager) SetCustom(ctx context.Context, s Site, content string) error {
	if !s.Managed || s.Conf == "" {
		return errors.New("only sites made by tuimgmt have their own directives")
	}
	s, err := m.current(s)
	if err != nil {
		return err
	}
	if strings.ContainsRune(content, 0) {
		return errors.New("NUL in the configuration")
	}
	tx := sys.NewTxn(m.F)
	if strings.TrimSpace(content) == "" {
		_, err = tx.Remove(s.CustomFile())
	} else {
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		_, err = tx.WriteFile(s.CustomFile(), []byte(content), 0o644)
	}
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	// vhosts written before the include existed get it now
	if cur, _ := m.F.ReadFile(s.Conf); !strings.Contains(string(cur), s.CustomDir()) {
		conf, err := RenderVhost(s, m.vhostEnv(ctx))
		if err != nil {
			return errors.Join(err, tx.Rollback())
		}
		if _, err := tx.WriteFile(s.Conf, conf, 0o644); err != nil {
			return errors.Join(err, tx.Rollback())
		}
	}
	if !tx.Changed() {
		m.log("nothing changed")
		return nil
	}
	m.log("wrote %s", s.CustomFile())
	return m.testAndReload(ctx, tx)
}

// VhostEnv is what the vhost depends on besides the site.
type VhostEnv struct {
	IPv6    bool // listen on [::] too
	HTTP2On bool // nginx >= 1.25.1: `http2 on;` instead of `listen … http2`
}

// NginxHasHTTP2On reads `nginx -v` ("nginx version: nginx/1.26.3").
func NginxHasHTTP2On(v string) bool {
	_, ver, ok := strings.Cut(v, "nginx/")
	if !ok {
		return false
	}
	var maj, mn, patch int
	fmt.Sscanf(strings.TrimSpace(ver), "%d.%d.%d", &maj, &mn, &patch)
	return maj > 1 || (maj == 1 && (mn > 25 || (mn == 25 && patch >= 1)))
}

// RenderVhost builds the nginx config of a site.
func RenderVhost(s Site, env VhostEnv) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	meta, _ := json.Marshal(s)
	scheme := "http://"
	if s.HasCert(s.Canonical) {
		scheme = "https://"
	}
	// server is one server block: its names, and the certificate it serves
	// them with ("": over HTTP).
	server := func(cert string, names []string) map[string]any {
		return map[string]any{"Cert": cert, "Names": strings.Join(names, " "), "CanonicalURL": scheme + s.Canonical,
			"S": s, "Type": string(s.Type), "IPv6": env.IPv6, "HTTP2On": env.HTTP2On, "Public": s.Public(), "Socket": socket(s)}
	}
	var servers []map[string]any
	switch {
	case !s.HTTPS:
		servers = append(servers, server("", s.Names()))
	case s.CertPerName:
		for _, n := range s.CertNames() {
			servers = append(servers, server(n, []string{n}))
		}
		if len(s.NoCert) > 0 {
			servers = append(servers, server("", s.NoCert))
		}
	default:
		servers = append(servers, server(s.Domain, s.Names()))
	}
	data := server("", nil)
	data["Header"], data["MetaLine"], data["Meta"], data["Servers"] = header, metaLine, string(meta), servers
	data["TLSNames"] = strings.Join(s.TLSNames(), " ")
	var b bytes.Buffer
	err := vhostTmpl.Execute(&b, data)
	return b.Bytes(), err
}

func socket(s Site) string { return "/run/php/" + s.ProgramName() + ".sock" }

// The pool may use PHP's session folder: apps such as Concrete CMS look at it
// themselves and break if open_basedir forbids that (PHP's own sessions work
// either way). Nobody but root can list it, and each session file is its
// user's (0600), so the sites stay apart.
var poolTmpl = template.Must(template.New("pool").Parse(`; Managed by tuimgmt. Changes made by hand are overwritten.
[{{.Name}}]
user = {{.S.User}}
group = {{.S.User}}
listen = {{.Socket}}
listen.owner = www-data
listen.group = www-data
listen.mode = 0660
pm = ondemand
pm.max_children = 10
pm.process_idle_timeout = 30s
pm.max_requests = 500
php_admin_value[open_basedir] = {{.S.Dir}}/:/tmp/:/var/lib/php/sessions/
php_admin_value[upload_max_filesize] = {{.S.Upload}}M
php_admin_value[post_max_size] = {{.S.Upload}}M
{{- if .S.MemoryMB}}
php_admin_value[memory_limit] = {{.S.MemoryMB}}M
{{- end}}
php_admin_value[error_log] = /var/log/php{{.S.PHPVersion}}-fpm-{{.Name}}.log
`))

// RenderPool builds the PHP-FPM pool of a PHP site.
func RenderPool(s Site) []byte {
	var b bytes.Buffer
	_ = poolTmpl.Execute(&b, map[string]any{"S": s, "Name": s.ProgramName(), "Socket": socket(s)})
	return b.Bytes()
}
