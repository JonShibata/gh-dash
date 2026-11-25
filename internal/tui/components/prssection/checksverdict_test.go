package prssection

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	checks "github.com/dlvhdr/x/gh-checks"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/constants"
)

func listRow(t *testing.T, number int, rollup string) prrow.Data {
	t.Helper()
	var p data.PullRequestData
	raw := `{"Number":` + strconv.Itoa(number) + `,"Url":"https://github.com/o/r/pull/` + strconv.Itoa(number) +
		`","Commits":{"Nodes":[{"Commit":{"CommitUrl":"https://github.com/o/r/commit/c` + strconv.Itoa(number) +
		`","StatusCheckRollup":{"State":"` + rollup + `"}}}]}}`
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	return prrow.Data{Primary: &p}
}

func commit(n int) string { return "https://github.com/o/r/commit/c" + strconv.Itoa(n) }

func sectionWith(t *testing.T, prs ...prrow.Data) *Model {
	t.Helper()
	sections, _ := FetchSections(sectionsContext(t), nil, 1)
	m := sections[0].(*Model)
	m.Prs = prs
	m.Table.SetRows(m.BuildRows())
	return m
}

func TestOnlyFailingRowsAreLookedInto(t *testing.T) {
	m := sectionWith(t, listRow(t, 1, "SUCCESS"), listRow(t, 2, "FAILURE"), listRow(t, 3, "PENDING"), listRow(t, 4, "ERROR"))
	got := m.ChecksVerdictTargets(time.Now(), time.Minute, 10)
	require.Equal(t, []string{"https://github.com/o/r/pull/2", "https://github.com/o/r/pull/4"}, got)
}

func TestARowIsNotLookedIntoAgainWithinTheTTL(t *testing.T) {
	now := time.Now()
	m := sectionWith(t, listRow(t, 2, "FAILURE"))

	require.Len(t, m.ChecksVerdictTargets(now, 30*time.Second, 10), 1)
	require.Empty(t, m.ChecksVerdictTargets(now.Add(10*time.Second), 30*time.Second, 10), "already asked")
	require.Len(t, m.ChecksVerdictTargets(now.Add(31*time.Second), 30*time.Second, 10), 1, "asked again once the ttl passed")
}

func TestAFreshVerdictForTheCurrentCommitIsNotRefetched(t *testing.T) {
	now := time.Now()
	m := sectionWith(t, listRow(t, 2, "FAILURE"))
	m.SetChecksVerdict("https://github.com/o/r/pull/2", checks.CommitStateSuccess, commit(2), now)

	require.Empty(t, m.ChecksVerdictTargets(now.Add(5*time.Second), 30*time.Second, 10))
	require.Len(t, m.ChecksVerdictTargets(now.Add(40*time.Second), 30*time.Second, 10), 1, "stale after the ttl")
}

func TestAVerdictForAnOlderCommitIsRefetchedAtOnce(t *testing.T) {
	now := time.Now()
	m := sectionWith(t, listRow(t, 2, "FAILURE"))
	m.SetChecksVerdict("https://github.com/o/r/pull/2", checks.CommitStateSuccess, "https://github.com/o/r/commit/old", now)

	require.Len(t, m.ChecksVerdictTargets(now.Add(time.Second), 30*time.Second, 10), 1)
}

func TestAPassPerSectionIsCapped(t *testing.T) {
	var prs []prrow.Data
	for i := 1; i <= 15; i++ {
		prs = append(prs, listRow(t, i, "FAILURE"))
	}
	m := sectionWith(t, prs...)
	now := time.Now()
	require.Len(t, m.ChecksVerdictTargets(now, time.Minute, 10), 10)
	require.Len(t, m.ChecksVerdictTargets(now, time.Minute, 10), 5, "the rest wait for the next pass, not the next ttl")
}

func TestSettingAVerdictRepaintsTheRowOnlyWhenItChangesWhatIsShown(t *testing.T) {
	m := sectionWith(t, listRow(t, 2, "FAILURE"))
	url := "https://github.com/o/r/pull/2"

	require.True(t, m.SetChecksVerdict(url, checks.CommitStateSuccess, commit(2), time.Now()),
		"a non-required-only failure turns the row from red to green")
	require.Equal(t, checks.CommitStateSuccess, m.Prs[0].CIState())
	require.Contains(t, m.Table.Rows[0][ciColumn(t, m)], constants.SuccessIcon)

	require.False(t, m.SetChecksVerdict(url, checks.CommitStateSuccess, commit(2), time.Now()), "same verdict again")

	require.True(t, m.SetChecksVerdict(url, checks.CommitStateFailure, commit(2), time.Now()), "a required check failed after all")
	require.Equal(t, checks.CommitStateFailure, m.Prs[0].CIState())
	require.Contains(t, m.Table.Rows[0][ciColumn(t, m)], constants.FailureIcon)

	require.False(t, m.SetChecksVerdict("https://github.com/o/r/pull/99", checks.CommitStateSuccess, commit(2), time.Now()),
		"unknown PR")
}

// ciColumn finds the column holding the CI status icon.
func ciColumn(t *testing.T, m *Model) int {
	t.Helper()
	for j, cell := range m.Table.Rows[0] {
		if strings.Contains(cell, constants.SuccessIcon) || strings.Contains(cell, constants.FailureIcon) {
			return j
		}
	}
	t.Fatal("no CI cell found")
	return 0
}

func TestVerdictSurvivesARefreshOfTheList(t *testing.T) {
	m := sectionWith(t, listRow(t, 2, "FAILURE"), listRow(t, 3, "SUCCESS"))
	m.SetChecksVerdict("https://github.com/o/r/pull/2", checks.CommitStateSuccess, commit(2), time.Now())
	m.LastFetchTaskId = "refresh"
	m.PageInfo = nil // a soft refresh replaces the list

	// The refreshed list comes back with raw rollups again.
	fresh := []prrow.Data{listRow(t, 2, "FAILURE"), listRow(t, 3, "SUCCESS")}
	_, _ = m.Update(SectionPullRequestsFetchedMsg{Prs: fresh, TotalCount: 2, TaskId: "refresh"})

	require.Equal(t, checks.CommitStateSuccess, m.Prs[0].CIState(), "the row does not flash red while the verdict is re-checked")
	require.Equal(t, checks.CommitStateSuccess, m.Prs[1].CIState())

	// A push replaces the commit: the old verdict no longer applies.
	pushed := listRow(t, 2, "FAILURE")
	pushed.Primary.Commits.Nodes[0].Commit.CommitUrl = "https://github.com/o/r/commit/newer"
	m.PageInfo = nil
	m.LastFetchTaskId = "refresh2"
	_, _ = m.Update(SectionPullRequestsFetchedMsg{Prs: []prrow.Data{pushed, listRow(t, 3, "SUCCESS")}, TotalCount: 2, TaskId: "refresh2"})
	require.Equal(t, checks.CommitStateFailure, m.Prs[0].CIState())
}
