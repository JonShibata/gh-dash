package context

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/stacks"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
	"github.com/dlvhdr/gh-dash/v4/internal/unread"
	"github.com/dlvhdr/gh-dash/v4/internal/utils"
)

type State = int

const (
	TaskStart State = iota
	TaskFinished
	TaskError
)

type Task struct {
	Id           string
	StartText    string
	FinishedText string
	State        State
	Error        error
	StartTime    time.Time
	FinishedTime *time.Time
	// Silent suppresses footer/status display for this task. Used by
	// background auto-refresh fetches so the list re-fetch every N
	// seconds doesn't flash "Fetching PRs..." in the status bar.
	Silent bool
}

type ProgramContext struct {
	RepoPath             string
	RepoUrl              string
	User                 string
	ScreenHeight         int
	ScreenWidth          int
	MainContentWidth     int
	MainContentHeight    int
	DynamicPreviewWidth  int
	DynamicPreviewHeight int    // calculated preview height for bottom mode
	PreviewPosition      string // resolved "right" or "bottom"
	SidebarOpen          bool
	// LiveUpdates is true while the shared cache keeps the current view
	// refreshed every few seconds. The list's "updated N ago" text is then
	// dropped: it would only tick up and reset on every refresh.
	LiveUpdates bool
	Config      *config.Config
	ConfigFlag  string
	Version     string
	View        config.ViewType
	Error       error
	StartTask   func(task Task) tea.Cmd
	Theme       theme.Theme
	Styles      Styles
	// Unread is the unread-activity store shared with the gh-pr-watch
	// daemon. A nil store reports no unread items.
	Unread *unread.Store
	// Stacks caches GitHub's stacked-PR membership. A nil store reports no
	// stacks.
	Stacks *stacks.Store
}

func (ctx *ProgramContext) GetViewSectionsConfig() []config.SectionConfig {
	var configs []config.SectionConfig
	switch ctx.View {
	case config.RepoView:
		t := config.RepoView
		configs = append(configs, config.PrsSectionConfig{
			Title:   "Local Branches",
			Filters: "author:@me is:open",
			Limit:   utils.IntPtr(20),
			Type:    &t,
		}.ToSectionConfig())
	case config.NotificationsView:
		for _, cfg := range ctx.Config.NotificationsSections {
			configs = append(configs, cfg.ToSectionConfig())
		}
	case config.PRsView:
		for _, cfg := range ctx.Config.PRSections {
			configs = append(configs, cfg.ToSectionConfig())
		}
	case config.IssuesView:
		for _, cfg := range ctx.Config.IssuesSections {
			configs = append(configs, cfg.ToSectionConfig())
		}
	}

	return append([]config.SectionConfig{{Title: ""}}, configs...)
}
