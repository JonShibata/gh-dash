package cachedaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// maxBody caps one upstream response held in memory.
const maxBody = 64 << 20

// Options configure a Server. The zero value is usable.
type Options struct {
	// Upstream performs the real GitHub calls. Defaults to
	// http.DefaultTransport.
	Upstream http.RoundTripper
	// MaxConcurrent bounds simultaneous upstream calls. GitHub's secondary
	// rate limits punish bursts, so the default is small.
	MaxConcurrent int
	// Tick is the scheduler period.
	Tick time.Duration
	// MinLeaseTTL is the shortest time a lease lives without renewal.
	// A lease lives max(3*interval, MinLeaseTTL).
	MinLeaseTTL time.Duration
	// EntryTTL is how long an unleased response stays cached after its
	// last use. It makes revisiting a tab shortly after leaving it cheap.
	EntryTTL time.Duration
	// MaxEntries bounds the cache size.
	MaxEntries int
	// CostPerCall is the assumed rate-limit cost, in points, of one
	// refresh. It sizes the pacing of background refreshes. Defaults to 1.
	CostPerCall float64
	// IdleExit makes Serve return after this long with no connected
	// instances and no leases. 0 disables it.
	IdleExit time.Duration
	// BuildTime identifies the daemon binary; reported in Status.
	BuildTime int64
	Logf      func(format string, args ...any)
	Now       func() time.Time
}

func (o *Options) defaults() {
	if o.Upstream == nil {
		o.Upstream = http.DefaultTransport
	}
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = 2
	}
	if o.Tick <= 0 {
		o.Tick = 250 * time.Millisecond
	}
	if o.MinLeaseTTL <= 0 {
		o.MinLeaseTTL = 30 * time.Second
	}
	if o.EntryTTL <= 0 {
		o.EntryTTL = 30 * time.Minute
	}
	if o.MaxEntries <= 0 {
		o.MaxEntries = 512
	}
	if o.CostPerCall <= 0 {
		o.CostPerCall = defaultCostPerCall
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

type cachedResp struct {
	status int
	header http.Header
	body   []byte
}

// call is one in-flight upstream fetch shared by every waiter.
type call struct {
	done chan struct{}
	res  FetchResponse
	err  error
}

func (c *call) wait(ctx context.Context) (FetchResponse, error) {
	select {
	case <-c.done:
		return c.res, c.err
	case <-ctx.Done():
		return FetchResponse{}, ctx.Err()
	}
}

type holder struct{ inst, slot string }

type slot struct {
	group    string
	keys     map[string]struct{}
	expires  time.Time
	interval time.Duration
}

type entry struct {
	key     string
	method  string
	url     string
	header  http.Header
	body    []byte
	graphql bool

	resp      *cachedResp
	fetchedAt time.Time
	// lastStart is when the latest upstream fetch began. Refresh cadence is
	// measured from it, not from fetchedAt, so slow responses do not
	// stretch the interval.
	lastStart time.Time
	invalid   bool
	inflight  *call
	failures  int
	nextTry   time.Time
	resource  string
	lastAsk   time.Time
	holders   map[holder]struct{}
}

type subscriber struct {
	ch      chan struct{}
	pending int
}

// Server is the shared cache. Create one with NewServer and run it with
// Serve.
type Server struct {
	opts Options
	http *http.Client
	gov  *governor
	sem  chan struct{}

	mu         sync.Mutex
	entries    map[string]*entry
	slots      map[holder]*slot
	subs       map[string]*subscriber
	lastActive time.Time
	started    time.Time
	tickCount  int

	paceMu   sync.Mutex
	lastPace map[string]float64

	requests       atomic.Int64
	hits           atomic.Int64
	coalesced      atomic.Int64
	upstream       atomic.Int64
	revalidated    atomic.Int64
	upstreamErrors atomic.Int64

	baseCtx    context.Context
	baseCancel context.CancelFunc
	done       chan struct{}
	stopMu     sync.Mutex
	stopped    bool
}

// NewServer returns a Server that has not started serving.
func NewServer(opts Options) *Server {
	opts.defaults()
	now := opts.Now()
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Server{
		opts:       opts,
		http:       &http.Client{Transport: opts.Upstream, Timeout: 60 * time.Second},
		gov:        newGovernor(),
		sem:        make(chan struct{}, opts.MaxConcurrent),
		entries:    map[string]*entry{},
		slots:      map[holder]*slot{},
		subs:       map[string]*subscriber{},
		lastActive: now,
		started:    now,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
		done:       make(chan struct{}),
	}
}

// Stop makes Serve return.
func (s *Server) Stop() {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	if !s.stopped {
		s.stopped = true
		close(s.done)
		s.baseCancel()
	}
}

// ErrAlreadyRunning is returned by Listen when a live daemon owns the socket.
var ErrAlreadyRunning = errors.New("cache daemon already running")

// Listen binds the unix socket at path. A leftover socket file from a dead
// daemon is replaced; a live one yields ErrAlreadyRunning.
func Listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := checkSocketDir(dir); err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		ln, err := net.Listen("unix", path)
		if err == nil {
			_ = os.Chmod(path, 0o600)
			return ln, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, err
		}
		conn, derr := net.DialTimeout("unix", path, 500*time.Millisecond)
		if derr == nil {
			conn.Close()
			return nil, ErrAlreadyRunning
		}
		_ = os.Remove(path)
	}
	return nil, fmt.Errorf("cannot bind %s", path)
}

