package cachedaemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// daemonHarness lets a test stand in for the process spawner: "spawning"
// starts an in-process Server on the requested socket.
type daemonHarness struct {
	t      *testing.T
	sock   string
	opts   Options
	spawns atomic.Int32
	last   atomic.Pointer[Server]
	// noSpawn makes starting a daemon fail, simulating a machine where it
	// cannot run.
	noSpawn atomic.Bool
}

func newHarness(t *testing.T, opts Options) *daemonHarness {
	t.Helper()
	dir, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	if opts.Tick == 0 {
		opts.Tick = 10 * time.Millisecond
	}
	return &daemonHarness{t: t, sock: filepath.Join(dir, "c.sock"), opts: opts}
}

func (h *daemonHarness) spawn(socket string) error {
	if h.noSpawn.Load() {
		return errors.New("cannot start a daemon here")
	}
	h.spawns.Add(1)
	ln, err := Listen(socket)
	if errors.Is(err, ErrAlreadyRunning) {
		// `cache-daemon run` exits quietly when another daemon won the race.
		return nil
	}
	if err != nil {
		return err
	}
	s := NewServer(h.opts)
	h.last.Store(s)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, ln); close(done) }()
	h.t.Cleanup(func() { cancel(); <-done })
	return nil
}

func (h *daemonHarness) start(interval time.Duration, buildTime int64) *Shared {
	h.t.Helper()
	sh, err := Start(Settings{
		Interval:  interval,
		Socket:    h.sock,
		Spawn:     h.spawn,
		BuildTime: buildTime,
	})
	require.NoError(h.t, err)
	h.t.Cleanup(sh.Close)
	return sh
}

func graphqlPost(t *testing.T, c *http.Client, url, query string) (*http.Response, string) {
	t.Helper()
	body := fmt.Sprintf(`{"query":%q}`, query)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	req.Header.Set("Authorization", "token t")
	resp, err := c.Do(req)
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resp.Body.Close()
	return resp, string(b)
}

func httpGet(t *testing.T, c *http.Client, url string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "token t")
	resp, err := c.Do(req)
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resp.Body.Close()
	return resp, string(b)
}

func TestInstancesShareGETsAndQueriesThroughTheTransport(t *testing.T) {
	u := newFakeUpstream(t)
	h := newHarness(t, Options{})
	a := &http.Client{Transport: h.start(time.Minute, 0).Transport()}
	b := &http.Client{Transport: h.start(time.Minute, 0).Transport()}
	require.EqualValues(t, 1, h.spawns.Load(), "the second instance finds the daemon already running")

	resp, body := httpGet(t, a, u.url("/rest"))
	require.Equal(t, "miss", resp.Header.Get("X-Gh-Dash-Cache"))
	resp, body2 := httpGet(t, b, u.url("/rest"))
	require.Equal(t, "hit", resp.Header.Get("X-Gh-Dash-Cache"))
	require.Equal(t, body, body2)
	require.Equal(t, 1, u.count("/rest"))

	_, q1 := graphqlPost(t, a, u.url("/graphql"), "query Search { viewer { login } }")
	_, q2 := graphqlPost(t, b, u.url("/graphql"), "query Search { viewer { login } }")
	require.Equal(t, q1, q2)
	_, _ = graphqlPost(t, b, u.url("/graphql"), "query Other { viewer { id } }")
	require.Equal(t, 2, u.count("/graphql"), "identical queries share a call; a different query does not")
}

func TestMutationsBypassTheDaemon(t *testing.T) {
	u := newFakeUpstream(t)
	h := newHarness(t, Options{})
	c := &http.Client{Transport: h.start(time.Minute, 0).Transport()}
	srv := h.last.Load()
	before := srv.Status().Requests

	for range 3 {
		_, _ = graphqlPost(t, c, u.url("/graphql"), "mutation Approve { approve(input: {}) { id } }")
	}
	req, err := http.NewRequest(http.MethodPost, u.url("/rest/write"), bytes.NewReader([]byte("{}")))
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	resp.Body.Close()

	require.Equal(t, 4, u.count("/graphql")+u.count("/rest/write"), "every write reaches GitHub")
	require.Equal(t, before, srv.Status().Requests, "writes never touch the cache")
}

func TestTransportFallsBackToDirectCallsWhenTheDaemonDies(t *testing.T) {
	u := newFakeUpstream(t)
	h := newHarness(t, Options{})
	sh := h.start(time.Minute, 0)
	c := &http.Client{Transport: sh.Transport()}

	_, _ = httpGet(t, c, u.url("/a"))
	require.True(t, sh.Healthy())

	h.noSpawn.Store(true) // it cannot be brought back
	h.last.Load().Stop()
	eventually(t, func() bool {
		_, err := NewClient(h.sock).Status(context.Background())
		return err != nil
	}, "daemon stops")

	resp, body := httpGet(t, c, u.url("/a"))
	require.Equal(t, http.StatusOK, resp.StatusCode, "the request still succeeds")
	require.NotEmpty(t, body)
	require.Empty(t, resp.Header.Get("X-Gh-Dash-Cache"), "it went straight to GitHub")
	require.False(t, sh.Healthy(), "callers are told to fall back to their own polling gate")
}

