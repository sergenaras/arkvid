//go:build !windows

package updater

import (
	"os"
	"path/filepath"
	"syscall"
)

// RestartSelf replaces the current Unix process in-place with the newly updated binary,
// preserving PID and arguments cleanly.
func RestartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return syscall.Exec(exe, os.Args, os.Environ())
}
