package ui

import (
	"context"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/backup"
	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
)

var (
	kBackups   = key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "backups"))
	kBackupNow = key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "back up now"))
	kRestFiles = key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "restore files"))
	kRestDB    = key.NewBinding(key.WithKeys("D"), key.WithHelp("D", "restore database"))
)

// siteBackups is the backups view of one site.
type siteBackups struct {
	site           sites.Site
	list           []backup.Backup
	err            error
	cursor, offset int
}

func (s *sitesScreen) backupManager(log func(string)) *backup.Manager {
	sm, _ := s.deps.managers(nil)
	m := backup.NewManager(s.deps.Runner, s.deps.Files, sm.DB)
	m.Log = log
	return m
}

func (s *sitesScreen) reloadBackups() {
	if s.bk == nil {
		return
	}
	s.bk.list, s.bk.err = s.backupManager(nil).List(s.bk.site.Domain)
	s.bk.cursor = max(0, min(s.bk.cursor, len(s.bk.list)-1))
}

func keepFromState(d Deps) int {
	if st, err := bootstrap.LoadState(d.Files, d.Paths.StateFile); err == nil && st.BackupKeep > 0 {
		return st.BackupKeep
	}
	return backup.DefaultKeep
}

func (s *sitesScreen) backupsKey(k string) tea.Cmd {
	bk := s.bk
	switch k {
	case "esc", "left":
		s.bk = nil
	case "up", "k":
		bk.cursor = max(0, bk.cursor-1)
	case "down", "j":
		bk.cursor = max(0, min(len(bk.list)-1, bk.cursor+1))
	case "r":
		s.reloadBackups()
	case "n":
		site, keep := bk.site, keepFromState(s.deps)
		title := "back up " + site.Domain
		s.mode, s.busy, s.msg = modeBusy, title, ""
		return runFree(s.deps, "sites", title, func(ctx context.Context, log func(string)) error {
			m := s.backupManager(log)
			_, err := m.Run(ctx, site, keep)
			return err
		})
	case "f", "D":
		if bk.cursor >= len(bk.list) {
			return nil
		}
		b := bk.list[bk.cursor]
		if k == "f" {
			f := newForm("Restore files of "+bk.site.Domain, "Restore")
			f.intro = "Unpacks the backup of " + b.Time.Format("2006-01-02 15:04") + " as " + bk.site.User + " into " + bk.site.Dir() + ".restored-" + b.Stamp + "."
			f.check("replace", "Replace the site's files", false, "the current folder is kept as "+bk.site.Domain+".before-restore-<time>; the app restarts")
			f.text("confirm", "Type the domain", "", "to confirm: "+bk.site.Domain)
			s.form, s.target, s.mode = f, bk.site, modeForm
		} else {
			if b.DB == "" {
				s.msg, s.msgErr, s.logs = "this backup has no database", true, nil
				return nil
			}
			f := newForm("Restore database of "+bk.site.Domain, "Restore")
			f.intro = "Loads the dump of " + b.Time.Format("2006-01-02 15:04") + " into " + bk.site.DB + ": its tables are replaced by those of the backup. Back up first (n) if you may need the current data."
			f.text("confirm", "Type the domain", "", "to confirm: "+bk.site.Domain)
			s.form, s.target, s.mode = f, bk.site, modeForm
		}
		s.restoreStamp = b.Stamp
	}
	return nil
}

func (s *sitesScreen) submitRestore() tea.Cmd {
	f, site, stamp := s.form, s.target, s.restoreStamp
	if f.val("confirm") != site.Domain {
		f.err = "type " + site.Domain + " to confirm"
		return nil
	}
	files := strings.HasPrefix(f.title, "Restore files")
	replace := files && f.on("replace")
	return s.start("restore "+map[bool]string{true: "files", false: "database"}[files]+" of "+site.Domain, func(ctx context.Context, sm *sites.Manager, sup *supervisor.Manager) error {
		m := backup.NewManager(sm.R, sm.F, sm.DB)
		m.Log = sm.Log
		b, err := m.Get(site.Domain, stamp)
		if err != nil {
			return err
		}
		if !files {
			return m.RestoreDB(ctx, site, b)
		}
		if _, err := m.RestoreFiles(ctx, site, b, replace); err != nil {
			return err
		}
		if p, ok := sup.Get(site.ProgramName()); ok && p.Site == site.Domain && replace && site.Type == sites.Proxy {
			return sup.Control(ctx, "restart", site.ProgramName())
		}
		return nil
	})
}

func (s *sitesScreen) backupsView(width, height int) string {
	bk := s.bk
	var b strings.Builder
	b.WriteString(styleSection.Render("Backups of "+bk.site.Domain) + "  " + styleDim.Render(backup.Root+"/"+bk.site.Domain) + "\n")
	result := resultView(s.msg, s.msgErr, s.logs, width)
	switch {
	case bk.err != nil:
		b.WriteString(styleErr.Render(wrap(bk.err.Error(), width)) + "\n")
	case len(bk.list) == 0:
		b.WriteString("\nNo backups yet. Press " + styleBold.Render("n") + " to make one; daily backups are turned on in Settings (b).\n")
	default:
		rows := make([][]string, len(bk.list))
		for i, x := range bk.list {
			var c []string
			if x.Files != "" {
				c = append(c, "files")
			}
			if x.DB != "" {
				c = append(c, "database")
			}
			size := "?"
			if x.Size >= 0 {
				size = humanBytes(uint64(x.Size))
			}
			rows[i] = []string{x.Time.Format("2006-01-02 15:04:05"), size, strings.Join(c, " + ")}
		}
		cols := []column{{"TIME", 20}, {"SIZE", 10}, {"CONTAINS", 0}}
		tableH := max(3, height-3-countLines(result))
		b.WriteString(table(cols, rows, bk.cursor, &bk.offset, width, min(tableH, len(rows)+1)) + "\n")
	}
	b.WriteString(styleDim.Render(fit("keeps the newest "+strconv.Itoa(keepFromState(s.deps))+" per site · backups stay when the site is deleted", width, 1)) + "\n")
	b.WriteString(result)
	return b.String()
}
