package cachedaemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeUpstream stands in for api.github.com. Every response body carries
// the number of times its path has been requested, so a test can tell
// fresh data from cached data.
type fakeUpstream struct {
	srv *httptest.Server

	mu   sync.Mutex
	hits map[string]int
	// respond, when set, overrides the default 200 response.
	respond func(w http.ResponseWriter, r *http.Request, n int)
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	u := &fakeUpstream{hits: map[string]int{}}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		n := u.hits[r.URL.Path]
		respond := u.respond
		u.mu.Unlock()
		if respond != nil {
			respond(w, r, n)
			return
		}
		fmt.Fprintf(w, `{"data":{"n":%d}}`, n)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *fakeUpstream) url(path string) string { return u.srv.URL + path }

func (u *fakeUpstream) count(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

func (u *fakeUpstream) setRespond(f func(w http.ResponseWriter, r *http.Request, n int)) {
	u.mu.Lock()
	u.respond = f
	u.mu.Unlock()
}

// run starts a Server on a temporary socket and returns it with the socket
// path. The scheduler ticks fast so refresh tests finish quickly.
func run(t *testing.T, opts Options) (*Server, string) {
	t.Helper()
	if opts.Tick == 0 {
		opts.Tick = 10 * time.Millisecond
	}
	dir, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "c.sock")
	ln, err := Listen(sock)
	require.NoError(t, err)
	s := NewServer(opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return s, sock
}

func get(url string, maxAge time.Duration, inst string, lease *LeaseSpec) FetchRequest {
	return FetchRequest{
		Method:   http.MethodGet,
		URL:      url,
		Header:   map[string][]string{"Authorization": {"token t"}},
		MaxAgeMS: maxAge.Milliseconds(),
		Inst:     inst,
		Lease:    lease,
	}
}

func list(group string, reset bool, interval time.Duration) *LeaseSpec {
	return &LeaseSpec{Slot: SlotList, Group: group, Reset: reset, IntervalMS: interval.Milliseconds()}
}

func eventually(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	require.Eventually(t, cond, 3*time.Second, 5*time.Millisecond, msg)
}

func TestConcurrentRequestsShareOneUpstreamCall(t *testing.T) {
	u := newFakeUpstream(t)
	release := make(chan struct{})
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		<-release
		fmt.Fprintf(w, `{"n":%d}`, n)
	})
	s, _ := run(t, Options{})

	const n = 20
	var wg sync.WaitGroup
	bodies := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.Fetch(context.Background(), get(u.url("/a"), time.Minute, fmt.Sprint("i", i), nil))
			require.NoError(t, err)
			bodies[i] = string(res.Body)
		}()
	}
	eventually(t, func() bool { return u.count("/a") == 1 }, "first call reaches upstream")
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	require.Equal(t, 1, u.count("/a"), "all callers share a single upstream call")
	for _, b := range bodies {
		require.Equal(t, `{"n":1}`, b)
	}
}

func TestFreshEntryIsServedFromCache(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})

	first, err := s.Fetch(context.Background(), get(u.url("/a"), time.Minute, "x", nil))
	require.NoError(t, err)
	require.False(t, first.Cached)

	second, err := s.Fetch(context.Background(), get(u.url("/a"), time.Minute, "y", nil))
	require.NoError(t, err)
	require.True(t, second.Cached)
	require.Equal(t, 1, u.count("/a"))

	forced, err := s.Fetch(context.Background(), get(u.url("/a"), 0, "y", nil))
	require.NoError(t, err)
	require.False(t, forced.Cached, "max age 0 always goes upstream")
	require.Equal(t, 2, u.count("/a"))
}

func TestDifferentCredentialsDoNotShareEntries(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})

	a := get(u.url("/a"), time.Minute, "x", nil)
	b := get(u.url("/a"), time.Minute, "x", nil)
	b.Header = map[string][]string{"Authorization": {"token other"}}
	_, err := s.Fetch(context.Background(), a)
	require.NoError(t, err)
	_, err = s.Fetch(context.Background(), b)
	require.NoError(t, err)
	require.Equal(t, 2, u.count("/a"))
}

