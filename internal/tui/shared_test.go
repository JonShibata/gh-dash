package tui

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/cachedaemon"
	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/branchsidebar"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/footer"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/issueview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/notificationview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prssection"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/section"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/sidebar"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/tabs"
	tuictx "github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/keys"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

// startTestDaemon runs a cache daemon in-process and points the shared
// cache at it, so no binary is spawned.
func startTestDaemon(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ghd")
	require.NoError(t, err)
	sock := filepath.Join(dir, "c.sock")
	t.Setenv(cachedaemon.SocketEnv, sock)

	ln, err := cachedaemon.Listen(sock)
	require.NoError(t, err)
	s := cachedaemon.NewServer(cachedaemon.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, ln); close(done) }()
	t.Cleanup(func() {
		data.DisableSharedCache()
		cancel()
		<-done
		os.RemoveAll(dir)
	})
}

// newSharedModel returns a PRs-view model with a search section (0) and
// three configured sections. Sections 1 and 2 have been fetched, 3 has not.
func newSharedModel(t *testing.T) Model {
	t.Helper()
	cfg, err := config.ParseConfig(config.Location{
		ConfigFlag:       "../config/testdata/test-config.yml",
		SkipGlobalConfig: true,
	})
	require.NoError(t, err)
	cfg.PRSections = []config.PrsSectionConfig{
		{Title: "A", Filters: "is:open a"},
		{Title: "B", Filters: "is:open b"},
		{Title: "C", Filters: "is:open c"},
	}
	cfg.CacheDaemon = config.CacheDaemonConfig{Enabled: true, IntervalSeconds: 30}

	ctx := &tuictx.ProgramContext{
		Config:    &cfg,
		View:      config.PRsView,
		StartTask: func(tuictx.Task) tea.Cmd { return nil },
	}
	ctx.Theme = theme.ParseTheme(ctx.Config)
	ctx.Styles = tuictx.InitStyles(ctx.Theme)

	prs := []section.Section{}
	search := prssection.NewModel(0, ctx, config.PrsSectionConfig{Filters: "archived:false"}, time.Now(), time.Now())
	prs = append(prs, &search)
	for i, sc := range cfg.PRSections {
		s := prssection.NewModel(i+1, ctx, sc, time.Now(), time.Now())
		if i < 2 {
			s.LastFetchTaskId = "seed"
		}
		prs = append(prs, &s)
	}

	m := Model{
		ctx:              ctx,
		keys:             keys.Keys,
		prs:              prs,
		currSectionId:    1,
		sidebar:          sidebar.NewModel(),
		footer:           footer.NewModel(ctx),
		tabs:             tabs.NewModel(ctx),
		prView:           prview.NewModel(ctx),
		issueSidebar:     issueview.NewModel(ctx),
		branchSidebar:    branchsidebar.NewModel(ctx),
		notificationView: notificationview.NewModel(ctx),
	}
	m.tabs.SetSections(m.prs)
	return m
}

// update applies msg and returns the resulting model; Model.Update has a
// value receiver, so state changes live in the returned copy.
func update(m Model, msg tea.Msg) Model {
	next, _ := m.Update(msg)
	return next.(Model)
}

func taskIDs(m Model) []string {
	ids := make([]string, len(m.prs))
	for i, s := range m.prs {
		ids[i] = s.(*prssection.Model).LastFetchTaskId
	}
	return ids
}

func enableShared(t *testing.T, m *Model) {
	t.Helper()
	startTestDaemon(t)
	cmd := m.setupSharedCache()
	require.NotNil(t, cmd, "an enabled shared cache waits for pushes")
	require.True(t, m.sharedDrivesView())
}

func TestSharedCacheIsOffUnlessConfigured(t *testing.T) {
	m := newSharedModel(t)
	m.ctx.Config.CacheDaemon = config.CacheDaemonConfig{}

	require.Nil(t, m.setupSharedCache())
	require.Zero(t, m.sharedInterval)
	require.False(t, m.sharedDrivesView())
	require.Zero(t, m.refetchInterval()-time.Duration(m.ctx.Config.Defaults.RefetchIntervalMinutes)*time.Minute,
		"without the shared cache the configured interval is untouched")
}

func TestSharedIntervalComesFromTheMostSpecificSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		daemonSeconds, refetchSeconds int
		want                          time.Duration
	}{
		"daemon setting wins":       {7, 45, 7 * time.Second},
		"falls back to refetch":     {0, 45, 45 * time.Second},
		"falls back to the default": {0, 0, 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			m := newSharedModel(t)
			m.ctx.Config.CacheDaemon.IntervalSeconds = tc.daemonSeconds
			m.ctx.Config.Defaults.RefetchIntervalSeconds = tc.refetchSeconds
			enableShared(t, &m)
			require.Equal(t, tc.want, m.sharedInterval)
			require.Equal(t, tc.want, m.refetchInterval(), "the tick follows the daemon interval")
		})
	}
}

