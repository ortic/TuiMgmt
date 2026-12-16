package sites

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/sys"
)

// AuthDir holds the password files of protected sites (root:www-data 0640).
const AuthDir = "/etc/nginx/tuimgmt/auth"

// AuthFile is the site's htpasswd file.
func (s Site) AuthFile() string { return AuthDir + "/" + s.Domain + ".htpasswd" }

var reAuthUser = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// ValidAuthUser checks a name for the password protection.
func ValidAuthUser(u string) error {
	if !reAuthUser.MatchString(u) {
		return errors.New("user names have 1-64 letters, digits, . _ @ -")
	}
	return nil
}

type authLine struct{ user, hash string }

func (m *Manager) readAuth(s Site) ([]authLine, error) {
	b, err := m.F.ReadFile(s.AuthFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var ls []authLine
	for _, l := range strings.Split(string(b), "\n") {
		u, h, ok := strings.Cut(strings.TrimSpace(l), ":")
		if ok && u != "" {
			ls = append(ls, authLine{u, h})
		}
	}
	return ls, nil
}

// AuthUsers lists who may sign in to a protected site.
func (m *Manager) AuthUsers(s Site) ([]string, error) {
	ls, err := m.readAuth(s)
	var us []string
	for _, l := range ls {
		us = append(us, l.user)
	}
	return us, err
}

// hashPassword makes a SHA-512 crypt hash ($6$), which nginx checks with
// crypt(3). The password goes to openssl on stdin.
func (m *Manager) hashPassword(ctx context.Context, pw string) (string, error) {
	res, err := m.R.ExecStdin(ctx, pw+"\n", "openssl", "passwd", "-6", "-stdin")
	if err != nil {
		return "", err
	}
	h := strings.TrimSpace(res.Stdout)
	if h == "" {
		if _, dry := m.R.(*sys.DryRunner); dry {
			return "$6$dry-run", nil
		}
	}
	if !strings.HasPrefix(h, "$6$") || strings.ContainsAny(h, ":\n") {
		return "", errors.New("openssl gave no password hash")
	}
	return h, nil
}

// SetAuthUser adds a user to the site's password protection or gives it a
// new password, and switches the protection on.
func (m *Manager) SetAuthUser(ctx context.Context, s Site, user, password string) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	if err := ValidAuthUser(user); err != nil {
		return err
	}
	if password == "" || strings.ContainsAny(password, "\n\r\x00") || len(password) > 256 {
		return errors.New("the password must be 1-256 characters on one line")
	}
	h, err := m.hashPassword(ctx, password)
	if err != nil {
		return err
	}
	ls, err := m.readAuth(s)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(ls, func(l authLine) bool { return l.user == user }); i >= 0 {
		ls[i].hash = h
	} else {
		ls = append(ls, authLine{user, h})
	}
	s.Auth = true
	return m.writeAuth(ctx, s, ls)
}

// RemoveAuthUser takes a user off. The last one stays: without users the
// site would be open to everyone, and that should be asked for (AuthOff).
func (m *Manager) RemoveAuthUser(ctx context.Context, s Site, user string) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	ls, err := m.readAuth(s)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ls, func(l authLine) bool { return l.user == user })
	if i < 0 {
		return fmt.Errorf("%s has no user %s", s.Domain, user)
	}
	ls = slices.Delete(ls, i, i+1)
	if len(ls) == 0 {
		return fmt.Errorf("%s is the last user: without one, everybody could open %s. Add another user first, give this one a new password, or turn the protection off (tuimgmt site auth %s off)", user, s.Domain, s.Domain)
	}
	return m.writeAuth(ctx, s, ls)
}

// AuthOff removes the password protection and its users.
func (m *Manager) AuthOff(ctx context.Context, s Site) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	tx := sys.NewTxn(m.F)
	s.Auth = false
	if err := m.writeVhost(ctx, tx, s); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if tx.Changed() {
		if err := m.testAndReload(ctx, tx); err != nil {
			return err
		}
	}
	_, err = m.F.Remove(s.AuthFile())
	return err
}

func (m *Manager) writeVhost(ctx context.Context, tx *sys.Txn, s Site) error {
	conf, err := RenderVhost(s, m.vhostEnv(ctx))
	if err != nil {
		return err
	}
	_, err = tx.WriteFile(s.Conf, conf, 0o644)
	return err
}

func (m *Manager) writeAuth(ctx context.Context, s Site, ls []authLine) error {
	var b strings.Builder
	for _, l := range ls {
		b.WriteString(l.user + ":" + l.hash + "\n")
	}
	tx := sys.NewTxn(m.F)
	// nginx's workers (www-data) read the file on each request
	fix := func() error {
		if !m.F.Exists(s.AuthFile()) {
			return nil
		}
		_, err := m.exec(ctx, "chgrp", "www-data", s.AuthFile())
		return err
	}
	ch, err := tx.WriteFile(s.AuthFile(), []byte(b.String()), 0o640)
	if err == nil && ch {
		err = fix()
	}
	if err == nil {
		err = m.writeVhost(ctx, tx, s)
	}
	if err != nil {
		return errors.Join(err, tx.Rollback(), fix())
	}
	if !tx.Changed() {
		return nil
	}
	m.log("wrote %s", s.AuthFile())
	if err := m.testAndReload(ctx, tx); err != nil {
		return errors.Join(err, fix())
	}
	return nil
}
