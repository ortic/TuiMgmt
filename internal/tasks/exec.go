package tasks

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"tuimgmt/internal/supervisor"
)

// Exec is `tuimgmt env-run <dir> <command>`, what a task's unit starts as
// the site user: it loads dir/.env exactly as the site's app gets it and
// becomes a shell with the command. (A shell reading .env itself would take
// spaces, &, $ and quotes in the values as shell syntax.)
func Exec(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: tuimgmt env-run <folder> <command> (used by scheduled tasks)")
	}
	if os.Geteuid() == 0 {
		return errors.New("env-run is for site users, not root: the .env is theirs")
	}
	if err := os.Chdir(args[0]); err != nil {
		return err
	}
	env, err := loadEnv(".env", os.Environ())
	if err != nil {
		return err
	}
	return syscall.Exec("/bin/sh", []string{"sh", "-c", args[1]}, env)
}

// loadEnv is base with the variables of a .env file (if it exists).
func loadEnv(file string, base []string) ([]string, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return base, nil
	} else if err != nil {
		return nil, err
	}
	kvs, err := supervisor.ParseEnvFile(string(b))
	if err != nil {
		return nil, err
	}
	var order []string
	vals := map[string]string{}
	set := func(k, v string) {
		if _, ok := vals[k]; !ok {
			order = append(order, k)
		}
		vals[k] = v
	}
	for _, e := range base {
		k, v, _ := strings.Cut(e, "=")
		set(k, v)
	}
	for _, kv := range kvs {
		if strings.ContainsRune(kv[1], 0) {
			return nil, fmt.Errorf(".env: %s has a NUL in it", kv[0])
		}
		set(kv[0], kv[1])
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+vals[k])
	}
	return out, nil
}
