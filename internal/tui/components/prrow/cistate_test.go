package prrow

import (
	"encoding/json"
	"testing"

	"charm.land/lipgloss/v2"
	checks "github.com/dlvhdr/x/gh-checks"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/constants"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

// listPR is a PR as the list query returns it: one newest commit and GitHub's
// rollup state for it.
func listPR(t *testing.T, commitUrl, rollup string) *data.PullRequestData {
	t.Helper()
	var p data.PullRequestData
	raw := `{"Commits":{"Nodes":[{"Commit":{"CommitUrl":"` + commitUrl +
		`","StatusCheckRollup":{"State":"` + rollup + `"}}}]}}`
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	return &p
}

func TestCIStateFollowsTheChecksVerdictOnlyForAFailingRollup(t *testing.T) {
	const c1, c2 = "https://github.com/o/r/commit/aaa", "https://github.com/o/r/commit/bbb"
	for name, tc := range map[string]struct {
		rollup  string
		verdict checks.CommitState
		commit  string
		want    checks.CommitState
	}{
		"non-required failures only: green":       {"FAILURE", checks.CommitStateSuccess, c1, checks.CommitStateSuccess},
		"same for an errored rollup":              {"ERROR", checks.CommitStateSuccess, c1, checks.CommitStateSuccess},
		"a required failure stays red":            {"FAILURE", checks.CommitStateFailure, c1, checks.CommitStateFailure},
		"required checks still running: pending":  {"FAILURE", checks.CommitStatePending, c1, checks.CommitStatePending},
		"verdict for an older commit is ignored":  {"FAILURE", checks.CommitStateSuccess, c2, checks.CommitStateFailure},
		"no verdict yet: GitHub's rollup":         {"FAILURE", "", "", checks.CommitStateFailure},
		"a passing rollup is never overridden":    {"SUCCESS", checks.CommitStateFailure, c1, checks.CommitStateSuccess},
		"a pending rollup is never overridden":    {"PENDING", checks.CommitStateSuccess, c1, checks.CommitStatePending},
		"verdict without a commit is not trusted": {"FAILURE", checks.CommitStateSuccess, "", checks.CommitStateFailure},
	} {
		t.Run(name, func(t *testing.T) {
			d := Data{
				Primary:             listPR(t, c1, tc.rollup),
				ChecksVerdict:       tc.verdict,
				ChecksVerdictCommit: tc.commit,
			}
			require.Equal(t, tc.want, d.CIState())
		})
	}
}

func TestListShowsGreenCheckForNonRequiredFailures(t *testing.T) {
	cfg, err := config.ParseConfig(config.Location{
		ConfigFlag:       "../../../config/testdata/test-config.yml",
		SkipGlobalConfig: true,
	})
	require.NoError(t, err)
	ctx := &context.ProgramContext{Config: &cfg}
	ctx.Theme = theme.ParseTheme(ctx.Config)
	ctx.Styles = context.InitStyles(ctx.Theme)

	const commit = "https://github.com/o/r/commit/aaa"
	render := func(d Data) string {
		pr := &PullRequest{Ctx: ctx, Data: &d}
		return lipgloss.NewStyle().Render(pr.renderCiStatus())
	}

	pending := render(Data{Primary: listPR(t, commit, "FAILURE")})
	require.Contains(t, pending, constants.EmptyIcon, "a failing rollup is neutral until its verdict is in")
	require.NotContains(t, pending, constants.FailureIcon)
	require.NotContains(t, pending, constants.SuccessIcon)

	red := render(Data{
		Primary:             listPR(t, commit, "FAILURE"),
		ChecksVerdict:       checks.CommitStateFailure,
		ChecksVerdictCommit: commit,
	})
	require.Contains(t, red, constants.FailureIcon, "a required failure is red")

	// A verdict for an older commit does not count.
	stale := render(Data{
		Primary:             listPR(t, commit, "FAILURE"),
		ChecksVerdict:       checks.CommitStateSuccess,
		ChecksVerdictCommit: "https://github.com/o/r/commit/old",
	})
	require.Equal(t, pending, stale)

	green := render(Data{
		Primary:             listPR(t, commit, "FAILURE"),
		ChecksVerdict:       checks.CommitStateSuccess,
		ChecksVerdictCommit: commit,
	})
	require.Contains(t, green, constants.SuccessIcon)
	require.NotContains(t, green, constants.FailureIcon)
	require.NotEqual(t, red, green)
}
