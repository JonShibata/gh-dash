package prview

import (
	"testing"

	graphql "github.com/cli/shurcooL-graphql"
	checks "github.com/dlvhdr/x/gh-checks"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
)

const verdictCommit = "https://github.com/o/r/commit/abc123"

func verdictModel(t *testing.T, runs ...data.CheckRun) Model {
	t.Helper()
	m := newTestModelForChecks(t, checksTestOptions{checkRuns: runs})
	m.pr.Data.Enriched.Commits.Nodes[0].Commit.CommitUrl = verdictCommit
	return m
}

func notRequired(run data.CheckRun) data.CheckRun {
	run.IsRequired = false
	return run
}

func TestChecksVerdictMatchesTheChecksTab(t *testing.T) {
	pass := makeCheckRun("build", "COMPLETED", checks.CheckRunStateSuccess)
	fail := makeCheckRun("unit", "COMPLETED", checks.CheckRunStateFailure)
	running := makeCheckRun("e2e", "IN_PROGRESS", "")
	optionalFail := notRequired(makeCheckRun("lint", "COMPLETED", checks.CheckRunStateFailure))

	for name, tc := range map[string]struct {
		runs []data.CheckRun
		want checks.CommitState
	}{
		"only a non-required check fails":         {[]data.CheckRun{optionalFail, pass}, checks.CommitStateSuccess},
		"only non-required checks, none passed":   {[]data.CheckRun{optionalFail}, checks.CommitStateSuccess},
		"a required check fails":                  {[]data.CheckRun{fail, pass}, checks.CommitStateFailure},
		"required and non-required both fail":     {[]data.CheckRun{fail, optionalFail, pass}, checks.CommitStateFailure},
		"a check is still running":                {[]data.CheckRun{running, pass}, checks.CommitStatePending},
		"non-required fails while one is running": {[]data.CheckRun{optionalFail, running}, checks.CommitStatePending},
		"all pass": {[]data.CheckRun{pass}, checks.CommitStateSuccess},
	} {
		t.Run(name, func(t *testing.T) {
			m := verdictModel(t, tc.runs...)

			state, commit, ok := ChecksVerdict(m.pr.Data)
			require.True(t, ok)
			require.Equal(t, tc.want, state)
			require.Equal(t, verdictCommit, commit, "the verdict names the commit it was computed for")

			// And it is the very status the Checks tab shows.
			_, tabStatus := m.viewChecksStatus()
			switch state {
			case checks.CommitStateSuccess:
				require.Equal(t, statusSuccess, tabStatus)
			case checks.CommitStateFailure:
				require.Equal(t, statusFailure, tabStatus)
			default:
				require.Equal(t, statusWaiting, tabStatus)
			}
		})
	}
}

func TestChecksVerdictKeepsADeferredRequiredFailureRed(t *testing.T) {
	// A PR stacked on another has a base no ruleset covers, so GitHub calls every check
	// not required; one the default branch requires is still a real failure.
	m := verdictModel(t,
		notRequired(makeCheckRun("unit", "COMPLETED", checks.CheckRunStateFailure)),
		notRequired(makeCheckRun("lint", "COMPLETED", checks.CheckRunStateFailure)),
	)
	m.pr.Data.Enriched.BaseRefName = "parent-pr-branch"
	m.pr.Data.Enriched.DefaultBranch.DefaultBranchRef.Name = "master"
	m.pr.Data.Enriched.DefaultBranch.DefaultBranchRef.BranchProtectionRule.RequiredStatusCheckContexts =
		[]graphql.String{"unit"}

	state, _, ok := ChecksVerdict(m.pr.Data)
	require.True(t, ok)
	require.Equal(t, checks.CommitStateFailure, state)
}

func TestChecksVerdictNeedsEnrichedCheckData(t *testing.T) {
	m := verdictModel(t, makeCheckRun("build", "COMPLETED", checks.CheckRunStateSuccess))

	notEnriched := *m.pr.Data
	notEnriched.IsEnriched = false
	_, _, ok := ChecksVerdict(&notEnriched)
	require.False(t, ok)

	_, _, ok = ChecksVerdict(nil)
	require.False(t, ok)

	empty := *m.pr.Data
	empty.Enriched.Commits.Nodes = nil
	_, _, ok = ChecksVerdict(&empty)
	require.False(t, ok)

	none := verdictModel(t)
	_, _, ok = ChecksVerdict(none.pr.Data)
	require.False(t, ok, "no checks reported yet: nothing to decide")
}