func TestLeasedEntryRefreshesAtInterval(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	_, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "A", list("q", true, 60*time.Millisecond)))
	require.NoError(t, err)
	eventually(t, func() bool { return u.count("/tab") >= 4 }, "daemon refreshes a leased entry on its own")

	// A second instance reading the same entry costs nothing upstream.
	before := u.count("/tab")
	res, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "B", nil))
	require.NoError(t, err)
	require.True(t, res.Cached)
	require.LessOrEqual(t, u.count("/tab"), before+1)
}

func TestRefreshPushesToHolders(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	_, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "A", list("q", true, 40*time.Millisecond)))
	require.NoError(t, err)

	select {
	case <-sub.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("holder was not notified of a background refresh")
	}
}

func TestFetchByOneInstanceNotifiesOthersHoldingTheEntry(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	subA := s.subscribe("A")
	defer s.unsubscribe("A", subA)
	subB := s.subscribe("B")
	defer s.unsubscribe("B", subB)

	lease := list("q", true, time.Hour)
	_, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "A", lease))
	require.NoError(t, err)
	_, err = s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "B", lease))
	require.NoError(t, err)

	// B navigates on and forces a fresh read (a manual refresh).
	_, err = s.Fetch(context.Background(), get(u.url("/tab"), 0, "B", lease))
	require.NoError(t, err)

	select {
	case <-subA.ch:
	case <-time.After(time.Second):
		t.Fatal("A was not told B refreshed the entry it displays")
	}
	select {
	case <-subB.ch:
		t.Fatal("B already has the response it asked for; it needs no push")
	default:
	}
}

func TestUnleasedEntryIsNeverRefreshedInTheBackground(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})

	_, err := s.Fetch(context.Background(), get(u.url("/idle"), time.Minute, "A", nil))
	require.NoError(t, err)
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, 1, u.count("/idle"))
}

func TestResetDropsTheAbandonedQuery(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	interval := 40 * time.Millisecond
	_, err := s.Fetch(context.Background(), get(u.url("/defbe"), time.Minute, "A", list("defbe", true, interval)))
	require.NoError(t, err)
	eventually(t, func() bool { return u.count("/defbe") >= 3 }, "first tab refreshes while displayed")

	// Navigate to another tab: same slot, Reset.
	_, err = s.Fetch(context.Background(), get(u.url("/mine"), time.Minute, "A", list("mine", true, interval)))
	require.NoError(t, err)
	time.Sleep(2 * interval) // let an in-flight refresh land
	frozen := u.count("/defbe")
	eventually(t, func() bool { return u.count("/mine") >= 4 }, "new tab refreshes")
	require.Equal(t, frozen, u.count("/defbe"), "the tab nobody displays is no longer fetched")
}

func TestPagesJoinTheListLeaseAndRefreshOfPageOneDropsThem(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	interval := 40 * time.Millisecond
	_, err := s.Fetch(context.Background(), get(u.url("/p1"), time.Minute, "A", list("q", true, interval)))
	require.NoError(t, err)
	_, err = s.Fetch(context.Background(), get(u.url("/p2"), time.Minute, "A", list("q", false, interval)))
	require.NoError(t, err)
	eventually(t, func() bool { return u.count("/p1") >= 3 && u.count("/p2") >= 3 }, "both pages are kept fresh")

	// A soft refresh re-asks page one only and replaces the list.
	_, err = s.Fetch(context.Background(), get(u.url("/p1"), 0, "A", list("q", true, interval)))
	require.NoError(t, err)
	time.Sleep(2 * interval)
	frozen := u.count("/p2")
	time.Sleep(4 * interval)
	require.Equal(t, frozen, u.count("/p2"), "page two is dropped once the list is replaced by page one")
}

func TestLateResponseFromAnotherGroupDoesNotTakeALease(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	interval := 40 * time.Millisecond
	_, err := s.Fetch(context.Background(), get(u.url("/now"), time.Minute, "A", list("now", true, interval)))
	require.NoError(t, err)
	// A page-two request for a tab the user already left.
	_, err = s.Fetch(context.Background(), get(u.url("/left"), time.Minute, "A", list("left", false, interval)))
	require.NoError(t, err)
	time.Sleep(6 * interval)
	require.Equal(t, 1, u.count("/left"))
	require.GreaterOrEqual(t, u.count("/now"), 3)
}

