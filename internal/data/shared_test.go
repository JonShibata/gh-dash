package data

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/cli/go-gh/v2/pkg/api"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/cachedaemon"
)

// githubStub answers the two GraphQL operations the tests use and counts
// them by operation name.
type githubStub struct {
	srv *httptest.Server
	mu  sync.Mutex
	ops map[string]int
}

func (g *githubStub) count(op string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ops[op]
}

func newGithubStub(t *testing.T) *githubStub {
	t.Helper()
	g := &githubStub{ops: map[string]int{}}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case strings.Contains(body, "query SearchPullRequests"):
			g.ops["search"]++
			io.WriteString(w, `{"data":{"search":{"nodes":[],"issueCount":0,"pageInfo":{"hasNextPage":false}}}}`)
		case strings.Contains(body, "query FetchPullRequest"):
			g.ops["detail"]++
			io.WriteString(w, `{"data":{"resource":{}}}`)
		default:
			g.ops["other"]++
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// useSharedCache runs a daemon in-process and routes the package's GraphQL
// client through it, aimed at the stub.
func useSharedCache(t *testing.T, stub *githubStub, interval time.Duration) *cachedaemon.Server {
	t.Helper()
	dir, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	sock := filepath.Join(dir, "c.sock")
	ln, err := cachedaemon.Listen(sock)
	require.NoError(t, err)
	srv := cachedaemon.NewServer(cachedaemon.Options{
		Tick:     10 * time.Millisecond,
		Upstream: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, ln); close(done) }()

	sh, err := cachedaemon.Start(cachedaemon.Settings{Interval: interval, Socket: sock})
	require.NoError(t, err)

	c, err := gh.NewGraphQLClient(gh.ClientOptions{
		Host:      strings.TrimPrefix(stub.srv.URL, "https://"),
		AuthToken: "token",
		Transport: sh.Transport(),
	})
	require.NoError(t, err)
	SetClient(c)
	sharedMu.Lock()
	shared = sh
	sharedMu.Unlock()

	t.Cleanup(func() {
		SetClient(nil)
		DisableSharedCache()
		cancel()
		<-done
		os.RemoveAll(dir)
	})
	return srv
}

func TestFetchPullRequestsLeasesWhatTheUserIsLookingAt(t *testing.T) {
	stub := newGithubStub(t)
	srv := useSharedCache(t, stub, time.Hour)

	_, err := FetchPullRequests("is:open author:@me", 20, nil)
	require.NoError(t, err)
	_, err = FetchPullRequests("is:open author:@me", 20, nil)
	require.NoError(t, err)
	require.Equal(t, 1, stub.count("search"), "a repeat read comes from the shared cache")
	require.Equal(t, 1, srv.Status().Leased)

	// Navigating to another tab replaces the list lease; the first tab is
	// no longer kept fresh.
	_, err = FetchPullRequests("is:open review-requested:@me", 20, nil)
	require.NoError(t, err)
	st := srv.Status()
	require.Equal(t, 2, st.Entries)
	require.Equal(t, 1, st.Leased)

	// The next page of the same tab joins the lease.
	_, err = FetchPullRequests("is:open review-requested:@me", 20, &PageInfo{EndCursor: "c1", HasNextPage: true})
	require.NoError(t, err)
	require.Equal(t, 2, srv.Status().Leased)

	// The open PR is leased in its own slot.
	_, err = FetchPullRequest("https://github.com/o/r/pull/7")
	require.NoError(t, err)
	require.Equal(t, 3, srv.Status().Leased)

	// Opening another PR replaces the detail lease, not the list.
	_, err = FetchPullRequest("https://github.com/o/r/pull/8")
	require.NoError(t, err)
	require.Equal(t, 3, srv.Status().Leased)
	require.Equal(t, 2, stub.count("detail"))
}

func TestLeasedQueriesAreRefreshedByTheDaemonNotByTheCaller(t *testing.T) {
	stub := newGithubStub(t)
	useSharedCache(t, stub, 40*time.Millisecond)

	_, err := FetchPullRequests("is:open", 20, nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return stub.count("search") >= 3 },
		3*time.Second, 10*time.Millisecond, "the daemon refreshes the displayed query on its own")

	// A different instance reading it later adds no GitHub traffic.
	before := stub.count("search")
	_, err = FetchPullRequests("is:open", 20, nil)
	require.NoError(t, err)
	require.LessOrEqual(t, stub.count("search"), before+1)
}

func TestClearEnrichmentCacheMakesTheNextReadFresh(t *testing.T) {
	stub := newGithubStub(t)
	useSharedCache(t, stub, time.Hour)

	_, err := FetchPullRequests("is:open", 20, nil)
	require.NoError(t, err)
	_, err = FetchPullRequests("is:open", 20, nil)
	require.NoError(t, err)
	require.Equal(t, 1, stub.count("search"))

	ClearEnrichmentCache() // what the manual refresh key calls
	_, err = FetchPullRequests("is:open", 20, nil)
	require.NoError(t, err)
	require.Equal(t, 2, stub.count("search"))
}

func TestWithoutSharedCacheNothingIsRerouted(t *testing.T) {
	DisableSharedCache()
	require.False(t, SharedCacheEnabled())
	require.False(t, SharedCacheHealthy())
	require.Nil(t, SharedCacheUpdates())
	InvalidateSharedCache() // must be a harmless no-op
}
