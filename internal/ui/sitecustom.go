package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
)

var kNginx = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "own nginx directives"))

// siteCustomMsg comes back from the editor with the edited directives.
type siteCustomMsg struct {
	site      sites.Site
	content   string
	unchanged bool
	err       error
}

const customTemplate = `# Your own nginx directives for %s, inside its server block.
# tuimgmt checks them with nginx -t; if that fails, the previous ones stay.
# Examples:
#   location /admin/ { allow 203.0.113.0/24; deny all; proxy_pass http://127.0.0.1:%d; }
#   add_header X-Frame-Options SAMEORIGIN always;
#   location = /old { return 301 /new; }
`

// editCustom opens the site's own directives in the editor (a private copy).
func (s *sitesScreen) editCustom(site sites.Site) tea.Cmd {
	if s.deps.DryRun {
		s.msg, s.msgErr, s.logs = "dry run: nothing is edited", true, nil
		return nil
	}
	editor := findEditor()
	if editor == "" {
		s.msg, s.msgErr, s.logs = "no editor found; set $EDITOR or install nano", true, nil
		return nil
	}
	sm, _ := s.deps.managers(nil)
	cur, err := sm.Custom(site)
	if err != nil {
		s.msg, s.msgErr, s.logs = err.Error(), true, nil
		return nil
	}
	start := cur
	if start == "" {
		start = fmt.Sprintf(customTemplate, site.Domain, site.Port)
	}
	tmp, err := os.CreateTemp("", "tuimgmt-nginx-*.conf")
	if err == nil {
		_, err = tmp.WriteString(start)
		tmp.Close()
	}
	if err != nil {
		s.msg, s.msgErr, s.logs = err.Error(), true, nil
		return nil
	}
	return tea.ExecProcess(exec.Command(editor, tmp.Name()), func(err error) tea.Msg {
		defer os.Remove(tmp.Name())
		if err != nil {
			return siteCustomMsg{site: site, err: err}
		}
		b, err := os.ReadFile(tmp.Name())
		if err != nil {
			return siteCustomMsg{site: site, err: err}
		}
		out := string(b)
		if out == start && cur == "" { // only the template: nothing to save
			return siteCustomMsg{site: site, unchanged: true}
		}
		return siteCustomMsg{site: site, content: out, unchanged: out == cur}
	})
}

func (s *sitesScreen) customDone(msg siteCustomMsg) tea.Cmd {
	switch {
	case msg.err != nil:
		s.msg, s.msgErr, s.logs = "editor: "+msg.err.Error(), true, nil
		return nil
	case msg.unchanged:
		s.msg, s.msgErr, s.logs = "nothing changed", false, nil
		return nil
	}
	return s.start("own nginx directives of "+msg.site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		return sm.SetCustom(ctx, msg.site, msg.content)
	})
}