func TestCanceledRequestIsNotMistakenForADeadDaemon(t *testing.T) {
	u := newFakeUpstream(t)
	u.setRespond(func(w http.ResponseWriter, r *http.Request, n int) { time.Sleep(300 * time.Millisecond) })
	h := newHarness(t, Options{})
	sh := h.start(time.Minute, 0)
	c := &http.Client{Transport: sh.Transport()}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.url("/slow"), nil)
	require.NoError(t, err)
	_, err = c.Do(req)
	require.Error(t, err)
	require.True(t, sh.Healthy())
}

func TestStartRunsTheSpawnerOnlyWhenNoDaemonIsUp(t *testing.T) {
	h := newHarness(t, Options{})
	h.start(time.Minute, 0)
	h.start(time.Minute, 0)
	require.EqualValues(t, 1, h.spawns.Load())
}

func TestStartFailsCleanlyWhenTheDaemonCannotBeStarted(t *testing.T) {
	_, err := Start(Settings{
		Interval: time.Minute,
		Socket:   filepath.Join(os.TempDir(), "ghd-none", "x.sock"),
		Spawn:    func(string) error { return fmt.Errorf("no binary") },
	})
	require.ErrorContains(t, err, "no binary")
}

func TestNewerBinaryReplacesAnOlderDaemon(t *testing.T) {
	h := newHarness(t, Options{BuildTime: 100})
	h.start(time.Minute, 100)
	require.EqualValues(t, 1, h.spawns.Load())

	// An older binary must not evict a newer daemon.
	h.start(time.Minute, 50)
	require.EqualValues(t, 1, h.spawns.Load())

	h.opts.BuildTime = 200
	h.start(time.Minute, 200)
	require.GreaterOrEqual(t, h.spawns.Load(), int32(2), "a newer build replaces the stale daemon")
	st, err := NewClient(h.sock).Status(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 200, st.BuildTime)
}

func TestBackgroundRefreshSignalsTheInstanceThatDisplaysIt(t *testing.T) {
	u := newFakeUpstream(t)
	h := newHarness(t, Options{})
	sh := h.start(50*time.Millisecond, 0)
	c := &http.Client{Transport: sh.Transport()}

	// The event stream must be attached before refreshes can be pushed.
	eventually(t, func() bool { return h.last.Load().Status().Instances == 1 }, "instance subscribed")

	ctx := WithLease(context.Background(), Lease{Slot: SlotList, Group: "q", Reset: true})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.url("/tab"), nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	resp.Body.Close()

	select {
	case <-sh.Updates():
	case <-time.After(3 * time.Second):
		t.Fatal("no push after a background refresh")
	}
	require.Greater(t, u.count("/tab"), 1)

	st, err := sh.Status()
	require.NoError(t, err)
	require.Equal(t, 1, st.Leased)
}

func TestClosingAnInstanceReleasesItsLeases(t *testing.T) {
	u := newFakeUpstream(t)
	h := newHarness(t, Options{})
	sh := h.start(40*time.Millisecond, 0)
	c := &http.Client{Transport: sh.Transport()}
	eventually(t, func() bool { return h.last.Load().Status().Instances == 1 }, "instance subscribed")

	ctx := WithLease(context.Background(), Lease{Slot: SlotDetail, Group: "pr", Reset: true})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.url("/pr"), nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	eventually(t, func() bool { return u.count("/pr") >= 3 }, "refreshing while open")

	sh.Close()
	eventually(t, func() bool { return h.last.Load().Status().Instances == 0 }, "unsubscribed")
	time.Sleep(100 * time.Millisecond)
	frozen := u.count("/pr")
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, frozen, u.count("/pr"))
}

func TestInvalidateThroughTheClient(t *testing.T) {
	u := newFakeUpstream(t)
	h := newHarness(t, Options{})
	sh := h.start(time.Hour, 0)
	c := &http.Client{Transport: sh.Transport()}

	_, _ = httpGet(t, c, u.url("/a"))
	resp, _ := httpGet(t, c, u.url("/a"))
	require.Equal(t, "hit", resp.Header.Get("X-Gh-Dash-Cache"))
	sh.Invalidate()
	resp, _ = httpGet(t, c, u.url("/a"))
	require.Equal(t, "miss", resp.Header.Get("X-Gh-Dash-Cache"))
}

func TestInstanceBringsTheDaemonBackWithoutAnyRequests(t *testing.T) {
	h := newHarness(t, Options{})
	sh := h.start(time.Minute, 0)
	eventually(t, func() bool { return h.last.Load().Status().Instances == 1 }, "instance subscribed")
	require.EqualValues(t, 1, h.spawns.Load())

	h.last.Load().Stop()

	// No request is made: the event stream ending is enough to notice.
	eventually(t, func() bool { return h.spawns.Load() == 2 }, "daemon is started again")
	eventually(t, func() bool { return sh.Healthy() }, "instance is healthy again")
	eventually(t, func() bool { return h.last.Load().Status().Instances == 1 }, "instance resubscribed to the new daemon")
}
