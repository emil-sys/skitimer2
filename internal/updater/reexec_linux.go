//go:build linux

package updater

import (
	"fmt"
	"os"
	"syscall"
)

// ReExec replaces the current Linux process image with exePath using the original args and environment.
func ReExec(exePath string) error {
	if exePath == "" {
		exePath = ResolveExePath()
	}
	if exePath == "" {
		return fmt.Errorf("cannot determine executable path for re-exec")
	}
	return syscall.Exec(exePath, os.Args, os.Environ())
}