func TestDisconnectedInstanceLeasesAreDropped(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	sub := s.subscribe("A")

	interval := 40 * time.Millisecond
	_, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "A", list("q", true, interval)))
	require.NoError(t, err)
	eventually(t, func() bool { return u.count("/tab") >= 3 }, "refreshes while connected")

	s.unsubscribe("A", sub)
	time.Sleep(2 * interval)
	frozen := u.count("/tab")
	time.Sleep(6 * interval)
	require.Equal(t, frozen, u.count("/tab"), "a closed instance stops costing upstream calls")
}

func TestLeaseExpiresWithoutRenewal(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{MinLeaseTTL: 150 * time.Millisecond})

	// ttl = max(3*20ms, 150ms) = 150ms, and no instance renews it.
	_, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "A", list("q", true, 20*time.Millisecond)))
	require.NoError(t, err)
	time.Sleep(400 * time.Millisecond)
	frozen := u.count("/tab")
	require.Greater(t, frozen, 1, "refreshed while the lease was alive")
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, frozen, u.count("/tab"), "an unrenewed lease lapses")
}

func TestInvalidateForcesRefetch(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})

	_, err := s.Fetch(context.Background(), get(u.url("/a"), time.Hour, "A", nil))
	require.NoError(t, err)
	res, err := s.Fetch(context.Background(), get(u.url("/a"), time.Hour, "A", nil))
	require.NoError(t, err)
	require.True(t, res.Cached)

	s.Invalidate()
	res, err = s.Fetch(context.Background(), get(u.url("/a"), time.Hour, "A", nil))
	require.NoError(t, err)
	require.False(t, res.Cached)
	require.Equal(t, 2, u.count("/a"))
}

func TestEtagRevalidationCostsNoRateLimit(t *testing.T) {
	u := newFakeUpstream(t)
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Etag", `"v1"`)
		fmt.Fprint(w, `{"notifications":1}`)
	})
	s, _ := run(t, Options{})

	_, err := s.Fetch(context.Background(), get(u.url("/n"), time.Minute, "A", nil))
	require.NoError(t, err)
	res, err := s.Fetch(context.Background(), get(u.url("/n"), 0, "A", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.Status, "a 304 is turned back into the cached 200")
	require.Equal(t, `{"notifications":1}`, string(res.Body))
	require.Equal(t, int64(1), s.Status().Revalidated)
}

func TestUpstreamFailureServesStaleCopy(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})

	first, err := s.Fetch(context.Background(), get(u.url("/a"), time.Minute, "A", nil))
	require.NoError(t, err)

	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		http.Error(w, "boom", http.StatusBadGateway)
	})
	res, err := s.Fetch(context.Background(), get(u.url("/a"), 0, "A", nil))
	require.NoError(t, err)
	require.True(t, res.Stale)
	require.Equal(t, first.Body, res.Body)
}

func TestClientErrorsAreReturnedNotCached(t *testing.T) {
	u := newFakeUpstream(t)
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		http.Error(w, "nope", http.StatusUnauthorized)
	})
	s, _ := run(t, Options{})

	res, err := s.Fetch(context.Background(), get(u.url("/a"), time.Minute, "A", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, res.Status)

	u.setRespond(nil)
	res, err = s.Fetch(context.Background(), get(u.url("/a"), time.Minute, "A", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.Status, "a failed response is not remembered")
}

func TestGraphQLErrorPayloadKeepsTheGoodCopy(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{})
	req := get(u.url("/graphql"), 0, "A", nil)
	req.Method = http.MethodPost
	req.Body = []byte(`{"query":"query X { viewer { login } }"}`)

	good, err := s.Fetch(context.Background(), req)
	require.NoError(t, err)

	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		fmt.Fprint(w, `{"errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`)
	})
	res, err := s.Fetch(context.Background(), req)
	require.NoError(t, err)
	require.True(t, res.Stale)
	require.Equal(t, good.Body, res.Body)
}

func TestExhaustedRateLimitPausesBackgroundRefresh(t *testing.T) {
	u := newFakeUpstream(t)
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("X-RateLimit-Resource", "graphql")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "10")
		w.Header().Set("X-RateLimit-Reset", reset)
		fmt.Fprint(w, `{"data":{}}`)
	})
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	interval := 30 * time.Millisecond
	_, err := s.Fetch(context.Background(), get(u.url("/tab"), time.Minute, "A", list("q", true, interval)))
	require.NoError(t, err)
	time.Sleep(10 * interval)
	require.Equal(t, 1, u.count("/tab"), "below the reserve the daemon leaves the budget alone")

	// Explicit requests still go through.
	res, err := s.Fetch(context.Background(), get(u.url("/tab"), 0, "A", nil))
	require.NoError(t, err)
	require.False(t, res.Cached)
	require.Equal(t, 10, s.Status().RateLimits["graphql"].Remaining)
}

