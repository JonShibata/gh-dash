package cachedaemon

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// reserve is the number of remaining points below which the daemon stops
// refreshing in the background and leaves the budget for explicit requests.
const reserve = 25

// budgetShare is the part of the remaining budget the daemon plans to spend
// before the window resets. The rest is headroom for everything else that
// uses the same token (other tools, gh commands, explicit requests).
const budgetShare = 0.7

// minWindow keeps the pacing arithmetic sane just before a reset: the
// remaining budget is never spread over less than this.
const minWindow = 60 * time.Second

// defaultCostPerCall is the typical rate-limit charge of one refresh, in
// points. Measured on a real token for gh-dash's list (search) and detail
// queries: GitHub rates both at "cost 2" under rateLimit(dryRun: true), but
// the token's used counter moved by 1.0 per call over repeated runs. The
// pacing works from the real remaining budget, so it corrects itself if
// this is off.
const defaultCostPerCall = 1.0

// governor tracks GitHub's rate-limit headers per resource ("graphql",
// "core", "search") and tells the scheduler how much to stretch refresh
// intervals as the budget drains.
type governor struct {
	mu     sync.Mutex
	states map[string]RateInfo
}

func newGovernor() *governor {
	return &governor{states: map[string]RateInfo{}}
}

// observe records the rate-limit headers of an upstream response and
// returns the resource they describe ("" when the response had none).
func (g *governor) observe(h http.Header) string {
	resource := h.Get("X-RateLimit-Resource")
	limit, errL := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, errR := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, errT := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if resource == "" || errL != nil || errR != nil || errT != nil {
		return resource
	}
	g.mu.Lock()
	g.states[resource] = RateInfo{Limit: limit, Remaining: remaining, ResetUnix: reset}
	g.mu.Unlock()
	return resource
}

func (g *governor) state(resource string, now time.Time) (RateInfo, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	st, ok := g.states[resource]
	if !ok || st.Limit <= 0 || now.Unix() >= st.ResetUnix {
		return RateInfo{}, false
	}
	return st, true
}

// factor is the multiplier applied to refresh intervals for a resource.
// The ladder is deliberately coarse: plenty of budget means refreshing at
// the requested rate, and each step down in remaining budget doubles the
// gap between refreshes.
func (g *governor) factor(resource string, now time.Time) float64 {
	st, ok := g.state(resource, now)
	if !ok {
		return 1
	}
	frac := float64(st.Remaining) / float64(st.Limit)
	switch {
	case frac >= 0.5:
		return 1
	case frac >= 0.25:
		return 2
	case frac >= 0.10:
		return 4
	default:
		return 8
	}
}

// pace returns the factor (1 or more) by which refresh intervals must grow
// on a resource so that the planned spend fits the remaining budget.
// demand is the spend, in points per second, if every leased entry were
// refreshed at its requested interval.
//
// The sustainable rate is the usable remaining budget spread evenly over
// the time left in the window. Intervals are stretched uniformly, so a
// small demand gets exactly the interval it asked for, and a large one gets
// the fastest rate the budget supports.
func (g *governor) pace(resource string, now time.Time, demand float64) float64 {
	st, ok := g.state(resource, now)
	if !ok || demand <= 0 {
		return 1
	}
	window := time.Unix(st.ResetUnix, 0).Sub(now)
	if window < minWindow {
		window = minWindow
	}
	usable := float64(st.Remaining - reserve)
	if usable <= 0 {
		return 1 // blocked() handles an exhausted budget
	}
	allowed := budgetShare * usable / window.Seconds()
	if demand <= allowed {
		return 1
	}
	return demand / allowed
}

// blocked reports whether background refreshes for the resource must wait
// for the limit to reset.
func (g *governor) blocked(resource string, now time.Time) bool {
	st, ok := g.state(resource, now)
	return ok && st.Remaining <= reserve
}

func (g *governor) snapshot() map[string]RateInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]RateInfo, len(g.states))
	for k, v := range g.states {
		out[k] = v
	}
	return out
}

// retryAfter returns how long to wait before retrying a rate-limited
// response, or 0 when the response is not a rate-limit rejection.
func retryAfter(status int, h http.Header, now time.Time) time.Duration {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return 0
	}
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if d := time.Unix(reset, 0).Sub(now); d > 0 {
				return d
			}
		}
	}
	return 0
}
