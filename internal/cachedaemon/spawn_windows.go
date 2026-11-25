//go:build windows

package cachedaemon

import "errors"

func spawnDaemon(string) error {
	return errors.New("the cache daemon is not supported on windows")
}
