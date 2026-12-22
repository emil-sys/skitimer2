//go:build !linux

package updater

import "fmt"

// ReExec is only supported via syscall.Exec on Linux targets.
func ReExec(exePath string) error {
	return fmt.Errorf("graceful re-exec is only supported on Linux (exe=%q)", exePath)
}

