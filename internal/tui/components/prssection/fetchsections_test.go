package prssection

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/section"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

func sectionsContext(t *testing.T) *context.ProgramContext {
	t.Helper()
	cfg, err := config.ParseConfig(config.Location{
		ConfigFlag:       "../../../config/testdata/test-config.yml",
		SkipGlobalConfig: true,
	})
	require.NoError(t, err)
	cfg.PRSections = []config.PrsSectionConfig{
		{Title: "A", Filters: "is:open a"},
		{Title: "B", Filters: "is:open b"},
		{Title: "C", Filters: "is:open c"},
	}
	ctx := &context.ProgramContext{
		Config:    &cfg,
		View:      config.PRsView,
		StartTask: func(context.Task) tea.Cmd { return nil },
	}
	ctx.Theme = theme.ParseTheme(ctx.Config)
	ctx.Styles = context.InitStyles(ctx.Theme)
	return ctx
}

func fetchedIDs(sections []section.Section) []int {
	var ids []int
	for _, s := range sections {
		if s.(*Model).HasFetched() {
			ids = append(ids, s.GetId())
		}
	}
	return ids
}

func TestFetchSectionsFetchesOnlyTheRequestedSection(t *testing.T) {
	ctx := sectionsContext(t)

	sections, _ := FetchSections(ctx, nil, 2)
	require.Len(t, sections, 3, "every configured section still gets a model")
	require.Equal(t, []int{2}, fetchedIDs(sections), "the others wait for their first visit")

	all, _ := FetchAllSections(ctx, nil)
	require.Equal(t, []int{1, 2, 3}, fetchedIDs(all), "FetchAllSections keeps fetching everything")
}

func TestFirstFetchOfALazySectionShowsTheLoadingState(t *testing.T) {
	ctx := sectionsContext(t)
	sections, _ := FetchSections(ctx, nil, 1)

	untouched := sections[1].(*Model)
	require.False(t, untouched.HasFetched())
	cmds := untouched.FetchNextPageSectionRows()
	require.NotEmpty(t, cmds)
	require.True(t, untouched.HasFetched())
	require.True(t, untouched.IsLoading, "a first fetch shows the loading state")
}

func TestBackgroundRefreshDoesNotMakeTheTabShowASpinner(t *testing.T) {
	sections, _ := FetchSections(sectionsContext(t), nil, 1)
	m := sections[0].(*Model)

	// First load: the tab shows its spinner until rows arrive.
	m.FetchNextPageSectionRows()
	require.True(t, m.GetIsLoading(), "first fetch shows loading")
	_, _ = m.Update(SectionPullRequestsFetchedMsg{TaskId: m.LastFetchTaskId, TotalCount: 0})
	require.False(t, m.GetIsLoading())

	// A background refresh keeps the title and count on the tab.
	m.SoftReset()
	m.FetchNextPageSectionRows()
	require.False(t, m.GetIsLoading(), "a silent refresh must not swap the tab title for a spinner")

	// A refresh the user asked for does show it, until the rows land.
	m.SoftReset()
	m.FetchNextPageSectionRows()
	m.MarkLoading()
	require.True(t, m.GetIsLoading())
	_, _ = m.Update(SectionPullRequestsFetchedMsg{TaskId: m.LastFetchTaskId, TotalCount: 0})
	require.False(t, m.GetIsLoading())
}

func TestPagerDropsTheUpdatedAgeWhileTheViewIsLive(t *testing.T) {
	ctx := sectionsContext(t)
	sections, _ := FetchSections(ctx, nil, 1)
	m := sections[0].(*Model)
	m.TotalCount = 3
	m.SingularForm = "PR"

	stale := time.Now().Add(-3 * time.Second)
	m.Table.UpdateLastUpdated(stale)
	ctx.LiveUpdates = false
	require.Contains(t, m.GetPagerContent(), "Updated", "without live refresh the age is useful")

	ctx.LiveUpdates = true
	a := m.GetPagerContent()
	m.Table.UpdateLastUpdated(time.Now().Add(-9 * time.Second))
	b := m.GetPagerContent()
	require.NotContains(t, a, "Updated")
	require.Equal(t, a, b, "the bar must not change as the data ages a few seconds")
	require.Contains(t, a, "PR 1/3 (fetched 0)")
}
