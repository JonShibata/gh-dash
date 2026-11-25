//go:build !windows

package cachedaemon

import (
	"fmt"
	"os"
	"syscall"
)

// checkSocketDir refuses a socket directory that someone else could use to
// impersonate the daemon. Requests carry GitHub credentials, so talking to
// a socket in a directory another user owns, or can write to, would hand
// them over. A directory that does not exist yet is fine: the daemon
// creates it private.
func checkSocketDir(dir string) error {
	fi, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by another user", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must not be accessible by other users (mode %o)", dir, fi.Mode().Perm())
	}
	return nil
}