// Serve runs the daemon on ln until Stop is called, ctx is done or the
// idle timeout fires.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/fetch", s.handleFetch)
	mux.HandleFunc("/v1/events", s.handleEvents)
	mux.HandleFunc("/v1/status", s.handleStatus)
	mux.HandleFunc("/v1/invalidate", s.handleInvalidate)
	mux.HandleFunc("/v1/shutdown", s.handleShutdown)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	go s.scheduler(ctx)

	var err error
	select {
	case <-ctx.Done():
	case <-s.done:
	case err = <-errc:
	}
	s.Stop()
	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	_ = srv.Close()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func keyOf(fr FetchRequest) string {
	h := sha256.New()
	hdr := http.Header(fr.Header)
	for _, part := range [][]byte{
		[]byte(fr.Method), []byte(fr.URL), fr.Body,
		[]byte(hdr.Get("Authorization")), []byte(hdr.Get("Accept")),
	} {
		h.Write(part)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cloneHeader(h http.Header) http.Header {
	out := make(http.Header, len(h))
	for k, v := range h {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func validate(fr FetchRequest) error {
	if fr.Method == "" || fr.URL == "" {
		return errors.New("method and url are required")
	}
	if !strings.HasPrefix(fr.URL, "https://") && !strings.HasPrefix(fr.URL, "http://") {
		return errors.New("url must be http or https")
	}
	return nil
}

func (e *entry) fresh(now time.Time, maxAge time.Duration) bool {
	return e.resp != nil && !e.invalid && maxAge > 0 && now.Sub(e.fetchedAt) <= maxAge
}

func (e *entry) snapshot(cached, stale bool) FetchResponse {
	return FetchResponse{
		Status:      e.resp.status,
		Header:      e.resp.header,
		Body:        e.resp.body,
		FetchedAtMS: e.fetchedAt.UnixMilli(),
		Cached:      cached,
		Stale:       stale,
	}
}

// Fetch returns the response for fr, from cache when it is fresh enough
// and from one shared upstream call otherwise.
func (s *Server) Fetch(ctx context.Context, fr FetchRequest) (FetchResponse, error) {
	if err := validate(fr); err != nil {
		return FetchResponse{}, err
	}
	s.requests.Add(1)
	key := keyOf(fr)
	maxAge := time.Duration(fr.MaxAgeMS) * time.Millisecond
	now := s.opts.Now()

	s.mu.Lock()
	s.lastActive = now
	e := s.entries[key]
	if e == nil {
		e = &entry{
			key:     key,
			method:  fr.Method,
			url:     fr.URL,
			header:  cloneHeader(fr.Header),
			body:    fr.Body,
			graphql: strings.HasSuffix(strings.SplitN(fr.URL, "?", 2)[0], "/graphql"),
			holders: map[holder]struct{}{},
			lastAsk: now,
		}
		s.entries[key] = e
		s.evictLocked(now)
	}
	e.lastAsk = now
	s.touchLeaseLocked(fr, e, now)

	if e.fresh(now, maxAge) {
		res := e.snapshot(true, false)
		s.mu.Unlock()
		s.hits.Add(1)
		return res, nil
	}
	if c := e.inflight; c != nil {
		s.mu.Unlock()
		s.coalesced.Add(1)
		return c.wait(ctx)
	}
	c := &call{done: make(chan struct{})}
	e.inflight = c
	e.lastStart = now
	s.mu.Unlock()

	go s.doFetch(e, c, fr.Inst, false)
	return c.wait(ctx)
}

// touchLeaseLocked records that fr.Inst is displaying e. s.mu must be held.
func (s *Server) touchLeaseLocked(fr FetchRequest, e *entry, now time.Time) {
	l := fr.Lease
	if l == nil || fr.Inst == "" || l.Slot == "" {
		return
	}
	h := holder{fr.Inst, l.Slot}
	sl := s.slots[h]
	if sl == nil {
		sl = &slot{group: l.Group, keys: map[string]struct{}{}}
		s.slots[h] = sl
	}
	if l.Reset {
		for k := range sl.keys {
			if k == e.key {
				continue
			}
			if old := s.entries[k]; old != nil {
				delete(old.holders, h)
			}
			delete(sl.keys, k)
		}
		sl.group = l.Group
	} else if sl.group != l.Group {
		return
	}
	sl.keys[e.key] = struct{}{}
	e.holders[h] = struct{}{}
	interval := time.Duration(l.IntervalMS) * time.Millisecond
	if interval <= 0 {
		interval = 30 * time.Second
	}
	sl.interval = interval
	ttl := 3 * interval
	if ttl < s.opts.MinLeaseTTL {
		ttl = s.opts.MinLeaseTTL
	}
	sl.expires = now.Add(ttl)
}

// activeIntervalLocked returns the fastest refresh interval wanted by a
// live lease on e. s.mu must be held.
func (s *Server) activeIntervalLocked(e *entry, now time.Time) (time.Duration, bool) {
	var best time.Duration
	found := false
	for h := range e.holders {
		sl := s.slots[h]
		if sl == nil || now.After(sl.expires) {
			delete(e.holders, h)
			continue
		}
		if _, ok := sl.keys[e.key]; !ok {
			delete(e.holders, h)
			continue
		}
		if !found || sl.interval < best {
			best, found = sl.interval, true
		}
	}
	return best, found
}

// doFetch performs the upstream call for e and publishes the result to c.
// asker is the instance that triggered it, which needs no push.
func (s *Server) doFetch(e *entry, c *call, asker string, haveSem bool) {
	if !haveSem {
		select {
		case s.sem <- struct{}{}:
		case <-s.done:
			s.finish(e, c, upstreamResult{}, errors.New("cache daemon stopping"), asker)
			return
		}
	}
	res, err := s.upstreamCall(e)
	<-s.sem
	s.finish(e, c, res, err, asker)
}

type upstreamResult struct {
	status int
	header http.Header
	body   []byte
}

func (s *Server) upstreamCall(e *entry) (upstreamResult, error) {
	s.mu.Lock()
	etag := ""
	if e.resp != nil && e.method == http.MethodGet {
		etag = e.resp.header.Get("Etag")
	}
	hdr := cloneHeader(e.header)
	s.mu.Unlock()

	for _, h := range []string{"Accept-Encoding", "Content-Length", "Connection"} {
		hdr.Del(h)
	}
	if etag != "" && hdr.Get("If-None-Match") == "" {
		hdr.Set("If-None-Match", etag)
	}
	ctx, cancel := context.WithTimeout(s.baseCtx, 60*time.Second)
	defer cancel()
	var body io.Reader
	if len(e.body) > 0 {
		body = bytes.NewReader(e.body)
	}
	req, err := http.NewRequestWithContext(ctx, e.method, e.url, body)
	if err != nil {
		return upstreamResult{}, err
	}
	req.Header = hdr
	s.upstream.Add(1)
	resp, err := s.http.Do(req)
	if err != nil {
		return upstreamResult{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return upstreamResult{}, err
	}
	return upstreamResult{status: resp.StatusCode, header: resp.Header, body: b}, nil
}

func graphqlSoftError(body []byte) bool {
	if !bytes.Contains(body, []byte(`"errors"`)) {
		return false
	}
	var p struct {
		Data   json.RawMessage `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(body, &p) != nil {
		return false
	}
	return len(p.Errors) > 0 && (len(p.Data) == 0 || string(p.Data) == "null")
}

func backoff(failures int) time.Duration {
	d := 2 * time.Second << min(failures, 6)
	return min(d, 2*time.Minute)
}

// finish stores the result of an upstream call, answers its waiters and
// pushes to the other instances that display the entry.
func (s *Server) finish(e *entry, c *call, up upstreamResult, err error, asker string) {
	now := s.opts.Now()
	s.mu.Lock()
	e.inflight = nil
	var notify []string
	switch {
	case err != nil:
		s.upstreamErrors.Add(1)
		e.failures++
		e.nextTry = now.Add(backoff(e.failures))
		c.res, c.err = s.staleOrErr(e, err)

	default:
		if res := s.gov.observe(up.header); res != "" {
			e.resource = res
		}
		switch {
		case up.status == http.StatusNotModified && e.resp != nil:
			s.revalidated.Add(1)
			e.fetchedAt = now
			e.invalid = false
			e.failures = 0
			e.nextTry = time.Time{}
			c.res = e.snapshot(false, false)
			notify = s.holderInstsLocked(e, asker)

		case up.status >= 200 && up.status < 300 &&
			!(e.graphql && graphqlSoftError(up.body)):
			e.resp = &cachedResp{status: up.status, header: up.header, body: up.body}
			e.fetchedAt = now
			e.invalid = false
			e.failures = 0
			e.nextTry = time.Time{}
			c.res = e.snapshot(false, false)
			notify = s.holderInstsLocked(e, asker)

		default:
			s.upstreamErrors.Add(1)
			e.failures++
			limited := retryAfter(up.status, up.header, now)
			wait := limited
			if wait == 0 {
				wait = backoff(e.failures)
			}
			e.nextTry = now.Add(wait)
			// A rate limit, a server error or a GraphQL error payload says
			// nothing about the data itself, so keep serving the old copy.
			transient := up.status >= 500 || limited > 0 ||
				(up.status == http.StatusOK && e.graphql)
			if transient && e.resp != nil {
				c.res = e.snapshot(true, true)
			} else {
				c.res = FetchResponse{
					Status:      up.status,
					Header:      up.header,
					Body:        up.body,
					FetchedAtMS: now.UnixMilli(),
				}
			}
		}
	}
	for _, inst := range notify {
		if sub := s.subs[inst]; sub != nil {
			sub.pending++
			select {
			case sub.ch <- struct{}{}:
			default:
			}
		}
	}
	s.mu.Unlock()
	close(c.done)
}

func (s *Server) staleOrErr(e *entry, err error) (FetchResponse, error) {
	if e.resp != nil {
		return e.snapshot(true, true), nil
	}
	return FetchResponse{}, err
}

// holderInstsLocked lists the instances with a live lease on e, except
// skip. s.mu must be held.
func (s *Server) holderInstsLocked(e *entry, skip string) []string {
	var out []string
	seen := map[string]bool{}
	now := s.opts.Now()
	for h := range e.holders {
		sl := s.slots[h]
		if sl == nil || now.After(sl.expires) || h.inst == skip || seen[h.inst] {
			continue
		}
		seen[h.inst] = true
		out = append(out, h.inst)
	}
	return out
}

// Invalidate marks every cached response stale. Leased entries refresh at
// once; the rest refetch on their next request.
func (s *Server) Invalidate() {
	s.mu.Lock()
	for _, e := range s.entries {
		e.invalid = true
		e.nextTry = time.Time{}
	}
	s.lastActive = s.opts.Now()
	s.mu.Unlock()
}

// scheduler refreshes leased entries, ages out idle ones and ends the
// process once nobody is using it.
func (s *Server) scheduler(ctx context.Context) {
	t := time.NewTicker(s.opts.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case <-t.C:
			s.schedule()
		}
	}
}

func (s *Server) schedule() {
	now := s.opts.Now()
	s.mu.Lock()
	s.tickCount++

	type due struct {
		e  *entry
		at time.Time
	}
	var dues []due
	leased := 0

	// First pass: what the leased entries would cost per second at their
	// requested intervals, per resource, so the budget can pace all of them.
	type leasedEntry struct {
		e        *entry
		interval time.Duration
	}
	var leasedEntries []leasedEntry
	demand := map[string]float64{}
	for _, e := range s.entries {
		iv, ok := s.activeIntervalLocked(e, now)
		if !ok {
			continue
		}
		leased++
		leasedEntries = append(leasedEntries, leasedEntry{e, iv})
		demand[e.resource] += s.opts.CostPerCall / iv.Seconds()
	}
	pace := map[string]float64{}
	for res, d := range demand {
		pace[res] = s.gov.pace(res, now, d)
	}
	s.setPace(pace)

	for _, le := range leasedEntries {
		e, iv := le.e, le.interval
		if e.inflight != nil || now.Before(e.nextTry) {
			continue
		}
		iv = time.Duration(float64(iv) * max(s.gov.factor(e.resource, now), pace[e.resource]))
		if e.resp == nil || e.invalid || now.Sub(e.lastStart) >= iv {
			if s.gov.blocked(e.resource, now) {
				continue
			}
			dues = append(dues, due{e, e.lastStart})
		}
	}
	sort.Slice(dues, func(i, j int) bool { return dues[i].at.Before(dues[j].at) })
	for _, d := range dues {
		if !s.tryAcquire() {
			break
		}
		c := &call{done: make(chan struct{})}
		d.e.inflight = c
		d.e.lastStart = now
		go s.doFetch(d.e, c, "", true)
	}
	if s.tickCount%30 == 0 {
		s.evictLocked(now)
	}
	idle := s.opts.IdleExit > 0 && len(s.subs) == 0 && leased == 0 &&
		now.Sub(s.lastActive) > s.opts.IdleExit
	s.mu.Unlock()
	if idle {
		s.opts.Logf("idle for %s, exiting", s.opts.IdleExit)
		s.Stop()
	}
}

func (s *Server) setPace(p map[string]float64) {
	s.paceMu.Lock()
	s.lastPace = p
	s.paceMu.Unlock()
}

func (s *Server) tryAcquire() bool {
	select {
	case s.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

// evictLocked drops unleased entries that have not been used for EntryTTL
// and, over MaxEntries, the least recently used unleased ones. s.mu must
// be held.
func (s *Server) evictLocked(now time.Time) {
	var idle []*entry
	for k, e := range s.entries {
		if e.inflight != nil {
			continue
		}
		if _, leased := s.activeIntervalLocked(e, now); leased {
			continue
		}
		if now.Sub(e.lastAsk) > s.opts.EntryTTL {
			delete(s.entries, k)
			continue
		}
		idle = append(idle, e)
	}
	if over := len(s.entries) - s.opts.MaxEntries; over > 0 {
		sort.Slice(idle, func(i, j int) bool { return idle[i].lastAsk.Before(idle[j].lastAsk) })
		for i := 0; i < over && i < len(idle); i++ {
			delete(s.entries, idle[i].key)
		}
	}
}

func (s *Server) subscribe(inst string) *subscriber {
	sub := &subscriber{ch: make(chan struct{}, 1)}
	s.mu.Lock()
	s.subs[inst] = sub
	s.lastActive = s.opts.Now()
	s.mu.Unlock()
	return sub
}

// unsubscribe removes the instance and drops its leases, unless a newer
// connection from the same instance has replaced sub.
func (s *Server) unsubscribe(inst string, sub *subscriber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subs[inst] != sub {
		return
	}
	delete(s.subs, inst)
	for h, sl := range s.slots {
		if h.inst != inst {
			continue
		}
		for k := range sl.keys {
			if e := s.entries[k]; e != nil {
				delete(e.holders, h)
			}
		}
		delete(s.slots, h)
	}
	s.lastActive = s.opts.Now()
}

// Status reports the daemon's counters and rate-limit view.
func (s *Server) Status() Status {
	now := s.opts.Now()
	s.mu.Lock()
	leased := 0
	for _, e := range s.entries {
		if _, ok := s.activeIntervalLocked(e, now); ok {
			leased++
		}
	}
	st := Status{
		Protocol:    ProtocolVersion,
		PID:         os.Getpid(),
		BuildTime:   s.opts.BuildTime,
		StartedUnix: s.started.Unix(),
		Entries:     len(s.entries),
		Leased:      leased,
		Instances:   len(s.subs),
	}
	s.mu.Unlock()
	st.Requests = s.requests.Load()
	st.Hits = s.hits.Load()
	st.Coalesced = s.coalesced.Load()
	st.Upstream = s.upstream.Load()
	st.Revalidated = s.revalidated.Load()
	st.UpstreamErrors = s.upstreamErrors.Load()
	st.RateLimits = s.gov.snapshot()
	s.paceMu.Lock()
	st.Pace = make(map[string]float64, len(s.lastPace))
	for k, v := range s.lastPace {
		if k != "" {
			st.Pace[k] = v
		}
	}
	s.paceMu.Unlock()
	return st
}

func (s *Server) handleFetch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var fr FetchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&fr); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.Fetch(r.Context(), fr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	inst := r.URL.Query().Get("inst")
	if inst == "" {
		http.Error(w, "inst is required", http.StatusBadRequest)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	sub := s.subscribe(inst)
	defer s.unsubscribe(inst, sub)

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	enc := json.NewEncoder(w)
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-sub.ch:
			s.mu.Lock()
			n := sub.pending
			sub.pending = 0
			s.mu.Unlock()
			if enc.Encode(Event{Updated: n}) != nil {
				return
			}
			fl.Flush()
		case <-keepalive.C:
			if enc.Encode(Event{}) != nil {
				return
			}
			fl.Flush()
		}
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.Status())
}

func (s *Server) handleInvalidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	s.Invalidate()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.Stop()
	}()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
