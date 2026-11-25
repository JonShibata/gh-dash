package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	log "charm.land/log/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prssection"
)

// defaultSharedInterval is how often displayed data is refreshed from
// GitHub when the config does not say.
const defaultSharedInterval = 30 * time.Second

// sharedUpdateMsg says the shared cache daemon refreshed data this instance
// displays.
type sharedUpdateMsg struct{}

// setupSharedCache turns on the shared cache daemon if the config asks for
// it. It must run before the first fetch.
func (m *Model) setupSharedCache() tea.Cmd {
	cfg := m.ctx.Config.CacheDaemon
	if !cfg.Enabled {
		return nil
	}
	interval := defaultSharedInterval
	switch {
	case cfg.IntervalSeconds > 0:
		interval = time.Duration(cfg.IntervalSeconds) * time.Second
	case m.ctx.Config.Defaults.RefetchIntervalSeconds > 0:
		interval = time.Duration(m.ctx.Config.Defaults.RefetchIntervalSeconds) * time.Second
	}
	if err := data.EnableSharedCache(interval); err != nil {
		log.Warn("shared cache unavailable, querying GitHub directly", "err", err)
		return nil
	}
	m.sharedInterval = interval
	return waitForSharedUpdate()
}

// waitForSharedUpdate blocks until the daemon reports a refresh. Re-arm it
// from the handler of sharedUpdateMsg.
func waitForSharedUpdate() tea.Cmd {
	ch := data.SharedCacheUpdates()
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		<-ch
		return sharedUpdateMsg{}
	}
}

// sharedDrivesView reports whether the shared cache owns refreshing the
// current view. It does for the PRs view while the daemon is reachable:
// there, the instance only asks for what it displays, and the daemon does
// the polling once for all instances. Other views, and an unreachable
// daemon, keep the per-instance polling and its pollgate.
func (m *Model) sharedDrivesView() bool {
	return m.sharedInterval > 0 && m.ctx.View == config.PRsView && data.SharedCacheHealthy()
}

// refreshPRSection re-reads a PR section through the cache, keeping its rows
// on screen. A section that has never been fetched is fetched normally,
// except the free-form search section, which has nothing to fetch until the
// user searches.
func refreshPRSection(s *prssection.Model) []tea.Cmd {
	if s == nil {
		return nil
	}
	if !s.HasFetched() {
		if s.GetId() == 0 {
			return nil
		}
		return s.FetchNextPageSectionRows()
	}
	s.SoftReset()
	return s.FetchNextPageSectionRows()
}

// refreshDisplayed re-reads what this instance shows: the selected section
// and the PR open in the sidebar. Nothing else is touched, so tabs nobody is
// looking at cost nothing. Reads go through the daemon, which answers from
// its copy unless that is older than the refresh interval.
func (m *Model) refreshDisplayed() []tea.Cmd {
	var cmds []tea.Cmd
	if s, ok := m.getCurrSection().(*prssection.Model); ok {
		cmds = append(cmds, refreshPRSection(s)...)
	}
	cmds = append(cmds, m.prView.RefreshEnrichedCurrRow())
	return cmds
}

// refreshOnNavigate is refreshDisplayed for a move to another section.
func (m *Model) refreshOnNavigate() tea.Cmd {
	if !m.sharedDrivesView() {
		return nil
	}
	s, ok := m.getCurrSection().(*prssection.Model)
	if !ok {
		return nil
	}
	return tea.Batch(refreshPRSection(s)...)
}