func TestGovernorStretchesIntervalsAsBudgetDrains(t *testing.T) {
	g := newGovernor()
	now := time.Now()
	set := func(remaining int) {
		g.observe(http.Header{
			"X-Ratelimit-Resource":  {"graphql"},
			"X-Ratelimit-Limit":     {"5000"},
			"X-Ratelimit-Remaining": {strconv.Itoa(remaining)},
			"X-Ratelimit-Reset":     {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)},
		})
	}
	for _, tc := range []struct {
		remaining int
		factor    float64
		blocked   bool
	}{
		{5000, 1, false},
		{2500, 1, false},
		{2000, 2, false},
		{1000, 4, false},
		{400, 8, false},
		{20, 8, true},
	} {
		set(tc.remaining)
		require.Equal(t, tc.factor, g.factor("graphql", now), "remaining=%d", tc.remaining)
		require.Equal(t, tc.blocked, g.blocked("graphql", now), "remaining=%d", tc.remaining)
	}
	require.Equal(t, 1.0, g.factor("unknown", now))
	require.False(t, g.blocked("graphql", now.Add(2*time.Hour)), "an expired window imposes nothing")
}

func TestUnleasedEntriesAgeOut(t *testing.T) {
	u := newFakeUpstream(t)
	s, _ := run(t, Options{EntryTTL: 50 * time.Millisecond})
	_, err := s.Fetch(context.Background(), get(u.url("/a"), time.Minute, "A", nil))
	require.NoError(t, err)

	s.mu.Lock()
	s.evictLocked(time.Now().Add(time.Second))
	n := len(s.entries)
	s.mu.Unlock()
	require.Zero(t, n)
}

func TestExitsWhenIdle(t *testing.T) {
	dir, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	defer os.RemoveAll(dir)
	ln, err := Listen(filepath.Join(dir, "c.sock"))
	require.NoError(t, err)
	s := NewServer(Options{Tick: 10 * time.Millisecond, IdleExit: 100 * time.Millisecond})
	done := make(chan error, 1)
	go func() { done <- s.Serve(context.Background(), ln) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("an unused daemon should exit")
	}
}

func TestListenReplacesDeadSocketAndRefusesLiveOne(t *testing.T) {
	dir, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "c.sock")

	ln, err := Listen(path)
	require.NoError(t, err)
	_, err = Listen(path)
	require.ErrorIs(t, err, ErrAlreadyRunning)

	// Closing a unix listener removes the file; recreate a stale one.
	ln.Close()
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	ln2, err := Listen(path)
	require.NoError(t, err, "a leftover socket file from a dead daemon is replaced")
	ln2.Close()
}

func TestSocketDirectoryMustBePrivateAndOurs(t *testing.T) {
	base, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	defer os.RemoveAll(base)

	private := filepath.Join(base, "private")
	require.NoError(t, os.Mkdir(private, 0o700))
	require.NoError(t, checkSocketDir(private))
	require.NoError(t, checkSocketDir(filepath.Join(base, "missing")), "a directory not created yet is fine")

	open := filepath.Join(base, "open")
	require.NoError(t, os.Mkdir(open, 0o755))
	require.NoError(t, os.Chmod(open, 0o755))
	require.ErrorContains(t, checkSocketDir(open), "must not be accessible")

	_, err = Listen(filepath.Join(open, "c.sock"))
	require.Error(t, err, "the daemon will not serve from a directory others can reach")

	_, err = Start(Settings{
		Interval: time.Minute,
		Socket:   filepath.Join(open, "c.sock"),
		Spawn:    func(string) error { t.Fatal("must not spawn"); return nil },
	})
	require.Error(t, err, "the client will not send credentials to such a socket")
}

