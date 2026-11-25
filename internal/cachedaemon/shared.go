package cachedaemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Settings configure Start.
type Settings struct {
	// Interval is how often displayed data is refreshed upstream.
	Interval time.Duration
	// Socket is the daemon socket. Defaults to DefaultSocketPath.
	Socket string
	// Base performs the calls the daemon cannot take (mutations) and every
	// call while the daemon is unreachable. Defaults to
	// http.DefaultTransport.
	Base http.RoundTripper
	// Spawn starts a daemon listening on socket. Defaults to re-executing
	// the current binary as `cache-daemon run`.
	Spawn func(socket string) error
	// BuildTime identifies this binary, to replace an older daemon.
	// Defaults to ExeBuildTime.
	BuildTime int64
}

// Shared is one instance's connection to the cache daemon.
type Shared struct {
	cfg      Settings
	client   *Client
	interval time.Duration
	updates  chan struct{}
	cancel   context.CancelFunc

	mu            sync.Mutex
	degradedUntil time.Time
	retrying      bool
}

// degradedRetry is how long an instance goes direct after losing the
// daemon before it tries to reconnect.
const degradedRetry = 15 * time.Second

// ExeBuildTime returns the modification time of the running binary, as
// Unix nanoseconds, or 0 if it cannot be read.
func ExeBuildTime() int64 {
	exe, err := os.Executable()
	if err != nil {
		return 0
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return 0
	}
	return fi.ModTime().UnixNano()
}

// Start connects to the daemon, starting it if needed, and begins
// listening for pushes. It returns an error if no compatible daemon can be
// reached; callers then keep talking to GitHub directly.
func Start(cfg Settings) (*Shared, error) {
	if cfg.Interval <= 0 {
		return nil, errors.New("cachedaemon: interval must be positive")
	}
	if cfg.Socket == "" {
		cfg.Socket = DefaultSocketPath()
	}
	if cfg.Base == nil {
		cfg.Base = http.DefaultTransport
	}
	if cfg.Spawn == nil {
		cfg.Spawn = spawnDaemon
	}
	if cfg.BuildTime == 0 {
		cfg.BuildTime = ExeBuildTime()
	}
	if err := checkSocketDir(filepath.Dir(cfg.Socket)); err != nil {
		return nil, err
	}
	s := &Shared{
		cfg:      cfg,
		client:   NewClient(cfg.Socket),
		interval: cfg.Interval,
		updates:  make(chan struct{}, 1),
	}
	if err := s.ensureDaemon(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go s.listen(ctx)
	return s, nil
}

// Transport returns the RoundTripper to hand to the GitHub clients.
func (s *Shared) Transport() http.RoundTripper {
	return &Transport{base: s.cfg.Base, sh: s}
}

// Updates receives a signal whenever data this instance displays was
// refreshed by someone else. Signals coalesce.
func (s *Shared) Updates() <-chan struct{} { return s.updates }

// Healthy reports whether requests currently go through the daemon.
func (s *Shared) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.degradedUntil.IsZero()
}

// Invalidate marks the daemon's responses stale so the next requests go
// upstream. It is best effort, and bounded because callers run it on the
// UI thread right before re-reading.
func (s *Shared) Invalidate() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.client.Invalidate(ctx)
}

// Status asks the daemon for its self-report.
func (s *Shared) Status() (Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.client.Status(ctx)
}

// Close stops listening. The daemon notices and drops this instance's
// leases.
func (s *Shared) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

// usable reports whether the next request should try the daemon. After a
// failure it returns false and reconnects in the background.
func (s *Shared) usable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.degradedUntil.IsZero() {
		return true
	}
	if time.Now().Before(s.degradedUntil) || s.retrying {
		return false
	}
	s.retrying = true
	go func() {
		err := s.ensureDaemon()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.retrying = false
		if err == nil {
			s.degradedUntil = time.Time{}
		} else {
			s.degradedUntil = time.Now().Add(degradedRetry)
		}
	}()
	return false
}

func (s *Shared) markHealthy() {
	s.mu.Lock()
	s.degradedUntil = time.Time{}
	s.mu.Unlock()
}

func (s *Shared) markDegraded(error) {
	s.mu.Lock()
	if s.degradedUntil.IsZero() {
		s.degradedUntil = time.Now().Add(degradedRetry)
	}
	s.mu.Unlock()
}

// listen keeps the event stream open, reconnecting with backoff, and turns
// each push into a coalesced signal on s.updates.
//
// When the stream ends the daemon has gone away (it crashed, was stopped, or
// was replaced by a newer build), so listen also brings one back up. Doing
// it here, rather than on the next request, matters: an instance that has
// fallen back to polling on its own may make no requests for a while.
func (s *Shared) listen(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		_ = s.client.Events(ctx, func(ev Event) {
			if ev.Updated == 0 {
				return
			}
			select {
			case s.updates <- struct{}{}:
			default:
			}
		})
		if ctx.Err() != nil {
			return
		}
		if err := s.ensureDaemon(); err != nil {
			s.markDegraded(err)
		} else {
			s.markHealthy()
		}
		if time.Since(started) > 30*time.Second {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, 15*time.Second)
	}
}

// ensureDaemon makes sure a compatible daemon is answering, starting one
// (or replacing an older build) if necessary.
func (s *Shared) ensureDaemon() error {
	probe := func() (Status, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		return s.client.Status(ctx)
	}
	if st, err := probe(); err == nil {
		if st.Protocol != ProtocolVersion {
			return fmt.Errorf("cache daemon speaks protocol %d, want %d", st.Protocol, ProtocolVersion)
		}
		if s.cfg.BuildTime == 0 || st.BuildTime == 0 || s.cfg.BuildTime <= st.BuildTime {
			return nil
		}
		// This binary is newer than the running daemon: replace it. Older
		// instances reconnect to the new daemon on their own.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = s.client.Shutdown(ctx)
		cancel()
		for i := 0; i < 80; i++ {
			if _, err := probe(); err != nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if err := s.cfg.Spawn(s.cfg.Socket); err != nil {
		return fmt.Errorf("starting cache daemon: %w", err)
	}
	for i := 0; i < 120; i++ {
		if st, err := probe(); err == nil {
			if st.Protocol != ProtocolVersion {
				return fmt.Errorf("cache daemon speaks protocol %d, want %d", st.Protocol, ProtocolVersion)
			}
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("cache daemon did not come up")
}
