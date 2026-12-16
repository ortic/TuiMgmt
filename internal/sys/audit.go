package sys

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Who is the person behind this session: the sudo user and the SSH client.
func Who() string {
	u := os.Getenv("SUDO_USER")
	if u == "" {
		u = os.Getenv("USER")
	}
	if ip := SSHClientIP(); ip != "" {
		u += "@" + ip
	}
	return u
}

// Audit appends one line to the audit log. Never pass secrets.
func Audit(path, action, result string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	clean := func(s string) string { return strings.ReplaceAll(s, "\n", " ") }
	_, err = fmt.Fprintf(f, "%s %s %s: %s\n", time.Now().Format(time.RFC3339), Who(), clean(action), clean(result))
	return err
}
