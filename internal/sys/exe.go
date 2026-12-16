package sys

import (
	"os"
	"path/filepath"
)

// Executable is the path of the running tuimgmt (for units that call it),
// /usr/local/bin/tuimgmt when it can't be found out.
func Executable() string {
	p, err := os.Executable()
	if err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	return "/usr/local/bin/tuimgmt"
}
