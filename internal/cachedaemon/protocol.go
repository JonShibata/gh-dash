// Package cachedaemon is a shared GitHub response cache for gh-dash.
//
// Several gh-dash instances polling GitHub independently multiply the
// rate-limit cost by the number of instances. This package lets them share
// one upstream stream: a small daemon (see Server) listens on a unix socket,
// each instance routes its GitHub HTTP calls through it (see Transport), and
// identical requests collapse into a single upstream call.
//
// The daemon never fetches anything nobody is looking at. An instance
// declares what it currently displays by attaching a lease to each request
// (see Lease). The daemon keeps refreshing a leased response at the
// configured interval and pushes a signal to every instance that holds it,
// so all instances see new data as soon as it lands. When an instance
// navigates away, the next request in the same slot replaces the lease and
// the abandoned query stops being refreshed.
package cachedaemon

import (
	"fmt"
	"os"
	"path/filepath"
)

// ProtocolVersion is bumped on incompatible changes to the wire format.
// A client refuses to use a daemon that speaks a different version.
const ProtocolVersion = 1

// Lease slots. An instance holds at most one lease group per slot: the
// selected section's list ("list") and the open sidebar item ("detail").
const (
	SlotList   = "list"
	SlotDetail = "detail"
)

// SocketEnv overrides the daemon socket path.
const SocketEnv = "GH_DASH_CACHE_SOCKET"

// DefaultSocketPath returns where the daemon listens.
func DefaultSocketPath() string {
	if p := os.Getenv(SocketEnv); p != "" {
		return p
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "gh-dash", "cache.sock")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("gh-dash-%d", os.Getuid()), "cache.sock")
}

// LeaseSpec says what an instance is displaying, per request.
type LeaseSpec struct {
	// Slot is SlotList or SlotDetail.
	Slot string `json:"slot"`
	// Group identifies the logical query within the slot (for a list, the
	// search filters; for a detail, the item URL). Requests that belong to
	// a different group than the slot's current one are not leased unless
	// Reset is set; they are late responses from something already left.
	Group string `json:"group"`
	// Reset replaces everything the instance holds in the slot with this
	// request. Set it for the first page of a list and for every detail.
	Reset bool `json:"reset"`
	// IntervalMS is how often the instance wants the data refreshed.
	IntervalMS int64 `json:"interval_ms"`
}

// FetchRequest asks the daemon for a GitHub response. It carries the
// complete HTTP request so the daemon needs no credentials of its own.
type FetchRequest struct {
	Method string              `json:"method"`
	URL    string              `json:"url"`
	Header map[string][]string `json:"header,omitempty"`
	Body   []byte              `json:"body,omitempty"`
	// MaxAgeMS is how old a cached response may be and still be served.
	// 0 forces an upstream fetch.
	MaxAgeMS int64 `json:"max_age_ms"`
	// Inst identifies the asking instance. Leases are per instance.
	Inst  string     `json:"inst,omitempty"`
	Lease *LeaseSpec `json:"lease,omitempty"`
}

// FetchResponse is the upstream response, possibly served from cache.
type FetchResponse struct {
	Status      int                 `json:"status"`
	Header      map[string][]string `json:"header,omitempty"`
	Body        []byte              `json:"body,omitempty"`
	FetchedAtMS int64               `json:"fetched_at_ms"`
	// Cached is true when no upstream call was made for this request.
	Cached bool `json:"cached"`
	// Stale is true when the daemon could not refresh and served older data.
	Stale bool `json:"stale,omitempty"`
}

// RateInfo is the last rate-limit state seen for one GitHub resource.
type RateInfo struct {
	Limit     int   `json:"limit"`
	Remaining int   `json:"remaining"`
	ResetUnix int64 `json:"reset_unix"`
}

// Status is the daemon's self-report, for `gh dash cache-daemon status`.
type Status struct {
	Protocol       int                 `json:"protocol"`
	PID            int                 `json:"pid"`
	BuildTime      int64               `json:"build_time"`
	StartedUnix    int64               `json:"started_unix"`
	Entries        int                 `json:"entries"`
	Leased         int                 `json:"leased"`
	Instances      int                 `json:"instances"`
	Requests       int64               `json:"requests"`
	Hits           int64               `json:"hits"`
	Coalesced      int64               `json:"coalesced"`
	Upstream       int64               `json:"upstream"`
	Revalidated    int64               `json:"revalidated"`
	UpstreamErrors int64               `json:"upstream_errors"`
	RateLimits     map[string]RateInfo `json:"rate_limits,omitempty"`
	// Pace is, per rate-limit resource, the factor by which refresh
	// intervals are currently stretched to stay within the remaining budget
	// (1 means the requested interval is being met).
	Pace map[string]float64 `json:"pace,omitempty"`
}

// Event is one push notification line on the event stream.
type Event struct {
	// Updated counts refreshes of leased data since the previous event.
	Updated int `json:"updated"`
}
