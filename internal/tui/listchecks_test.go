package tui

import (
	"encoding/json"
	"testing"
	"time"

	checks "github.com/dlvhdr/x/gh-checks"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prssection"
)

const (
	failingUrl    = "https://github.com/o/r/pull/7"
	failingCommit = "https://github.com/o/r/commit/abc"
)

func listPR(t *testing.T, url, commitUrl, rollup string) prrow.Data {
	t.Helper()
	var p data.PullRequestData
	raw := `{"Url":"` + url + `","Commits":{"Nodes":[{"Commit":{"CommitUrl":"` + commitUrl +
		`","StatusCheckRollup":{"State":"` + rollup + `"}}}]}}`
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	return prrow.Data{Primary: &p}
}

// enrichedWith returns the detail data GitHub sends for a PR whose newest commit
// ran the given check runs: {name, conclusion, required}.
func enrichedWith(t *testing.T, url, commitUrl string, runs ...[3]any) data.EnrichedPullRequestData {
	t.Helper()
	nodes := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		nodes = append(nodes, map[string]any{
			"Typename": "CheckRun",
			"CheckRun": map[string]any{
				"Name": r[0], "Status": "COMPLETED", "Conclusion": r[1], "IsRequired": r[2],
			},
		})
	}
	raw, err := json.Marshal(map[string]any{
		"Url": url,
		"Commits": map[string]any{"Nodes": []any{map[string]any{"Commit": map[string]any{
			"CommitUrl":         commitUrl,
			"StatusCheckRollup": map[string]any{"Contexts": map[string]any{"Nodes": nodes}},
		}}}},
	})
	require.NoError(t, err)
	var e data.EnrichedPullRequestData
	require.NoError(t, json.Unmarshal(raw, &e))
	return e
}

func sectionOne(m Model) *prssection.Model { return m.prs[1].(*prssection.Model) }

func TestListLooksIntoFailingRowsOnlyAndNotAgainWithinTheTTL(t *testing.T) {
	m := newSharedModel(t)
	s := sectionOne(m)
	s.Prs = []prrow.Data{
		listPR(t, "https://github.com/o/r/pull/1", "c1", "SUCCESS"),
		listPR(t, failingUrl, failingCommit, "FAILURE"),
	}

	cmd := m.fetchChecksVerdicts(1)
	require.NotNil(t, cmd, "a failing rollup needs the Checks tab's verdict")
	require.Nil(t, m.fetchChecksVerdicts(1), "asked a moment ago; a refresh every few seconds must not hammer GitHub")
	require.Nil(t, m.fetchChecksVerdicts(99), "no such section")

	s.Prs = []prrow.Data{listPR(t, "https://github.com/o/r/pull/1", "c1", "SUCCESS")}
	require.Nil(t, m.fetchChecksVerdicts(1), "nothing failing, nothing to look into")
}

func TestFailedRollupWithOnlyNonRequiredFailuresBecomesAGreenRow(t *testing.T) {
	m := newSharedModel(t)
	s := sectionOne(m)
	s.Prs = []prrow.Data{listPR(t, failingUrl, failingCommit, "FAILURE")}
	require.Equal(t, checks.CommitStateFailure, s.Prs[0].CIState(), "GitHub's rollup: red")

	// The detail data says the only failing check is not required.
	enriched := enrichedWith(t, failingUrl, failingCommit,
		[3]any{"lint", "FAILURE", false},
		[3]any{"build", "SUCCESS", true},
	)
	m.onListChecks(listChecksMsg{sectionId: 1, results: []listChecksResult{{url: failingUrl, data: enriched}}})

	require.Equal(t, checks.CommitStateSuccess, s.Prs[0].CIState(), "same verdict as the Checks tab: green")
}

func TestARequiredFailureStaysARedRow(t *testing.T) {
	m := newSharedModel(t)
	s := sectionOne(m)
	s.Prs = []prrow.Data{listPR(t, failingUrl, failingCommit, "FAILURE")}

	enriched := enrichedWith(t, failingUrl, failingCommit,
		[3]any{"lint", "FAILURE", false},
		[3]any{"unit", "FAILURE", true},
	)
	m.onListChecks(listChecksMsg{sectionId: 1, results: []listChecksResult{{url: failingUrl, data: enriched}}})

	require.Equal(t, checks.CommitStateFailure, s.Prs[0].CIState())
}

func TestFailedLookupLeavesTheRowAsGitHubReportsIt(t *testing.T) {
	m := newSharedModel(t)
	s := sectionOne(m)
	s.Prs = []prrow.Data{listPR(t, failingUrl, failingCommit, "FAILURE")}

	m.onListChecks(listChecksMsg{sectionId: 1, results: []listChecksResult{{url: failingUrl, err: assertErr{}}}})
	require.Equal(t, checks.CommitStateFailure, s.Prs[0].CIState())
}

type assertErr struct{}

func (assertErr) Error() string { return "boom" }

func TestSidebarEnrichmentFeedsTheSameVerdict(t *testing.T) {
	// The PR open in the sidebar is re-enriched every refresh; that data must
	// move its row's status too, not just the periodic lookups.
	m := newSharedModel(t)
	s := sectionOne(m)
	s.Prs = []prrow.Data{listPR(t, failingUrl, failingCommit, "FAILURE")}

	changed := m.recordChecksVerdict(1, enrichedWith(t, failingUrl, failingCommit,
		[3]any{"lint", "FAILURE", false}, [3]any{"build", "SUCCESS", true}))
	require.True(t, changed)
	require.Equal(t, checks.CommitStateSuccess, s.Prs[0].CIState())

	// A required check then fails on the same commit.
	changed = m.recordChecksVerdict(1, enrichedWith(t, failingUrl, failingCommit,
		[3]any{"lint", "FAILURE", false}, [3]any{"build", "FAILURE", true}))
	require.True(t, changed)
	require.Equal(t, checks.CommitStateFailure, s.Prs[0].CIState())

	require.False(t, m.recordChecksVerdict(1, data.EnrichedPullRequestData{}), "nothing to decide from empty data")
}

func TestVerdictRecordedFromTimeWhenAskedAgain(t *testing.T) {
	m := newSharedModel(t)
	s := sectionOne(m)
	s.Prs = []prrow.Data{listPR(t, failingUrl, failingCommit, "FAILURE")}
	require.Len(t, s.ChecksVerdictTargets(time.Now(), listChecksTTL, listChecksMaxPerPass), 1)
	require.Empty(t, s.ChecksVerdictTargets(time.Now(), listChecksTTL, listChecksMaxPerPass))
	require.Len(t, s.ChecksVerdictTargets(time.Now().Add(listChecksTTL+time.Second), listChecksTTL, listChecksMaxPerPass), 1)
}