func TestSharedCacheFallsBackWhenTheDaemonCannotStart(t *testing.T) {
	m := newSharedModel(t)
	// Nothing listens here and the test binary cannot act as a daemon.
	t.Setenv(cachedaemon.SocketEnv, filepath.Join(os.TempDir(), "ghd-nothing", "c.sock"))
	t.Cleanup(data.DisableSharedCache)

	require.Nil(t, m.setupSharedCache())
	require.False(t, m.sharedDrivesView(), "the legacy per-instance polling stays in charge")
}

func TestTickRefreshesOnlyTheSelectedSection(t *testing.T) {
	m := newSharedModel(t)
	enableShared(t, &m)
	before := taskIDs(m)

	_, cmd := m.Update(intervalRefresh(time.Now()))
	require.NotNil(t, cmd)

	after := taskIDs(m)
	require.NotEqual(t, before[1], after[1], "the section on screen is re-read")
	require.Equal(t, before[0], after[0], "the search section is not")
	require.Equal(t, before[2], after[2], "a tab nobody is looking at costs nothing")
	require.Equal(t, before[3], after[3])
}

func TestDaemonPushRefreshesOnlyWhatIsDisplayed(t *testing.T) {
	m := newSharedModel(t)
	enableShared(t, &m)
	before := taskIDs(m)

	_, cmd := m.Update(sharedUpdateMsg{})
	require.NotNil(t, cmd, "the listener re-arms itself")

	after := taskIDs(m)
	require.NotEqual(t, before[1], after[1])
	require.Equal(t, before[2], after[2])
	require.Equal(t, before[3], after[3])
}

func TestNavigationFetchesTheNewSectionAndLeavesTheOldOne(t *testing.T) {
	m := newSharedModel(t)
	enableShared(t, &m)
	before := taskIDs(m)

	// Move to section 2, which was fetched earlier and may be stale.
	m = update(m, tea.KeyPressMsg{Text: "l"})
	require.Equal(t, 2, m.currSectionId)
	after := taskIDs(m)
	require.NotEqual(t, before[2], after[2], "the section moved to is re-read")
	require.Equal(t, before[1], after[1], "the one left behind is not")

	// Move to section 3, which has never been fetched: first visit.
	require.Empty(t, after[3])
	m = update(m, tea.KeyPressMsg{Text: "l"})
	require.Equal(t, 3, m.currSectionId)
	require.NotEmpty(t, taskIDs(m)[3], "an unvisited tab is fetched when first opened")
}

func TestSearchSectionIsNotFetchedBeforeTheUserSearches(t *testing.T) {
	m := newSharedModel(t)
	enableShared(t, &m)
	m.currSectionId = 0

	_, _ = m.Update(intervalRefresh(time.Now()))
	require.Empty(t, taskIDs(m)[0], "an empty search must not become a GitHub-wide query")

	m.prs[0].(*prssection.Model).LastFetchTaskId = "searched"
	_, _ = m.Update(intervalRefresh(time.Now()))
	require.NotEqual(t, "searched", taskIDs(m)[0], "once the user has searched it is kept fresh")
}

func TestLazyStartFetchesOnlyTheDefaultSection(t *testing.T) {
	m := newSharedModel(t)
	enableShared(t, &m)
	m.prs = nil

	sections, _ := m.fetchAllViewSections()
	var fetched []int
	for _, s := range sections {
		if s.(*prssection.Model).HasFetched() {
			fetched = append(fetched, s.GetId())
		}
	}
	require.Equal(t, []int{1}, fetched)
}

func TestWithoutTheSharedCacheEverySectionIsFetchedAtStart(t *testing.T) {
	m := newSharedModel(t)
	m.prs = nil

	sections, _ := m.fetchAllViewSections()
	var fetched []int
	for _, s := range sections {
		if s.(*prssection.Model).HasFetched() {
			fetched = append(fetched, s.GetId())
		}
	}
	require.Equal(t, []int{1, 2, 3}, fetched)
}

func TestRefreshLeavesTheTabBarAlone(t *testing.T) {
	m := newSharedModel(t)
	enableShared(t, &m)
	m = update(m, updateFooterMsg{}) // settle the initial render
	before := m.tabs.View()

	for range 3 {
		m = update(m, intervalRefresh(time.Now()))
		m = update(m, sharedUpdateMsg{})
	}

	require.Equal(t, before, m.tabs.View(), "a background refresh must not flicker the query tabs")
	require.False(t, m.prs[1].GetIsLoading())
}

func TestStatusBarGoesQuietOnlyWhileTheSharedCacheDrivesTheView(t *testing.T) {
	m := newSharedModel(t)
	m = update(m, updateFooterMsg{})
	require.False(t, m.ctx.LiveUpdates, "without the shared cache the age is shown, as before")

	enableShared(t, &m)
	m = update(m, updateFooterMsg{})
	require.True(t, m.ctx.LiveUpdates)

	data.DisableSharedCache()
	m = update(m, updateFooterMsg{})
	require.False(t, m.ctx.LiveUpdates, "if the daemon goes away the age comes back")
}
