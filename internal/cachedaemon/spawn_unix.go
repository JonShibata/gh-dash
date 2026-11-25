//go:build !windows

package cachedaemon

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// spawnDaemon re-executes the current binary as a detached
// `cache-daemon run`, so the daemon outlives the instance that started it.
func spawnDaemon(socket string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// A test binary re-executed with these arguments would run the whole
	// test suite again, spawning more of itself.
	if strings.HasSuffix(exe, ".test") {
		return errors.New("refusing to start the daemon from a test binary")
	}
	cmd := exec.Command(exe, "cache-daemon", "run", "--socket", socket)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
