package fleet

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SSHHosts lists the aliases of ~/.ssh/config, to choose from when adding a
// server. Patterns (*, ?, !) are left out.
func SSHHosts() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return sshHosts(filepath.Join(home, ".ssh"), "config", 0)
}

func sshHosts(dir, file string, depth int) []string {
	if depth > 8 { // Include of itself
		return nil
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var out []string
	add := func(h string) {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for l := range strings.SplitSeq(string(b), "\n") {
		// "Host a b", "Host=a", quotes around a word
		f := strings.Fields(strings.Replace(l, "=", " ", 1))
		if len(f) < 2 {
			continue
		}
		for _, v := range f[1:] {
			v = strings.Trim(v, `"`)
			if strings.HasPrefix(v, "#") {
				break
			}
			switch strings.ToLower(f[0]) {
			case "host":
				if !strings.ContainsAny(v, "*?!") && (Server{SSH: v}).Validate() == nil {
					add(v)
				}
			case "include":
				if rest, ok := strings.CutPrefix(v, "~/"); ok {
					v = filepath.Join(filepath.Dir(dir), rest)
				} else if !filepath.IsAbs(v) {
					v = filepath.Join(dir, v)
				}
				files, _ := filepath.Glob(v)
				for _, p := range files {
					for _, h := range sshHosts(dir, p, depth+1) {
						add(h)
					}
				}
			}
		}
	}
	return out
}
