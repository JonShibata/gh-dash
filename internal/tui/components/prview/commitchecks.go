package prview

import (
	"strings"
	"time"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	ghchecks "github.com/dlvhdr/x/gh-checks"
)

// commitChecksTTL is how long a commit's verdict is trusted before the Commits
// tab asks again. Older commits rarely change, so this is long.
const commitChecksTTL = 5 * time.Minute

// commitChecksMaxInFlight caps the commits looked into by one pass.
const commitChecksMaxInFlight = 6

type commitVerdict struct {
	state    ghchecks.CommitState
	ok       bool
	at       time.Time
	inFlight bool
}

// CommitChecksTarget is a commit of the open PR whose checks the Commits tab
// needs to judge.
type CommitChecksTarget struct {
	PrUrl    string
	PrNumber int
	Owner    string
	Name     string
	Oid      string
}

func commitVerdictKey(prUrl, oid string) string { return prUrl + "@" + oid }

func (m *Model) isHeadCommit(i int) bool {
	return i == len(m.commits())-1
}

// failing reports whether GitHub's rollup of a commit says a check failed. Only
// then can a commit's own verdict differ from the rollup: a failure of checks
// that do not block the merge.
func failingRollup(state ghchecks.CommitState) bool {
	return state == ghchecks.CommitStateFailure || state == ghchecks.CommitStateError
}

// commitState is the state shown for the commit at index i of the Commits tab:
// the same verdict the Checks tab reaches, so a commit whose only failures are
// of checks that do not block the merge reads as passing.
func (m *Model) commitState(i int) ghchecks.CommitState {
	commit := m.commits()[i].Commit
	rollup := commit.StatusCheckRollup.State
	if !failingRollup(rollup) || m.pr == nil || m.pr.Data == nil {
		return rollup
	}
	if m.isHeadCommit(i) {
		if state, _, ok := ChecksVerdict(m.pr.Data); ok {
			return state
		}
		return rollup
	}
	if v, ok := m.commitChecks[commitVerdictKey(m.pr.Data.Primary.Url, commit.Oid)]; ok && v.ok {
		return v.state
	}
	return rollup
}

// CommitChecksTargets lists the commits of the open PR whose checks should be
// fetched now, and marks them as in flight. Only commits whose rollup fails
// need it, and only the Commits tab shows them.
func (m *Model) CommitChecksTargets(now time.Time) []CommitChecksTarget {
	if m.carousel.SelectedItem() != CommitsTab || m.pr == nil || m.pr.Data == nil ||
		!m.pr.Data.IsEnriched {
		return nil
	}
	d := m.pr.Data
	owner, name, found := strings.Cut(d.Primary.Repository.NameWithOwner, "/")
	if !found {
		return nil
	}
	var targets []CommitChecksTarget
	inFlight := 0
	for _, v := range m.commitChecks {
		if v.inFlight {
			inFlight++
		}
	}
	commits := m.commits()
	// Newest first: those are the ones in view.
	for i := len(commits) - 2; i >= 0 && inFlight < commitChecksMaxInFlight; i-- {
		commit := commits[i].Commit
		if !failingRollup(commit.StatusCheckRollup.State) {
			continue
		}
		key := commitVerdictKey(d.Primary.Url, commit.Oid)
		v := m.commitChecks[key]
		if v.inFlight || (!v.at.IsZero() && now.Sub(v.at) < commitChecksTTL) {
			continue
		}
		if m.commitChecks == nil {
			m.commitChecks = make(map[string]commitVerdict)
		}
		v.inFlight = true
		m.commitChecks[key] = v
		inFlight++
		targets = append(targets, CommitChecksTarget{
			PrUrl:    d.Primary.Url,
			PrNumber: d.Primary.Number,
			Owner:    owner,
			Name:     name,
			Oid:      commit.Oid,
		})
	}
	return targets
}

// SetCommitChecks records the verdict for one commit from its fetched checks.
// A failed fetch (err) keeps any earlier verdict and waits out the TTL. It
// reports whether what the Commits tab shows changed.
func (m *Model) SetCommitChecks(t CommitChecksTarget, c data.CommitChecks, err error, now time.Time) bool {
	key := commitVerdictKey(t.PrUrl, t.Oid)
	prev := m.commitChecks[key]
	v := commitVerdict{state: prev.state, ok: prev.ok, at: now}
	if err == nil && m.pr != nil && m.pr.Data != nil && m.pr.Data.IsEnriched &&
		m.pr.Data.Primary.Url == t.PrUrl {
		synthetic := &prrow.Data{
			Primary:    m.pr.Data.Primary,
			Enriched:   m.pr.Data.Enriched.WithCommitChecks(c),
			IsEnriched: true,
		}
		if state, _, ok := ChecksVerdict(synthetic); ok {
			v.state, v.ok = state, true
		}
	}
	if m.commitChecks == nil {
		m.commitChecks = make(map[string]commitVerdict)
	}
	m.commitChecks[key] = v
	return v.ok != prev.ok || v.state != prev.state
}
