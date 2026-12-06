//go:build !windows

package tray

import (
	"context"
	"os/exec"
	"runtime"
)

// Options configures system tray behavior (no-op on non-Windows platforms).
type Options struct {
	Tooltip    string
	WebURL     string
	ArchiveDir string
	OnQuit     func()
}

// AttachConsoleIfCLI is a no-op on non-Windows platforms.
func AttachConsoleIfCLI() {}

// Supported reports whether a native system tray is built in on this platform.
func Supported() bool { return false }

// OpenURL opens a URL in the default browser.
func OpenURL(u string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", u).Start()
	} else {
		_ = exec.Command("xdg-open", u).Start()
	}
}

// OpenFolder opens a folder in the OS file manager.
func OpenFolder(dir string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", dir).Start()
	} else {
		_ = exec.Command("xdg-open", dir).Start()
	}
}

// Run blocks until ctx is cancelled on non-Windows platforms.
func Run(ctx context.Context, _ Options) {
	<-ctx.Done()
}
