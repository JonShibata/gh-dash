package tui

import (
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	log "charm.land/log/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prview"
)

// commitChecksMsg carries the checks fetched for commits of the PR open in the
// Commits tab.
type commitChecksMsg struct {
	results []commitChecksResult
}

type commitChecksResult struct {
	target prview.CommitChecksTarget
	checks data.CommitChecks
	err    error
}

// commitChecksMaxAge is how old a shared copy of a commit's checks may be.
const commitChecksMaxAge = time.Minute

// fetchCommitChecks looks into the commits of the open PR whose GitHub rollup
// fails, so the Commits tab can say whether a required check failed, as the
// Checks tab and the list do.
func (m *Model) fetchCommitChecks() tea.Cmd {
	if !m.sidebar.IsOpen {
		return nil
	}
	targets := m.prView.CommitChecksTargets(time.Now())
	if len(targets) == 0 {
		return nil
	}
	return func() tea.Msg {
		results := make([]commitChecksResult, len(targets))
		var wg sync.WaitGroup
		for i, t := range targets {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := data.FetchCommitChecks(t.Owner, t.Name, t.Oid, t.PrNumber, commitChecksMaxAge)
				results[i] = commitChecksResult{target: t, checks: c, err: err}
			}()
		}
		wg.Wait()
		return commitChecksMsg{results: results}
	}
}

// onCommitChecks records the fetched checks and reports whether the sidebar
// needs to be drawn again.
func (m *Model) onCommitChecks(msg commitChecksMsg) bool {
	changed := false
	now := time.Now()
	for _, r := range msg.results {
		if r.err != nil {
			log.Debug("failed fetching commit checks", "oid", r.target.Oid, "err", r.err)
		}
		if m.prView.SetCommitChecks(r.target, r.checks, r.err, now) {
			changed = true
		}
	}
	return changed
}
