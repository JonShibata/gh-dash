package tui

import (
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	log "charm.land/log/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prssection"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prview"
)

const (
	// listChecksTTL is how long a PR's check verdict is trusted before the
	// list asks again. A GitHub failure is only re-examined while it lasts, and
	// each look costs one request, so this bounds the spend per failing PR.
	listChecksTTL = 60 * time.Second
	// listChecksMaxPerPass caps how many PRs one list refresh looks into.
	listChecksMaxPerPass = 10
	// listChecksParallel bounds simultaneous requests for one pass.
	listChecksParallel = 4
)

// listChecksMsg carries the check data fetched for PRs in a section whose
// GitHub rollup says a check failed.
type listChecksMsg struct {
	sectionId int
	results   []listChecksResult
}

type listChecksResult struct {
	url  string
	data data.EnrichedPullRequestData
	err  error
}

func (m *Model) prSection(id int) (*prssection.Model, bool) {
	if id < 0 || id >= len(m.prs) {
		return nil, false
	}
	s, ok := m.prs[id].(*prssection.Model)
	return s, ok && s != nil
}

// fetchChecksVerdicts looks into the PRs of a section whose list status is a
// failure. GitHub's rollup fails when any check fails, required or not, so the
// list shows a red cross for a PR the Checks tab calls green. The full check
// data says which checks are required; the Checks tab's own logic then decides.
func (m *Model) fetchChecksVerdicts(sectionId int) tea.Cmd {
	s, ok := m.prSection(sectionId)
	if !ok {
		return nil
	}
	urls := s.ChecksVerdictTargets(time.Now(), listChecksTTL, listChecksMaxPerPass)
	if len(urls) == 0 {
		return nil
	}
	return func() tea.Msg {
		results := make([]listChecksResult, len(urls))
		sem := make(chan struct{}, listChecksParallel)
		var wg sync.WaitGroup
		for i, url := range urls {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				// A shared copy a few seconds short of the ttl is as good as a new one.
				d, err := data.FetchPullRequestForList(url, listChecksTTL-5*time.Second)
				results[i] = listChecksResult{url: url, data: d, err: err}
			}()
		}
		wg.Wait()
		return listChecksMsg{sectionId: sectionId, results: results}
	}
}

// recordChecksVerdict stores the Checks tab's verdict for a PR from its
// enriched data, so the list agrees with that tab. It reports whether the
// status shown in the list changed.
func (m *Model) recordChecksVerdict(sectionId int, enriched data.EnrichedPullRequestData) bool {
	s, ok := m.prSection(sectionId)
	if !ok {
		return false
	}
	// The Primary half is what the PR's own data is judged against, such as its draft flag.
	d := &prrow.Data{Primary: s.PrimaryOf(enriched.Url), Enriched: enriched, IsEnriched: true}
	now := time.Now()
	changed := false
	if state, commitUrl, ok := prview.ChecksVerdict(d); ok {
		changed = s.SetChecksVerdict(enriched.Url, state, commitUrl, now)
	}
	if r, commitUrl, ok := prview.MergeReadiness(d); ok {
		if s.SetReadiness(enriched.Url, r, commitUrl, now) {
			changed = true
		}
	}
	return changed
}

func (m *Model) onListChecks(msg listChecksMsg) {
	for _, r := range msg.results {
		if r.err != nil {
			log.Debug("failed fetching checks for list status", "url", r.url, "err", r.err)
			continue
		}
		m.recordChecksVerdict(msg.sectionId, r.data)
	}
}
