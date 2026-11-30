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
	require.Contains(t, m.Table.Rows[0][ciColumn(t, m)], constants.ApprovedIcon)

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
		if strings.Contains(cell, constants.ApprovedIcon) || strings.Contains(cell, constants.FailureIcon) {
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

// openRow is a list row for an open PR the list says is approved, with passing checks.
func openRow(t *testing.T, number int, rollup string) prrow.Data {
	t.Helper()
	d := listRow(t, number, rollup)
	d.Primary.State = "OPEN"
	d.Primary.ReviewDecision = "APPROVED"
	d.Primary.MergeStateStatus = "BLOCKED" // the bulk list says this about PRs GitHub later calls CLEAN
	return d
}

func mergeCell(t *testing.T, m *Model, row int) string {
	t.Helper()
	for j, col := range m.Table.Columns {
		if col.Title == constants.MergeColumnIcon {
			return m.Table.Rows[row][j]
		}
	}
	t.Fatal("no merge column")
	return ""
}

func TestPRsThatMightBeReadyAreLookedInto(t *testing.T) {
	draft := openRow(t, 5, "SUCCESS")
	draft.Primary.IsDraft = true
	needsReview := openRow(t, 6, "SUCCESS")
	needsReview.Primary.ReviewDecision = "REVIEW_REQUIRED"
	pending := openRow(t, 7, "PENDING")
	merged := openRow(t, 8, "SUCCESS")
	merged.Primary.State = "MERGED"
	m := sectionWith(t, openRow(t, 1, "SUCCESS"), openRow(t, 2, "FAILURE"), draft, needsReview, pending, merged)

	require.Equal(t,
		[]string{"https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"},
		m.ChecksVerdictTargets(time.Now(), time.Minute, 10),
		"a draft, a PR needing review, running checks and a merged PR cannot be ready")
}

func TestMergeColumnShowsReadyOnlyOnceLookedInto(t *testing.T) {
	now := time.Now()
	m := sectionWith(t, openRow(t, 1, "SUCCESS"))
	url := "https://github.com/o/r/pull/1"

	require.NotContains(t, mergeCell(t, m, 0), constants.SuccessIcon, "not ready until its own data says so")
	require.False(t, m.SetReadiness(url, prrow.ReadinessUnknown, commit(1), now), "nothing to repaint")

	require.True(t, m.SetReadiness(url, prrow.ReadinessReady, commit(1), now))
	require.Contains(t, mergeCell(t, m, 0), constants.SuccessIcon)

	require.Empty(t, m.ChecksVerdictTargets(now.Add(5*time.Second), time.Minute, 10), "fresh")
	require.Len(t, m.ChecksVerdictTargets(now.Add(2*time.Minute), time.Minute, 10), 1, "looked at again after the ttl")
}

func TestReadyIsWithdrawnWhenTheListSeesOtherwise(t *testing.T) {
	now := time.Now()
	for name, change := range map[string]func(d *prrow.Data){
		"changes requested": func(d *prrow.Data) { d.Primary.ReviewDecision = "CHANGES_REQUESTED" },
		"checks start again": func(d *prrow.Data) {
			d.Primary.Commits.Nodes[0].Commit.StatusCheckRollup.State = "PENDING"
		},
		"a conflict":      func(d *prrow.Data) { d.Primary.Mergeable = "CONFLICTING" },
		"back to a draft": func(d *prrow.Data) { d.Primary.IsDraft = true },
	} {
		t.Run(name, func(t *testing.T) {
			m := sectionWith(t, openRow(t, 1, "SUCCESS"))
			m.SetReadiness("https://github.com/o/r/pull/1", prrow.ReadinessReady, commit(1), now)
			change(&m.Prs[0])
			m.Table.SetRows(m.BuildRows())
			require.NotContains(t, mergeCell(t, m, 0), constants.SuccessIcon)
		})
	}
}

func TestReadinessAndConflictsShowWithoutLookingIn(t *testing.T) {
	d := openRow(t, 1, "SUCCESS")
	d.Primary.Mergeable = "CONFLICTING"
	m := sectionWith(t, d)
	require.Contains(t, mergeCell(t, m, 0), constants.BlockedIcon)
}

func TestReadinessSurvivesARefreshOfTheList(t *testing.T) {
	m := sectionWith(t, openRow(t, 1, "SUCCESS"))
	m.SetReadiness("https://github.com/o/r/pull/1", prrow.ReadinessReady, commit(1), time.Now())
	m.LastFetchTaskId = "refresh"
	m.PageInfo = nil
	_, _ = m.Update(SectionPullRequestsFetchedMsg{Prs: []prrow.Data{openRow(t, 1, "SUCCESS")}, TotalCount: 1, TaskId: "refresh"})
	require.Contains(t, mergeCell(t, m, 0), constants.SuccessIcon)
}

func TestMergeColumnShowsARobotWhenOnlyABotApproved(t *testing.T) {
	var bot data.Review
	bot.Author.Login = "github-actions"
	bot.AuthorActor.Typename = "Bot"
	bot.State = "APPROVED"
	var person data.Review
	person.Author.Login = "alice"
	person.State = "APPROVED"

	botOnly := openRow(t, 1, "SUCCESS")
	botOnly.Primary.LatestOpinionatedReviews.Nodes = []data.Review{bot}
	withPerson := openRow(t, 2, "SUCCESS")
	withPerson.Primary.LatestOpinionatedReviews.Nodes = []data.Review{bot, person}

	m := sectionWith(t, botOnly, withPerson)
	now := time.Now()
	m.SetReadiness("https://github.com/o/r/pull/1", prrow.ReadinessReady, commit(1), now)
	m.SetReadiness("https://github.com/o/r/pull/2", prrow.ReadinessReady, commit(2), now)

	require.Contains(t, mergeCell(t, m, 0), constants.BotIcon)
	require.NotContains(t, mergeCell(t, m, 0), constants.SuccessIcon)
	require.Contains(t, mergeCell(t, m, 1), constants.SuccessIcon)
	require.NotContains(t, mergeCell(t, m, 1), constants.BotIcon)
}
