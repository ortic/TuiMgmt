package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"tuimgmt/internal/docker"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

// dockerRun is `tuimgmt docker-run <program>`, the command of a container
// app's Supervisor program. It reads the site's .env as the site user (a
// symlink there can't make root read other files), removes a container a
// KILL may have left, and becomes `docker run` in the foreground: Supervisor
// sees the container's state, gets its output and stops it with TERM.
func dockerRun(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: tuimgmt docker-run <program>  (run by Supervisor)")
	}
	if !sys.IsRoot() {
		return errors.New("docker-run must run as root")
	}
	name := args[0]
	if err := validate.Program(name); err != nil {
		return err
	}
	sm := supervisor.NewManager(sys.ExecRunner{}, sys.NewRealFiles("", ""), false)
	p, ok := sm.Get(name)
	if !ok || !p.Managed || p.Image == "" {
		return fmt.Errorf("%s isn't a container app made by tuimgmt", name)
	}
	env, err := sm.Environment(p)
	if err != nil {
		return err
	}
	// The values go into docker's environment, the keys onto its command line.
	procEnv := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root"}
	keys := make([]string, 0, len(env))
	for _, kv := range env {
		keys = append(keys, kv[0])
		procEnv = append(procEnv, kv[0]+"="+kv[1])
	}
	_ = exec.CommandContext(context.Background(), docker.Binary, "rm", "-f", docker.ContainerName(name)).Run()
	argv := append([]string{"docker"}, docker.RunArgs(name, p.Image, keys)...)
	return syscall.Exec(docker.Binary, argv, procEnv)
}

// dockerRunMain dispatches before the usual subcommands: it isn't one for
// people, takes no change lock and isn't audited.
func dockerRunMain() (bool, error) {
	if len(os.Args) > 1 && os.Args[1] == "docker-run" {
		return true, dockerRun(os.Args[2:])
	}
	return false, nil
}
