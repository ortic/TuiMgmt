package fail2ban

import (
	"context"
	"errors"
	"strings"

	"tuimgmt/internal/attacks"
	"tuimgmt/internal/sys"
)

// AttacksJail bans who attacks the sites, judged by what they request.
// fail2ban can only count lines, so the service AttacksUnit reads the access
// logs (internal/attacks) and writes whom it caught to AttacksLog; the jail
// reads that. Bans, ban time and the never-ban list stay fail2ban's.
const (
	AttacksJail   = "tuimgmt-attacks"
	AttacksPath   = "/etc/fail2ban/filter.d/" + AttacksJail + ".conf"
	AttacksLog    = "/var/log/tuimgmt-attacks.log"
	AttacksUnit   = "tuimgmt-attacks.service"
	attacksUnit   = "/etc/systemd/system/" + AttacksUnit
	attacksRotate = "/etc/logrotate.d/tuimgmt-attacks"
)

const attacksFilter = header + `
[Definition]

failregex = ^\s*attack from <HOST>: \d

ignoreregex =
`

// The service reads what attackers write, so it has no rights: a user of its
// own that may read the logs (adm), no network, no files to write. systemd
// opens the output.
const attacksService = header + `[Unit]
Description=tuimgmt: find attacks in the access logs (for fail2ban)
After=nginx.service

[Service]
ExecStart=EXE ` + attacks.Command + `
StandardOutput=append:` + AttacksLog + `
StandardError=journal
Restart=always
RestartSec=5
DynamicUser=yes
SupplementaryGroups=adm
CapabilityBoundingSet=
PrivateNetwork=yes
ProtectHome=yes
MemoryMax=256M
Nice=10

[Install]
WantedBy=multi-user.target
`

// systemd keeps the file open, so it is emptied, not moved.
const attacksRotateConf = header + AttacksLog + ` {
	monthly
	rotate 12
	compress
	copytruncate
	missingok
	notifempty
}
`

// SyncAttacks starts or stops the service, as the jail is on or off.
func (m *Manager) SyncAttacks(ctx context.Context, on bool) (changed bool, err error) {
	systemctl := func(args ...string) error {
		if m.Log != nil {
			m.Log("$ systemctl " + strings.Join(args, " "))
		}
		_, err := m.R.Exec(ctx, "systemctl", args...)
		return err
	}
	if !on {
		if !m.F.Exists(attacksUnit) {
			return false, nil
		}
		if err := systemctl("disable", "--now", "--quiet", AttacksUnit); err != nil {
			return false, err
		}
		for _, f := range []string{attacksUnit, attacksRotate} {
			if _, err := m.F.Remove(f); err != nil {
				return true, err
			}
		}
		return true, systemctl("daemon-reload")
	}
	exe := m.Exe
	if exe == "" {
		exe = sys.Executable()
	}
	if !strings.HasPrefix(exe, "/usr/") {
		return false, errors.New("the jail " + AttacksJail + " needs tuimgmt in /usr/local/bin (its service has no access to " + exe + ")")
	}
	if _, err := m.F.WriteFile(attacksRotate, []byte(attacksRotateConf), 0o644); err != nil {
		return false, err
	}
	changed, err = m.F.WriteFile(attacksUnit, []byte(strings.Replace(attacksService, "EXE", exe, 1)), 0o644)
	if err != nil {
		return changed, err
	}
	if changed {
		if err := systemctl("daemon-reload"); err != nil {
			return true, err
		}
		if err := systemctl("enable", "--quiet", AttacksUnit); err != nil {
			return true, err
		}
		return true, systemctl("restart", AttacksUnit)
	}
	return false, systemctl("enable", "--now", "--quiet", AttacksUnit)
}
