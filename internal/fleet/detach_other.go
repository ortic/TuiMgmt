//go:build !unix

package fleet

import "syscall"

func detached() *syscall.SysProcAttr { return nil }
