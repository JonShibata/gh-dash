package prview

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
)

func TestMergeBadgeWording(t *testing.T) {
	for name, tc := range map[string]struct {
		in   mergeInputs
		want string
		kind mergeKind
	}{
		"ready":                                {mergeInputs{state: "CLEAN", enriched: true}, "Ready to merge", mergeReady},
		"unstable still ready":                 {mergeInputs{state: "UNSTABLE", enriched: true}, "Ready to merge", mergeReady},
		"conflicts":                            {mergeInputs{state: "DIRTY", conflict: true, enriched: true}, "Conflicts", mergeBlocked},
		"conflict lower in stack":              {mergeInputs{state: "BLOCKED", conflictParent: 12, enriched: true}, "Conflicts in #12", mergeBlocked},
		"draft":                                {mergeInputs{state: "BLOCKED", isDraft: true}, "Draft", mergeDraft},
		"behind":                               {mergeInputs{state: "BEHIND", enriched: true}, "Out of date", mergeBlocked},
		"failing checks":                       {mergeInputs{state: "BLOCKED", enriched: true, checks: checksStats{failed: 2}}, "2 checks failing", mergeBlocked},
		"pending checks":                       {mergeInputs{state: "BLOCKED", enriched: true, checks: checksStats{inProgress: 3}}, "3 checks pending", mergeBlocked},
		"needs approval":                       {mergeInputs{state: "BLOCKED", enriched: true, reviewDecision: "REVIEW_REQUIRED"}, "Needs approval", mergeBlocked},
		"list says ready, not enriched yet":    {mergeInputs{state: "CLEAN"}, "Checking merge status", mergeWaiting},
		"list says blocked, not enriched yet":  {mergeInputs{state: "BLOCKED"}, "Checking merge status", mergeWaiting},
		"list says conflict, not enriched yet": {mergeInputs{state: "DIRTY", conflict: true}, "Checking merge status", mergeWaiting},
		"unknown":                              {mergeInputs{state: "UNKNOWN", enriched: true}, "Checking merge status", mergeWaiting},
	} {
		t.Run(name, func(t *testing.T) {
			got, kind := mergeBadge(tc.in)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.kind, kind)
		})
	}
}

func TestAuthorLineCarriesTheMergeBadge(t *testing.T) {
	m := verdictModel(t)
	m.pr.Data.Primary.State = "OPEN"
	m.pr.Data.Primary.Author.Login = "someone"
	m.pr.Data.Primary.AuthorAssociation = "MEMBER"
	m.pr.Data.Primary.MergeStateStatus = "CLEAN"

	for _, width := range []int{80, 40, 34, 20} {
		m.width = width
		line := m.renderAuthor()
		plain := ansi.Strip(line)
		require.Contains(t, plain, "Ready to merge", "width %d", width)
		if width >= 34 {
			require.Contains(t, plain, "@someone", "width %d", width)
		}
		require.NotContains(t, line, "\n")
		require.LessOrEqual(t, ansiWidth(line), width, "fits the sidebar at width %d", width)
	}

	m.pr.Data.IsEnriched = false
	m.width = 80
	require.Contains(t, ansi.Strip(m.renderAuthor()), "Checking merge status", "neutral until the PR's own data is in")
	require.NotContains(t, ansi.Strip(m.renderAuthor()), "Ready to merge")
	m.pr.Data.IsEnriched = true

	m.width = 80
	require.Contains(t, ansi.Strip(m.renderAuthor()), "member", "wide enough for everything")
	m.width = 40
	require.NotContains(t, ansi.Strip(m.renderAuthor()), "member", "the role gives way first")

	for _, state := range []string{"MERGED", "CLOSED"} {
		m.pr.Data.Primary.State = state
		require.NotContains(t, ansi.Strip(m.renderAuthor()), "Ready to merge", state)
	}
}

func ansiWidth(s string) int { return len([]rune(ansi.Strip(s))) }

func TestMergeReadinessFollowsTheMergeBox(t *testing.T) {
	for name, tc := range map[string]struct {
		state string
		want  prrow.Readiness
	}{
		"clean":                     {"CLEAN", prrow.ReadinessReady},
		"failing only non-required": {"UNSTABLE", prrow.ReadinessReady},
		"blocked":                   {"BLOCKED", prrow.ReadinessUnknown},
		"behind":                    {"BEHIND", prrow.ReadinessBehind},
		"conflicts":                 {"DIRTY", prrow.ReadinessConflicts},
	} {
		t.Run(name, func(t *testing.T) {
			m := verdictModel(t)
			m.pr.Data.Enriched.MergeStateStatus = data.MergeStateStatus(tc.state)
			r, commit, ok := MergeReadiness(m.pr.Data)
			require.True(t, ok)
			require.Equal(t, tc.want, r)
			require.Equal(t, verdictCommit, commit)
		})
	}

	m := verdictModel(t)
	notEnriched := *m.pr.Data
	notEnriched.IsEnriched = false
	_, _, ok := MergeReadiness(&notEnriched)
	require.False(t, ok, "the bulk list's merge state is not enough")
	_, _, ok = MergeReadiness(nil)
	require.False(t, ok)
}

func TestApprovalSubtitleSaysHowManyAreBots(t *testing.T) {
	require.Equal(t, "1 approving review", approvalSubtitle(1, 0))
	require.Equal(t, "2 approving reviews", approvalSubtitle(2, 0))
	require.Equal(t, "1 approving review (bot)", approvalSubtitle(0, 1))
	require.Equal(t, "2 approving reviews (1 bot)", approvalSubtitle(1, 1))
}