func TestPaceFitsDemandToTheRemainingBudget(t *testing.T) {
	g := newGovernor()
	now := time.Now()
	set := func(remaining int, resetIn time.Duration) {
		g.observe(http.Header{
			"X-Ratelimit-Resource":  {"graphql"},
			"X-Ratelimit-Limit":     {"5000"},
			"X-Ratelimit-Remaining": {strconv.Itoa(remaining)},
			"X-Ratelimit-Reset":     {strconv.FormatInt(now.Add(resetIn).Unix(), 10)},
		})
	}
	// Demand in points/second for E displayed entries at a 5s interval, each
	// refresh costing 2 points (measured for gh-dash's queries).
	demand := func(entries int, interval float64) float64 { return float64(entries) * 2 / interval }

	set(5000, time.Hour) // a fresh window: 0.7 * 4975 / 3600 = 0.97 points/s
	require.Equal(t, 1.0, g.pace("graphql", now, demand(2, 5)), "one instance fits at 5s")
	require.InDelta(t, 1.65, g.pace("graphql", now, demand(4, 5)), 0.02)
	require.InDelta(t, 3.31, g.pace("graphql", now, demand(8, 5)), 0.02, "eight entries at 5s must stretch to about 16s")

	set(500, 10*time.Minute)                                             // late in a window that was spent fast
	require.InDelta(t, 2.88, g.pace("graphql", now, demand(4, 5)), 0.02) // 1.6 / (0.7*475/600)

	set(20, time.Hour)
	require.Equal(t, 1.0, g.pace("graphql", now, demand(8, 5)), "an exhausted budget is blocked() territory, not pacing")
	require.Equal(t, 1.0, g.pace("unknown", now, 100), "no rate-limit data, no pacing")

	// Spending exactly what the pacing allows never exhausts the window: the
	// stretched interval times the allowed rate equals the demand.
	set(5000, time.Hour)
	f := g.pace("graphql", now, demand(8, 5))
	allowed := budgetShare * 4975 / 3600.0
	require.InDelta(t, allowed, demand(8, 5)/f, 1e-3)
}

func TestSchedulerStretchesRefreshesWhenDemandExceedsTheBudget(t *testing.T) {
	u := newFakeUpstream(t)
	reset := strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("X-RateLimit-Resource", "graphql")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4000") // 80%: the coarse ladder stays at 1
		w.Header().Set("X-RateLimit-Reset", reset)
		fmt.Fprint(w, `{"data":{}}`)
	})
	s, _ := run(t, Options{CostPerCall: 2})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	// Four entries asked to refresh every 30ms: 4*2/0.03 = 267 points/s,
	// against about 46 points/s the budget allows in a one-minute window.
	interval := 30 * time.Millisecond
	for i := range 4 {
		reset := i == 0
		_, err := s.Fetch(context.Background(), get(u.url(fmt.Sprint("/q", i)), time.Minute, "A", &LeaseSpec{
			Slot: SlotList, Group: "g", Reset: reset, IntervalMS: interval.Milliseconds(),
		}))
		require.NoError(t, err)
	}
	time.Sleep(600 * time.Millisecond)

	total := 0
	for i := range 4 {
		total += u.count(fmt.Sprint("/q", i))
	}
	require.Less(t, total, 40, "unpaced, 4 entries at 30ms would make 80+ calls in 600ms")
	require.Greater(t, total, 4, "but it keeps refreshing")
	require.Greater(t, s.Status().Pace["graphql"], 4.0, "status reports the stretch")
}

func TestRefreshCadenceIsMeasuredFromFetchStartNotCompletion(t *testing.T) {
	u := newFakeUpstream(t)
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) {
		time.Sleep(150 * time.Millisecond) // a slow GitHub response
		fmt.Fprintf(w, `{"n":%d}`, n)
	})
	s, _ := run(t, Options{})
	sub := s.subscribe("A")
	defer s.unsubscribe("A", sub)

	interval := 250 * time.Millisecond
	_, err := s.Fetch(context.Background(), get(u.url("/slow"), time.Minute, "A", list("q", true, interval)))
	require.NoError(t, err)
	start := time.Now()
	time.Sleep(2 * time.Second)

	// Every 250ms from fetch start gives about 8 calls in 2s. Counting from
	// completion would be every 400ms: about 5.
	n := u.count("/slow")
	require.GreaterOrEqual(t, n, 8, "calls in %s after the first: %d", time.Since(start).Round(time.Millisecond), n)
}
