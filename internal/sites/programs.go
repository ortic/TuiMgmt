package sites

import (
	"fmt"
	"regexp"

	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

// Program is the Supervisor program of a proxy site.
func (s Site) Program(binary, health string) supervisor.Program {
	if binary == "" {
		binary = s.User
	}
	bin := s.AppDir() + "/" + binary
	return supervisor.Program{
		Name: s.ProgramName(), Command: bin, Directory: s.AppDir(), User: s.User,
		Site: s.Domain, Port: s.Port, Health: health, Binary: bin, EnvFile: s.EnvFile(), Managed: true,
	}
}

// ValidQueue checks queue names for QueueProgram (comma-separated).
func ValidQueue(q string) error {
	if q != "" && !regexp.MustCompile(`^[A-Za-z0-9_.-]+(,[A-Za-z0-9_.-]+)*$`).MatchString(q) {
		return fmt.Errorf("queue: names of letters, digits, . _ -, separated by commas")
	}
	return nil
}

// QueueProgram is a Laravel queue worker of a PHP site: `php artisan
// queue:work` in the site's folder, procs processes. It starts once artisan
// is there. Stop waits up to an hour so running jobs can finish.
func (s Site) QueueProgram(procs int, queue string) supervisor.Program {
	cmd := "/usr/bin/php" + s.PHPVersion + " artisan queue:work --sleep=3 --tries=3 --max-time=3600"
	if queue != "" && queue != "default" {
		cmd += " --queue=" + queue
	}
	return supervisor.Program{
		Name: s.queueName(), Command: cmd, Directory: s.Dir(), User: s.User, Numprocs: procs,
		Site: s.Domain, Requires: s.Dir() + "/artisan", StopWait: 3600, Managed: true, Kind: "queue",
	}
}

// NodeBin is Debian's Node.js (package nodejs).
const NodeBin = "/usr/bin/node"

// NodeProgram is the Supervisor program of a proxy site whose app is a
// Node.js script in app/ (entry, default server.js). It starts once the
// script is there; deploys are copying the files, then restart.
func (s Site) NodeProgram(entry, health string) supervisor.Program {
	if entry == "" {
		entry = "server.js"
	}
	script := s.AppDir() + "/" + entry
	return supervisor.Program{
		Name: s.ProgramName(), Command: NodeBin + " " + script, Directory: s.AppDir(), User: s.User,
		Site: s.Domain, Port: s.Port, Health: health, Requires: script, EnvFile: s.EnvFile(), Managed: true, Kind: "node",
	}
}

// DockerProgram is the Supervisor program of a proxy site whose app is a
// Docker image: `tuimgmt docker-run` runs it in the foreground with the
// host's network, PORT and the site's .env. It starts once the image is on
// the server; deploys load or pull a new image.
func (s Site) DockerProgram(image, health string) supervisor.Program {
	return supervisor.Program{
		Name: s.ProgramName(), Command: sys.Executable() + " docker-run " + s.ProgramName(), Directory: s.AppDir(), User: s.User,
		Site: s.Domain, Port: s.Port, Health: health, EnvFile: s.EnvFile(), Managed: true, Kind: "docker", Image: image,
	}
}
