package data

import (
	"context"
	"sync"
	"time"

	gh "github.com/cli/go-gh/v2/pkg/api"

	"github.com/dlvhdr/gh-dash/v4/internal/cachedaemon"
)

var (
	sharedMu sync.RWMutex
	shared   *cachedaemon.Shared
)

// EnableSharedCache routes this process's GitHub reads through the shared
// cache daemon, starting it if needed. Data on screen is refreshed upstream
// every interval, once for all instances. It must run before the first
// fetch; clients built earlier are discarded. On error, GitHub is queried
// directly as before.
func EnableSharedCache(interval time.Duration) error {
	sh, err := cachedaemon.Start(cachedaemon.Settings{Interval: interval})
	if err != nil {
		return err
	}
	sharedMu.Lock()
	old := shared
	shared = sh
	client = nil
	cachedClient = nil
	restClient = nil
	sharedMu.Unlock()
	if old != nil {
		old.Close()
	}
	return nil
}

// DisableSharedCache goes back to querying GitHub directly.
func DisableSharedCache() {
	sharedMu.Lock()
	old := shared
	shared = nil
	client = nil
	cachedClient = nil
	restClient = nil
	sharedMu.Unlock()
	if old != nil {
		old.Close()
	}
}

func sharedCache() *cachedaemon.Shared {
	sharedMu.RLock()
	defer sharedMu.RUnlock()
	return shared
}

// SharedCacheEnabled reports whether EnableSharedCache succeeded.
func SharedCacheEnabled() bool { return sharedCache() != nil }

// SharedCacheHealthy reports whether reads currently go through the shared
// cache. It is false when the cache is off, and while the daemon is
// unreachable and this process is querying GitHub on its own.
func SharedCacheHealthy() bool {
	sh := sharedCache()
	return sh != nil && sh.Healthy()
}

// SharedCacheUpdates receives a signal when data this instance displays was
// refreshed upstream. It is nil when the shared cache is off.
func SharedCacheUpdates() <-chan struct{} {
	if sh := sharedCache(); sh != nil {
		return sh.Updates()
	}
	return nil
}

// InvalidateSharedCache marks the shared responses stale, so the next
// reads (from every instance) go to GitHub. Call it after a write or on a
// manual refresh.
func InvalidateSharedCache() {
	if sh := sharedCache(); sh != nil {
		sh.Invalidate()
	}
}

func newGraphQLClient() (*gh.GraphQLClient, error) {
	if sh := sharedCache(); sh != nil {
		return gh.NewGraphQLClient(gh.ClientOptions{Transport: sh.Transport()})
	}
	return gh.DefaultGraphQLClient()
}

func newRESTClient() (*gh.RESTClient, error) {
	if sh := sharedCache(); sh != nil {
		return gh.NewRESTClient(gh.ClientOptions{Transport: sh.Transport()})
	}
	return gh.DefaultRESTClient()
}

// listLease marks a request as the section list the user is looking at.
// first is true for the first page, which replaces whatever list the
// instance displayed before.
func listLease(group string, first bool) context.Context {
	return cachedaemon.WithLease(context.Background(), cachedaemon.Lease{
		Slot:  cachedaemon.SlotList,
		Group: group,
		Reset: first,
	})
}

// detailLease marks a request as the item open in the sidebar.
func detailLease(group string) context.Context {
	return cachedaemon.WithLease(context.Background(), cachedaemon.Lease{
		Slot:  cachedaemon.SlotDetail,
		Group: group,
		Reset: true,
	})
}

// extraDetailLease is for a second request about the same sidebar item. It
// has its own slot because it races the main detail request, and only one
// request per slot may reset it.
func extraDetailLease(group string, first bool) context.Context {
	return cachedaemon.WithLease(context.Background(), cachedaemon.Lease{
		Slot:  cachedaemon.SlotDetail + ":extra",
		Group: group,
		Reset: first,
	})
}