func TestAuthorLineCountsUnresolvedThreads(t *testing.T) {
	m := verdictModel(t)
	m.pr.Data.Primary.State = "OPEN"
	m.pr.Data.Primary.Author.Login = "someone"
	m.pr.Data.Primary.AuthorAssociation = "MEMBER"
	m.pr.Data.Primary.MergeStateStatus = "CLEAN"
	m.pr.Data.Enriched.ReviewThreads.Nodes = []data.ReviewThread{
		{IsResolved: false}, {IsResolved: true}, {IsResolved: false}, {IsResolved: false},
	}

	m.width = 90
	plain := ansi.Strip(m.renderAuthor())
	require.Contains(t, plain, "3 unresolved", "resolved threads are not counted")
	require.Contains(t, plain, "Ready to merge", "the count comes with the status, not instead of it")
	require.Contains(t, plain, "member")

	// A narrower sidebar sheds the role, then the age, then the word, and keeps
	// the status and the number.
	for _, tc := range []struct {
		width            int
		role, age, label bool
	}{
		{90, true, true, true},
		{60, false, true, true},
		{50, false, false, true},
		{44, false, false, false},
	} {
		m.width = tc.width
		line := m.renderAuthor()
		plain := ansi.Strip(line)
		require.Contains(t, plain, "Ready to merge", "width %d", tc.width)
		require.Contains(t, plain, " 3", "width %d", tc.width)
		require.Equal(t, tc.role, strings.Contains(plain, "member"), "role at width %d", tc.width)
		require.Equal(t, tc.age, strings.Contains(plain, " ago"), "age at width %d", tc.width)
		require.Equal(t, tc.label, strings.Contains(plain, "unresolved"), "label at width %d", tc.width)
		require.LessOrEqual(t, ansiWidth(line), tc.width, "fits at width %d", tc.width)
	}

	m.width = 90
	m.pr.Data.Enriched.ReviewThreads.Nodes = []data.ReviewThread{{IsResolved: true}}
	require.NotContains(t, ansi.Strip(m.renderAuthor()), "unresolved", "nothing to resolve: no chip")

	m.pr.Data.Enriched.ReviewThreads.Nodes = []data.ReviewThread{{IsResolved: false}}
	m.pr.Data.Primary.State = "MERGED"
	require.NotContains(t, ansi.Strip(m.renderAuthor()), "unresolved", "a merged PR has no use for it")
}

func TestStaleBotApprovalIsDroppedFromTheSidebar(t *testing.T) {
	review := func(login, typename, state, commit string) data.Review {
		var r data.Review
		r.Author.Login = login
		r.AuthorActor.Typename = typename
		r.State = state
		r.Commit.Oid = commit
		return r
	}
	m := verdictModel(t)
	m.pr.Data.Primary.State = "OPEN"
	m.pr.Data.Primary.ReviewDecision = "APPROVED"
	m.pr.Data.Enriched.HeadRefOid = "head"

	set := func(rs ...data.Review) {
		m.pr.Data.Enriched.LatestOpinionatedReviews.Nodes = rs
		m.pr.Data.Enriched.LatestReviews.Nodes = rs
	}

	set(review("github-actions", "Bot", "APPROVED", "head"))
	require.Contains(t, ansi.Strip(m.renderRequestedReviewers()), "@github-actions")
	box, status := m.viewReviewStatus()
	require.Contains(t, ansi.Strip(box), "1 approving review (bot)")
	require.Equal(t, statusSuccess, status)

	set(review("github-actions", "Bot", "APPROVED", "old"))
	require.NotContains(t, ansi.Strip(m.renderRequestedReviewers()), "@github-actions", "pushed over since")
	box, status = m.viewReviewStatus()
	require.Contains(t, ansi.Strip(box), "earlier commit")
	require.Equal(t, statusWaiting, status)

	set(review("alice", "User", "APPROVED", "old"), review("github-actions", "Bot", "APPROVED", "old"))
	plain := ansi.Strip(m.renderRequestedReviewers())
	require.Contains(t, plain, "@alice", "a person's approval stands")
	require.NotContains(t, plain, "@github-actions")
	box, _ = m.viewReviewStatus()
	require.Contains(t, ansi.Strip(box), "1 approving review")
}

func TestReadyToMergeShowsARobotWhenOnlyABotApproved(t *testing.T) {
	approval := func(login, typename string) data.Review {
		var r data.Review
		r.Author.Login = login
		r.AuthorActor.Typename = typename
		r.State = "APPROVED"
		r.Commit.Oid = "head"
		return r
	}
	m := verdictModel(t)
	m.pr.Data.Primary.State = "OPEN"
	m.pr.Data.Enriched.MergeStateStatus = "CLEAN"
	m.pr.Data.Enriched.HeadRefOid = "head"
	m.width = 80

	check := m.ctx.Styles.Common.SuccessGlyph
	robot := m.ctx.Styles.Common.BotGlyph

	m.pr.Data.Enriched.LatestOpinionatedReviews.Nodes = []data.Review{approval("github-actions", "Bot")}
	badge := m.renderMergeBadge()
	require.Contains(t, badge, robot)
	require.NotContains(t, badge, check)
	box, _ := m.viewMergeStatus()
	require.Contains(t, box, robot)
	require.NotContains(t, box, check)

	m.pr.Data.Enriched.LatestOpinionatedReviews.Nodes = []data.Review{
		approval("github-actions", "Bot"), approval("alice", "User"),
	}
	badge = m.renderMergeBadge()
	require.Contains(t, badge, check, "a person approved too")
	require.NotContains(t, badge, robot)
	box, _ = m.viewMergeStatus()
	require.Contains(t, box, check)

	m.pr.Data.Enriched.LatestOpinionatedReviews.Nodes = nil
	require.Contains(t, m.renderMergeBadge(), check, "no review at all: the usual check")
}
