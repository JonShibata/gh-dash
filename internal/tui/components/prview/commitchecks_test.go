package prview

import (
	"testing"
	"time"

	graphql "github.com/cli/shurcooL-graphql"
	checks "github.com/dlvhdr/x/gh-checks"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
)

func commitChecksWith(runs ...data.CheckRun) data.CommitChecks {
	var c data.CommitChecks
	c.StatusCheckRollup.State = "FAILURE"
	for _, r := range runs {
		c.StatusCheckRollup.Contexts.Nodes = append(c.StatusCheckRollup.Contexts.Nodes, struct {
			Typename      graphql.String     `graphql:"__typename"`
			CheckRun      data.CheckRun      `graphql:"... on CheckRun"`
			StatusContext data.StatusContext `graphql:"... on StatusContext"`
		}{Typename: "CheckRun", CheckRun: r})
	}
	return c
}

// commitsModel is a PR with an older commit and a newest one, both of which
// GitHub's rollup calls failing, open on the Commits tab.
func commitsModel(t *testing.T, head ...data.CheckRun) Model {
	t.Helper()
	m := verdictModel(t, head...)
	m.pr.Data.Primary.Url = "https://github.com/o/r/pull/7"
	m.pr.Data.Primary.Number = 7
	m.pr.Data.Primary.Repository.NameWithOwner = "o/r"
	var older, newest data.CommitNode
	older.Commit.Oid = "old1"
	older.Commit.StatusCheckRollup.State = "FAILURE"
	newest.Commit.Oid = "new2"
	newest.Commit.StatusCheckRollup.State = "FAILURE"
	m.pr.Data.Enriched.AllCommits.Nodes = []data.CommitNode{older, newest}
	m.carousel.MoveRight()
	m.carousel.MoveRight()
	require.Equal(t, CommitsTab, m.SelectedTab())
	return m
}

func TestCommitsTabAgreesWithTheChecksTab(t *testing.T) {
	pass := makeCheckRun("build", "COMPLETED", checks.CheckRunStateSuccess)
	fail := makeCheckRun("unit", "COMPLETED", checks.CheckRunStateFailure)
	optionalFail := notRequired(makeCheckRun("lint", "COMPLETED", checks.CheckRunStateFailure))
	now := time.Now()

	t.Run("newest commit uses the PR's verdict", func(t *testing.T) {
		m := commitsModel(t, optionalFail, pass)
		require.Equal(t, checks.CommitStateSuccess, m.commitState(1))

		m = commitsModel(t, fail, pass)
		require.Equal(t, checks.CommitStateFailure, m.commitState(1))
	})

	t.Run("an older commit stays on GitHub's rollup until its checks are known", func(t *testing.T) {
		m := commitsModel(t, pass)
		require.Equal(t, checks.CommitStateFailure, m.commitState(0))

		targets := m.CommitChecksTargets(now)
		require.Len(t, targets, 1, "only the older commit needs a look; the newest is judged from the PR")
		require.Equal(t, "old1", targets[0].Oid)
		require.Equal(t, "o", targets[0].Owner)
		require.Equal(t, "r", targets[0].Name)
		require.Equal(t, 7, targets[0].PrNumber)

		require.Empty(t, m.CommitChecksTargets(now), "already in flight")

		changed := m.SetCommitChecks(targets[0], commitChecksWith(optionalFail, pass), nil, now)
		require.True(t, changed)
		require.Equal(t, checks.CommitStateSuccess, m.commitState(0), "only a non-required check failed")
		require.Empty(t, m.CommitChecksTargets(now.Add(time.Second)), "fresh verdict is not fetched again")
		require.Len(t, m.CommitChecksTargets(now.Add(commitChecksTTL+time.Second)), 1, "stale verdict is")
	})

	t.Run("a required failure stays red", func(t *testing.T) {
		m := commitsModel(t, pass)
		targets := m.CommitChecksTargets(now)
		require.Len(t, targets, 1)
		m.SetCommitChecks(targets[0], commitChecksWith(fail, optionalFail), nil, now)
		require.Equal(t, checks.CommitStateFailure, m.commitState(0))
	})

	t.Run("a failed fetch keeps the rollup and retries after the ttl", func(t *testing.T) {
		m := commitsModel(t, pass)
		targets := m.CommitChecksTargets(now)
		require.Len(t, targets, 1)
		require.False(t, m.SetCommitChecks(targets[0], data.CommitChecks{}, errBoom, now))
		require.Equal(t, checks.CommitStateFailure, m.commitState(0))
		require.Empty(t, m.CommitChecksTargets(now.Add(time.Second)))
		require.Len(t, m.CommitChecksTargets(now.Add(commitChecksTTL+time.Second)), 1)
	})

	t.Run("passing commits are never fetched", func(t *testing.T) {
		m := commitsModel(t, pass)
		m.pr.Data.Enriched.AllCommits.Nodes[0].Commit.StatusCheckRollup.State = "SUCCESS"
		require.Empty(t, m.CommitChecksTargets(now))
		require.Equal(t, checks.CommitStateSuccess, m.commitState(0))
	})

	t.Run("other tabs fetch nothing", func(t *testing.T) {
		m := commitsModel(t, pass)
		m.carousel.MoveRight()
		require.Empty(t, m.CommitChecksTargets(now))
	})
}

var errBoom = errBoomT("boom")

type errBoomT string

func (e errBoomT) Error() string { return string(e) }
