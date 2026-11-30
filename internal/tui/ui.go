package tui

import (
	"fmt"
	"image/color"
	"io"
	"math"
	"os"
	"reflect"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	log "charm.land/log/v2"
	"github.com/atotto/clipboard"
	"github.com/cli/go-gh/v2/pkg/browser"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/git"
	"github.com/dlvhdr/gh-dash/v4/internal/stacks"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/common"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/branch"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/branchsidebar"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/footer"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/issuessection"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/issueview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/notificationrow"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/notificationssection"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/notificationview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/overlay"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prssection"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/reposection"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/section"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/sidebar"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/tabs"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/tasks"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/constants"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/keys"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/markdown"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/pollgate"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
	"github.com/dlvhdr/gh-dash/v4/internal/unread"
)

// titlePrefix matches a leading ticket key or number such as "DEFBE-123 9:", "DEFBE-123:" or "42:".
var titlePrefix = regexp.MustCompile(`^\s*(?:[A-Za-z][A-Za-z0-9]*-\d+(?:\s+\d+)?|\d+)\s*:\s*`)

type Model struct {
	keys             *keys.KeyMap
	sidebar          sidebar.Model
	prView           prview.Model
	issueSidebar     issueview.Model
	branchSidebar    branchsidebar.Model
	notificationView notificationview.Model
	currSectionId    int
	footer           footer.Model
	repo             section.Section
	prs              []section.Section
	issues           []section.Section
	notifications    []section.Section
	tabs             tabs.Model
	ctx              *context.ProgramContext
	taskSpinner      spinner.Model
	tasks            map[string]context.Task
	// lastViewedRowKey is "<sectionId>:<prNumber>" of the row currently
	// shown in the sidebar. Compared on SectionMsg to distinguish between
	// "the user moved the cursor" (needs full sidebar reset: tab → first,
	// scroll → top, re-enrich) and "this section's data updated under a
	// stationary cursor" (just sync sidebar content). Empty when nothing
	// is selected yet.
	lastViewedRowKey string
	positionOverride string // "" means no override, "right" or "bottom"
	// detailFullscreen makes the preview pane occupy the entire content
	// area and hides the section list. Toggled with Enter (in) and
	// Esc/q/Backspace (out). Only meaningful when a row is selected.
	detailFullscreen bool
	// focusUrl is the --focus target; cleared once the Activity tab has jumped to it.
	focusUrl string
	// sharedInterval is the refresh interval of the shared cache daemon, or
	// 0 when the daemon is off. See sharedDrivesView.
	sharedInterval time.Duration
}

const (
	taskClearDelay      = 2 * time.Second
	taskErrorClearDelay = 7 * time.Second
)

func NewModel(location config.Location) Model {
	taskSpinner := spinner.Model{Spinner: spinner.Dot}
	m := Model{
		keys:        keys.Keys,
		sidebar:     sidebar.NewModel(),
		taskSpinner: taskSpinner,
		tasks:       map[string]context.Task{},
		focusUrl:    location.FocusUrl,
	}

	version := "dev"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Sum != "" {
		version = info.Main.Version
	}

	m.ctx = &context.ProgramContext{
		RepoPath:   location.RepoPath,
		ConfigFlag: location.ConfigFlag,
		Version:    version,
		StartTask: func(task context.Task) tea.Cmd {
			log.Info("Starting task", "id", task.Id)
			task.StartTime = time.Now()
			m.tasks[task.Id] = task
			return m.taskSpinner.Tick
		},
		Theme:  *theme.DefaultTheme,
		Unread: unread.New(),
		Stacks: stacks.NewStore(),
	}

	m.footer = footer.NewModel(m.ctx)
	m.prView = prview.NewModel(m.ctx)
	m.issueSidebar = issueview.NewModel(m.ctx)
	m.branchSidebar = branchsidebar.NewModel(m.ctx)
	m.notificationView = notificationview.NewModel(m.ctx)
	m.tabs = tabs.NewModel(m.ctx)

	return m
}

func (m *Model) initScreen() tea.Msg {
	showError := func(err error) {
		styles := log.DefaultStyles()
		styles.Key = lipgloss.NewStyle().
			Foreground(lipgloss.Color("1")).
			Bold(true)
		styles.Separator = lipgloss.NewStyle()

		logger := log.New(os.Stderr)
		logger.SetStyles(styles)
		logger.SetTimeFormat(time.RFC3339)
		logger.SetReportTimestamp(true)
		logger.SetPrefix("Reading config file")
		logger.SetReportCaller(true)

		logger.
			Fatal(
				"failed parsing config file",
				"location",
				m.ctx.ConfigFlag,
				"err",
				err,
			)
	}

	cfg, err := config.ParseConfig(
		config.Location{RepoPath: m.ctx.RepoPath, ConfigFlag: m.ctx.ConfigFlag},
	)
	if err != nil {
		showError(err)
		return initMsg{Config: cfg}
	}

	var url string
	if config.IsFeatureEnabled(config.FF_REPO_VIEW) && m.ctx.RepoPath != "" {
		res, err := git.GetOriginUrl(m.ctx.RepoPath)
		if err != nil {
			showError(err)
			return initMsg{Config: cfg}
		}
		url = res
	}

	err = keys.Rebind(
		cfg.Keybindings.Universal,
		cfg.Keybindings.Issues,
		cfg.Keybindings.Prs,
		cfg.Keybindings.Branches,
		cfg.Keybindings.Notifications,
	)
	if err != nil {
		showError(err)
	}

	return initMsg{Config: cfg, RepoUrl: url}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, m.initScreen)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var (
		cmd             tea.Cmd
		tabsCmd         tea.Cmd
		sidebarCmd      tea.Cmd
		prViewCmd       tea.Cmd
		issueSidebarCmd tea.Cmd
		footerCmd       tea.Cmd
		cmds            []tea.Cmd
		currSection     = m.getCurrSection()
		currRowData     = m.getCurrRowData()
	)

	switch msg := msg.(type) {
	case tea.KeyMsg:
		log.Info("Key pressed", "key", msg.String())
		m.ctx.Error = nil

		if currSection != nil && (currSection.IsSearchFocused() ||
			currSection.IsPromptConfirmationFocused()) {
			cmd = m.updateSection(currSection.GetId(), currSection.GetType(), msg)
			return m, cmd
		}

		if m.prView.IsTextInputBoxFocused() {
			m.prView, cmd = m.prView.Update(msg)
			m.syncSidebar()
			return m, cmd
		}

		if m.issueSidebar.IsTextInputBoxFocused() {
			m.issueSidebar, cmd, _ = m.issueSidebar.Update(msg)
			m.syncSidebar()
			return m, cmd
		}

		if m.footer.ShowConfirmQuit && (msg.String() == "y" || msg.String() == "enter") {
			return m, tea.Quit
		} else if m.footer.ShowConfirmQuit {
			m.footer.SetShowConfirmQuit(false)
			return m, nil
		}

		// Image-hint probe: when the sidebar is showing a PR and the
		// user types a digit (or completes a 2-char hint), open the
		// referenced image in kitty. Returns false when the key isn't a
		// hint, so non-image keypresses fall through to existing
		// handlers untouched.
		if m.sidebar.IsOpen && !m.prView.IsTextInputBoxFocused() {
			if consumed, target := m.prView.HandleImageHintKey(msg.String()); consumed {
				if target != nil {
					return m, prview.DownloadImageCmd(target.URL, m.prView.RepoNameWithOwner())
				}
				return m, nil
			}
		}

		// Handle notification PR/Issue action confirmation
		if m.notificationView.HasPendingAction() {
			var action string
			m.notificationView, action = m.notificationView.Update(msg)
			if action != "" {
				return m, m.executeNotificationAction(action)
			}
			return m, nil
		}

		// Detail-fullscreen mode: hijack list-navigation keys to scroll
		// the preview viewport instead of moving the (hidden) row cursor.
		// Esc/Backspace exits back to the split layout. Enter/PageUp/
		// PageDown/Toggle keys still flow through the main switch below.
		if m.detailFullscreen {
			onActivity := m.prView.SelectedTab() == prview.ActivityTab
			onCommits := m.prView.SelectedTab() == prview.CommitsTab
			tid, isResolved, hasThread := "", false, false
			if onActivity {
				tid, isResolved, hasThread = m.prView.FocusedThread()
			}
			switch {
			case key.Matches(msg, m.keys.ExitDetail):
				m.detailFullscreen = false
				m.sidebar.Fullscreen = false
				m.syncMainContentDimensions()
				m.syncProgramContext()
				return m, m.syncSidebar()
			case key.Matches(msg, m.keys.PrevSection):
				// h/l (and arrow keys) drive PR-tab navigation in
				// split mode. With the list hidden, repurpose them to
				// move between prview tabs (Overview/Activity/Commits/
				// …) — the same thing [/] does, with the more intuitive
				// h/l keys.
				m.prView.PrevTab()
				m.syncSidebar()
				return m, nil
			case key.Matches(msg, m.keys.NextSection):
				m.prView.NextTab()
				m.syncSidebar()
				return m, nil
			case onCommits && key.Matches(msg, keys.PRKeys.NextReviewThread):
				m.moveCommitCursor(1)
				return m, nil
			case onCommits && key.Matches(msg, keys.PRKeys.PrevReviewThread):
				m.moveCommitCursor(-1)
				return m, nil
			case onCommits && (key.Matches(msg, keys.PRKeys.Diff) ||
				key.Matches(msg, m.keys.EnterDetail)):
				return m, m.openCommitDiff()
			case onCommits && key.Matches(msg, m.keys.Up):
				m.moveCommitCursor(-1)
				return m, nil
			case onCommits && key.Matches(msg, m.keys.Down):
				m.moveCommitCursor(1)
				return m, nil
			case onCommits && key.Matches(msg, m.keys.FirstLine):
				m.moveCommitCursor(math.MinInt32)
				return m, nil
			case onCommits && key.Matches(msg, m.keys.LastLine):
				m.moveCommitCursor(math.MaxInt32)
				return m, nil
			case onActivity && hasThread && key.Matches(msg, keys.PRKeys.ReviewThreadReplyResolve):
				// ctrl+r → reply to the focused thread AND resolve it on
				// submit. Only meaningful inside this scope.
				return m, m.openSidebarForReply(m.prView.SetIsReplyingAndResolving)
			case onActivity && hasThread && key.Matches(msg, keys.PRKeys.ReviewThreadReply):
				// R → reply to focused thread. Wins over the global
				// "refresh all" binding only inside this scope; r stays
				// Refresh everywhere. Uses the
				// reply-specific opener so we stay on the Activity tab
				// and the input renders inline beneath the focused
				// thread (instead of jumping to Overview).
				return m, m.openSidebarForReply(m.prView.SetIsReplyingToReview)
			case onActivity && hasThread && key.Matches(msg, keys.PRKeys.Close):
				// x → resolve / unresolve focused thread. Wins over the
				// global Close binding only inside this scope. Toggle
				// based on the thread's current IsResolved.
				if currSection != nil {
					action := "resolveThread:" + tid
					if isResolved {
						action = "unresolveThread:" + tid
					}
					return m, m.promptConfirmation(currSection, action)
				}
				return m, nil
			case onActivity && key.Matches(msg, keys.PRKeys.NextReviewThread):
				// n → move the activity list selection down one item. The
				// list is pinned and the detail pane reloads for the new
				// selection; nothing reflows, so no scroll math is needed.
				m.prView.MoveThreadCursor(1)
				m.syncSidebar()
				return m, nil
			case onActivity && key.Matches(msg, keys.PRKeys.PrevReviewThread):
				m.prView.MoveThreadCursor(-1)
				m.syncSidebar()
				return m, nil
			case onActivity && (key.Matches(msg, m.keys.Up) ||
				key.Matches(msg, m.keys.Down) ||
				key.Matches(msg, m.keys.FirstLine) ||
				key.Matches(msg, m.keys.LastLine) ||
				key.Matches(msg, m.keys.PageDown) ||
				key.Matches(msg, m.keys.PageUp)):
				// On the Activity tab, n/N move the list selection while
				// these keys all drive the detail pane: g/G jump to its
				// top/bottom, j/k scroll a line, PageUp/PageDown a chunk.
				switch {
				case key.Matches(msg, m.keys.FirstLine):
					m.prView.ScrollDetailToTop()
				case key.Matches(msg, m.keys.LastLine):
					m.prView.ScrollDetailToBottom()
				case key.Matches(msg, m.keys.Up):
					m.prView.ScrollDetail(-1)
				case key.Matches(msg, m.keys.Down):
					m.prView.ScrollDetail(1)
				case key.Matches(msg, m.keys.PageUp):
					m.prView.ScrollDetail(-10)
				case key.Matches(msg, m.keys.PageDown):
					m.prView.ScrollDetail(10)
				}
				m.syncSidebar()
				return m, nil
			case key.Matches(msg, m.keys.Up),
				key.Matches(msg, m.keys.Down),
				key.Matches(msg, m.keys.FirstLine),
				key.Matches(msg, m.keys.LastLine),
				key.Matches(msg, m.keys.PageDown),
				key.Matches(msg, m.keys.PageUp):
				// Non-Activity tabs: scroll the outer preview viewport.
				m.sidebar, sidebarCmd = m.sidebar.Update(msg)
				return m, sidebarCmd
			}
		}

		switch {
		case m.isUserDefinedKeybinding(msg):
			cmd = m.executeKeybinding(msg.String())
			return m, cmd

		case key.Matches(msg, m.keys.PrevSection):
			prevSection := m.getSectionAt(m.getPrevSectionId())
			if prevSection != nil {
				m.setCurrSectionId(prevSection.GetId())
				cmd = tea.Batch(m.onViewedRowChanged(), m.refreshOnNavigate())
			}

		case key.Matches(msg, m.keys.NextSection):
			nextSectionId := m.getNextSectionId()
			nextSection := m.getSectionAt(nextSectionId)
			if nextSection != nil {
				m.setCurrSectionId(nextSection.GetId())
				cmd = tea.Batch(m.onViewedRowChanged(), m.refreshOnNavigate())
			}

		case key.Matches(msg, m.keys.Down):
			if currSection != nil {
				prevRow := currSection.CurrRow()
				nextRow := currSection.NextRow()
				if prevRow != nextRow && nextRow == currSection.NumRows()-1 &&
					m.ctx.View != config.RepoView {
					cmds = append(cmds, currSection.FetchNextPageSectionRows()...)
				}
				cmd = m.onViewedRowChanged()
			}

		case key.Matches(msg, m.keys.Up):
			if currSection != nil {
				currSection.PrevRow()
				cmd = m.onViewedRowChanged()
			}

		case key.Matches(msg, m.keys.FirstLine):
			if currSection != nil {
				currSection.FirstItem()
				cmd = m.onViewedRowChanged()
			}

		case key.Matches(msg, m.keys.LastLine):
			if currSection != nil {
				if currSection.CurrRow()+1 < currSection.NumRows() {
					cmds = append(cmds, currSection.FetchNextPageSectionRows()...)
				}
				currSection.LastItem()
				cmd = m.onViewedRowChanged()
			}

		case key.Matches(msg, m.keys.EnterDetail) &&
			currRowData != nil &&
			(m.ctx.View == config.PRsView || m.ctx.View == config.IssuesView || m.ctx.View == config.RepoView):
			// Notifications view binds Enter to load the notification
			// subject; only fullscreen in list-style views with a row.
			m.detailFullscreen = true
			m.sidebar.IsOpen = true
			m.sidebar.Fullscreen = true
			m.syncMainContentDimensions()
			m.syncProgramContext()
			m.sidebar.ScrollToTop()
			cmd = m.syncSidebar()

		case m.ctx.View == config.PRsView && currRowData != nil && m.sidebar.IsOpen &&
			m.prView.SelectedTab() == prview.CommitsTab &&
			key.Matches(msg, keys.PRKeys.NextReviewThread):
			m.moveCommitCursor(1)
			return m, nil

		case m.ctx.View == config.PRsView && currRowData != nil && m.sidebar.IsOpen &&
			m.prView.SelectedTab() == prview.CommitsTab &&
			key.Matches(msg, keys.PRKeys.PrevReviewThread):
			m.moveCommitCursor(-1)
			return m, nil

		case m.ctx.View == config.PRsView && currRowData != nil && m.sidebar.IsOpen &&
			m.prView.SelectedTab() == prview.CommitsTab &&
			key.Matches(msg, keys.PRKeys.Diff):
			return m, m.openCommitDiff()

		case m.ctx.View == config.PRsView && currRowData != nil &&
			key.Matches(msg, keys.PRKeys.RequestReview):
			// `p` is universally TogglePreview, but inside PRsView with
			// a selected PR we repurpose it for "people" → request
			// review. The override is contextual: outside PRsView (or
			// without a selected row), `p` still toggles the preview.
			return m, m.openSidebarForPRInput(m.prView.SetIsRequestingReview)

		case key.Matches(msg, m.keys.TogglePreview):
			m.sidebar.IsOpen = !m.sidebar.IsOpen
			m.syncMainContentDimensions()

		case key.Matches(msg, m.keys.TogglePreviewPosition):
			if m.sidebar.IsOpen {
				if m.ctx.PreviewPosition == "right" {
					m.positionOverride = "bottom"
				} else {
					m.positionOverride = "right"
				}
				m.syncMainContentDimensions()
				m.syncProgramContext()
				cmd := m.syncSidebar()
				cmds = append(cmds, cmd)
			}

		case key.Matches(msg, m.keys.Refresh):
			if currSection != nil {
				data.ClearEnrichmentCache()
				// Soft path for PR sections: keep the visible list rendered
				// while the fetch is in flight, then atomically swap in the
				// fresh page when it returns. The blank-then-load behavior
				// upstream uses for `r` is jarring during live CI watching.
				// Filter state is preserved (no ResetFilters) — refresh
				// means "re-fetch", not "wipe my view".
				if prSection, ok := currSection.(*prssection.Model); ok {
					prSection.SoftReset()
					cmds = append(cmds, prSection.FetchNextPageSectionRows()...)
					prSection.MarkLoading() // the user asked for this one: show it working
					// Force re-fetch the sidebar's enriched payload —
					// EnrichCurrRow short-circuits when already enriched,
					// so manual `r` would otherwise leave the sidebar
					// stale while the list refreshes.
					cmds = append(cmds, m.prView.RefreshEnrichedCurrRow())
				} else {
					currSection.ResetFilters()
					currSection.ResetRows()
					m.syncSidebar()
					currSection.SetIsLoading(true)
					cmds = append(cmds, currSection.FetchNextPageSectionRows()...)
				}
			}

		case key.Matches(msg, m.keys.RefreshAll):
			data.ClearEnrichmentCache()
			newSections, fetchSectionsCmds := m.fetchAllViewSections()
			m.setCurrentViewSections(newSections)
			cmds = append(cmds, fetchSectionsCmds)

		case key.Matches(msg, m.keys.Redraw):
			// bubbletea v2's full-repaint trigger: clearScreen() marks the
			// ultraviolet screen for a full redraw, resyncing its cell model
			// with the terminal (resolves the old "no repaintMsg in v2" TODO).
			cmds = append(cmds, tea.ClearScreen)

		case key.Matches(msg, m.keys.Search):
			if currSection != nil {
				cmd = currSection.SetIsSearching(true)
				return m, cmd
			}

		case key.Matches(msg, m.keys.Help):
			m.footer.ShowAll = !m.footer.ShowAll
			m.syncMainContentDimensions()

		case key.Matches(msg, m.keys.CopyNumber):
			var cmd tea.Cmd
			if currRowData == nil || reflect.ValueOf(currRowData).IsNil() {
				cmd = m.notifyErr("Current selection isn't associated with a PR/Issue")
				return m, cmd
			}
			number := fmt.Sprint(currRowData.GetNumber())
			err := clipboard.WriteAll(number)
			if err != nil {
				cmd = m.notifyErr(fmt.Sprintf("Failed copying to clipboard %v", err))
			} else {
				cmd = m.notify(fmt.Sprintf("Copied %s to clipboard", number))
			}
			return m, cmd

		case key.Matches(msg, m.keys.CopyUrl):
			var cmd tea.Cmd
			if currRowData == nil || reflect.ValueOf(currRowData).IsNil() {
				cmd = m.notifyErr("Current selection isn't associated with a PR/Issue")
				return m, cmd
			}
			url := currRowData.GetUrl()
			err := clipboard.WriteAll(url)
			if err != nil {
				cmd = m.notifyErr(fmt.Sprintf("Failed copying to clipboard %v", err))
			} else {
				cmd = m.notify(fmt.Sprintf("Copied %s to clipboard", url))
			}
			return m, cmd

		case key.Matches(msg, m.keys.CopyTitle):
			var cmd tea.Cmd
			if currRowData == nil || reflect.ValueOf(currRowData).IsNil() {
				cmd = m.notifyErr("Current selection isn't associated with a PR/Issue")
				return m, cmd
			}
			payload := fmt.Sprintf("%s %s", titlePrefix.ReplaceAllString(currRowData.GetTitle(), ""), currRowData.GetUrl())
			err := clipboard.WriteAll(payload)
			if err != nil {
				cmd = m.notifyErr(fmt.Sprintf("Failed copying to clipboard %v", err))
			} else {
				cmd = m.notify(fmt.Sprintf("Copied %q to clipboard", payload))
			}
			return m, cmd

		case key.Matches(msg, m.keys.Quit):
			if !m.ctx.Config.ConfirmQuit {
				return m, tea.Quit
			}

			m.footer.SetShowConfirmQuit(true)

		case m.ctx.View == config.RepoView:
			switch {
			case key.Matches(msg, m.keys.OpenGithub):
				cmds = append(cmds, m.repo.(*reposection.Model).OpenGithub())

			case key.Matches(msg, keys.BranchKeys.Delete):
				if currSection != nil {
					currSection.SetPromptConfirmationAction("delete")
					cmd = currSection.SetIsPromptConfirmationShown(true)
				}
				return m, cmd

			case key.Matches(msg, keys.BranchKeys.New):
				if currSection != nil {
					currSection.SetPromptConfirmationAction("new")
					cmd = currSection.SetIsPromptConfirmationShown(true)
				}
				return m, cmd

			case key.Matches(msg, keys.BranchKeys.CreatePr):
				if currSection != nil {
					currSection.SetPromptConfirmationAction("create_pr")
					cmd = currSection.SetIsPromptConfirmationShown(true)
				}
				return m, cmd

			case key.Matches(msg, keys.BranchKeys.ViewPRs):
				cmds = append(cmds, m.switchSelectedView())
			}
		case m.ctx.View == config.PRsView:
			switch {
			case key.Matches(msg, keys.PRKeys.PrevSidebarTab),
				key.Matches(msg, keys.PRKeys.NextSidebarTab):
				var scmds []tea.Cmd
				var scmd tea.Cmd
				m.prView, scmd = m.prView.Update(msg)
				scmds = append(scmds, scmd)
				m.syncSidebar()
				scmds = append(scmds, m.fetchCommitChecks())
				return m, tea.Batch(scmds...)

			case key.Matches(msg, m.keys.OpenGithub):
				cmds = append(cmds, m.openBrowser())

			case key.Matches(msg, keys.PRKeys.Approve):
				return m, m.openSidebarForPRInput(m.prView.SetIsApproving)

			case key.Matches(msg, keys.PRKeys.Assign):
				return m, m.openSidebarForPRInput(m.prView.SetIsAssigning)

			case key.Matches(msg, keys.PRKeys.Unassign):
				return m, m.openSidebarForPRInput(m.prView.SetIsUnassigning)

			case key.Matches(msg, keys.PRKeys.Label):
				return m, m.openSidebarForPRInput(m.prView.SetIsLabeling)

			case key.Matches(msg, keys.PRKeys.Comment):
				return m, m.openSidebarForPRInput(m.prView.SetIsCommenting)

			case key.Matches(msg, keys.PRKeys.ReviewThreadReply):
				return m, m.openSidebarForPRInput(m.prView.SetIsReplyingToReview)

			case key.Matches(msg, keys.PRKeys.Close):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "close")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.Ready):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "ready")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.MarkDraft):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "markDraft")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.Reopen):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "reopen")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.Merge):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "merge")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.Update):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "update")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.ApproveWorkflows):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "approveWorkflows")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.RerunFailedChecks):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "rerunFailedChecks")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.CopilotReview):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "copilotReview")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.JenkinsRerun):
				// Silent no-op when Jenkins extension not configured.
				// Hiding from help dynamically would need per-row mutation
				// of the binding; not worth it for a fork-only feature.
				if currRowData != nil && m.ctx.Config.Defaults.Extensions.Jenkins.URL != "" {
					cmd = m.promptConfirmation(currSection, "jenkinsRerun")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.AIReview):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "aiReview")
				}
				return m, cmd

			case key.Matches(msg, keys.PRKeys.ViewIssues):
				cmds = append(cmds, m.switchSelectedView())

			case key.Matches(msg, keys.PRKeys.SummaryViewMore):
				m.prView.SetSummaryViewMore()
				m.syncSidebar()
				return m, nil

			case key.Matches(msg, keys.PRKeys.OpenFirstFailed):
				cmds = append(cmds, m.openFirstFailedCheck())
			}
		case m.ctx.View == config.IssuesView:
			switch {
			case key.Matches(msg, m.keys.OpenGithub):
				cmds = append(cmds, m.openBrowser())

			case key.Matches(msg, keys.IssueKeys.Label):
				return m, m.openSidebarForInput(m.issueSidebar.SetIsLabeling)

			case key.Matches(msg, keys.IssueKeys.Assign):
				return m, m.openSidebarForInput(m.issueSidebar.SetIsAssigning)

			case key.Matches(msg, keys.IssueKeys.Unassign):
				return m, m.openSidebarForInput(m.issueSidebar.SetIsUnassigning)

			case key.Matches(msg, keys.IssueKeys.Comment):
				return m, m.openSidebarForInput(m.issueSidebar.SetIsCommenting)

			case key.Matches(msg, keys.IssueKeys.Checkout):
				cmd, err := m.issueSidebar.Checkout()
				if err != nil {
					m.ctx.Error = err
				}
				return m, cmd

			case key.Matches(msg, keys.IssueKeys.Close):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "close")
				}
				return m, cmd

			case key.Matches(msg, keys.IssueKeys.Reopen):
				if currRowData != nil {
					cmd = m.promptConfirmation(currSection, "reopen")
				}
				return m, cmd

			case key.Matches(msg, keys.IssueKeys.ViewPRs):
				cmds = append(cmds, m.switchSelectedView())
			}
		case m.ctx.View == config.NotificationsView:
			switch {
			case key.Matches(msg, m.keys.OpenGithub):
				cmds = append(cmds, m.openBrowser())
				return m, tea.Batch(cmds...)

			// Handle Enter to (re)load notification content - check before subject handlers
			// so Enter always works, even after viewing a notification
			case key.Matches(msg, keys.NotificationKeys.View):
				cmds = append(cmds, m.loadNotificationContent())

			// Return from PR/Issue detail back to the default notification prompt
			case key.Matches(msg, keys.NotificationKeys.BackToNotification):
				return m, m.backToNotification()

			// PR keybindings when viewing a PR notification
			case m.notificationView.GetSubjectPR() != nil:
				// Check for PR actions first (before updating prView)
				if !m.prView.IsTextInputBoxFocused() {
					action := prview.MsgToAction(msg)
					if action != nil {
						switch action.Type {
						case prview.PRActionApprove:
							return m, m.openSidebarForPRInput(m.prView.SetIsApproving)

						case prview.PRActionAssign:
							return m, m.openSidebarForPRInput(m.prView.SetIsAssigning)

						case prview.PRActionUnassign:
							return m, m.openSidebarForPRInput(m.prView.SetIsUnassigning)

						case prview.PRActionLabel:
							return m, m.openSidebarForPRInput(m.prView.SetIsLabeling)

						case prview.PRActionComment:
							return m, m.openSidebarForPRInput(m.prView.SetIsCommenting)

						case prview.PRActionReviewThreadReply:
							return m, m.openSidebarForPRInput(m.prView.SetIsReplyingToReview)

						case prview.PRActionRequestReview:
							return m, m.openSidebarForPRInput(m.prView.SetIsRequestingReview)

						case prview.PRActionDiff:
							if pr := m.notificationView.GetSubjectPR(); pr != nil {
								if common.HasPatchViewer() {
									cmd = common.ViewPRPatch(pr.GetNumber(), pr.GetRepoNameWithOwner())
								} else {
									cmd = common.DiffPR(pr.GetNumber(), pr.GetRepoNameWithOwner(),
										m.ctx.Config.GetFullScreenDiffPagerEnv())
								}
							}
							return m, cmd

						case prview.PRActionCheckout:
							if pr := m.notificationView.GetSubjectPR(); pr != nil {
								cmd, _ = notificationssection.CheckoutPR(
									m.ctx, pr.GetNumber(), pr.GetRepoNameWithOwner())
							}
							return m, cmd

						case prview.PRActionClose:
							cmd = m.promptConfirmationForNotificationPR("close")
							return m, cmd

						case prview.PRActionReady:
							cmd = m.promptConfirmationForNotificationPR("ready")
							return m, cmd

						case prview.PRActionMarkDraft:
							cmd = m.promptConfirmationForNotificationPR("markDraft")
							return m, cmd

						case prview.PRActionReopen:
							cmd = m.promptConfirmationForNotificationPR("reopen")
							return m, cmd

						case prview.PRActionMerge:
							cmd = m.promptConfirmationForNotificationPR("merge")
							return m, cmd

						case prview.PRActionUpdate:
							cmd = m.promptConfirmationForNotificationPR("update")
							return m, cmd

						case prview.PRActionApproveWorkflows:
							cmd = m.promptConfirmationForNotificationPR("approveWorkflows")
							return m, cmd

						case prview.PRActionSummaryViewMore:
							m.prView.SetSummaryViewMore()
							m.syncSidebar()
							return m, nil
						}
					}
				}

				// Handle 's' key to switch views
				if key.Matches(msg, keys.PRKeys.ViewIssues) {
					cmds = append(cmds, m.switchSelectedView())
				}

				// No action matched - update prView for navigation (tab switching, scrolling)
				var prCmd tea.Cmd
				m.prView, prCmd = m.prView.Update(msg)
				m.syncSidebar()
				cmds = append(cmds, prCmd)

			// Issue keybindings when viewing an Issue notification
			case m.notificationView.GetSubjectIssue() != nil:
				var issueCmd tea.Cmd
				var action *issueview.IssueAction
				m.issueSidebar, issueCmd, action = m.issueSidebar.Update(msg)

				if action != nil {
					switch action.Type {
					case issueview.IssueActionLabel:
						return m, m.openSidebarForInput(m.issueSidebar.SetIsLabeling)

					case issueview.IssueActionAssign:
						return m, m.openSidebarForInput(m.issueSidebar.SetIsAssigning)

					case issueview.IssueActionUnassign:
						return m, m.openSidebarForInput(m.issueSidebar.SetIsUnassigning)

					case issueview.IssueActionComment:
						return m, m.openSidebarForInput(m.issueSidebar.SetIsCommenting)

					case issueview.IssueActionCheckout:
						cmd, err := m.issueSidebar.Checkout()
						if err != nil {
							m.ctx.Error = err
						}
						return m, cmd

					case issueview.IssueActionClose:
						cmd = m.promptConfirmationForNotificationIssue("close")
						return m, cmd

					case issueview.IssueActionReopen:
						cmd = m.promptConfirmationForNotificationIssue("reopen")
						return m, cmd
					}
				}

				// Handle 's' key to switch views
				if key.Matches(msg, keys.IssueKeys.ViewPRs) {
					cmds = append(cmds, m.switchSelectedView())
				}

				// Sync sidebar and return issueCmd for navigation
				m.syncSidebar()
				cmds = append(cmds, issueCmd)

			case key.Matches(msg, keys.NotificationKeys.MarkAsDone):
				cmds = append(
					cmds,
					m.updateSection(currSection.GetId(), currSection.GetType(), msg),
				)

			case key.Matches(msg, keys.NotificationKeys.MarkAllAsDone):
				cmd = m.promptConfirmation(currSection, "done_all")
				return m, cmd

			case key.Matches(msg, keys.NotificationKeys.Open):
				cmd = m.updateSection(currSection.GetId(), currSection.GetType(), msg)
				return m, cmd

			case key.Matches(msg, keys.NotificationKeys.SortByRepo):
				cmd = m.updateSection(currSection.GetId(), currSection.GetType(), msg)
				return m, cmd

			case key.Matches(msg, keys.PRKeys.ViewIssues):
				cmds = append(cmds, m.switchSelectedView())
			}
		}

	case initMsg:
		m.ctx.Config = &msg.Config
		m.ctx.RepoUrl = msg.RepoUrl
		m.ctx.Theme = theme.ParseTheme(m.ctx.Config)
		m.ctx.Styles = context.InitStyles(m.ctx.Theme)
		m.taskSpinner.Style = lipgloss.NewStyle().
			Background(m.ctx.Theme.SelectedBackground)

		m.ctx.View = m.ctx.Config.Defaults.View
		m.currSectionId = m.getCurrentViewDefaultSection()
		m.sidebar.IsOpen = msg.Config.Defaults.Preview.Open
		m.syncMainContentDimensions()

		// Before the first fetch, so every GitHub call goes through the
		// shared cache when it is enabled.
		sharedCmd := m.setupSharedCache()

		newSections, fetchSectionsCmds := m.fetchAllViewSections()
		m.setCurrentViewSections(newSections)
		m.tabs.SetCurrSectionId(1)
		m.ctx.Unread.Load()
		cmds = append(cmds, fetchSectionsCmds, m.tabs.Init(), fetchUser,
			m.doRefreshAtInterval(), m.doUpdateFooterAtInterval(),
			m.doReloadUnreadAtInterval(), sharedCmd)

	case intervalRefresh:
		// Soft tick: trigger a fetch on the EXISTING sections rather than
		// rebuilding from ctx.Config.PRSections. Rebuilding is what wipes
		// in-session edits like a search override — those live on the
		// section's mutable filter state, not in config, and a fresh
		// section from config knows nothing about them. Iterating the
		// live sections preserves search, filters, and cursor position.
		// Force-refresh the selected PR's enriched payload too —
		// EnrichCurrRow no-ops once IsEnriched=true (so checks would go
		// stale), but RefreshEnrichedCurrRow re-fetches unconditionally
		// and swaps in place without a "Loading..." flash.
		//
		// Skip the actual fetches when this instance isn't the one
		// that should be polling — otherwise N gh-dash instances
		// would multiply the shared GitHub GraphQL rate limit by N.
		// Under kitty, ShouldPoll decides from on-screen visibility:
		// a pane that's visible (active tab, not stacked behind
		// another) refreshes even when it isn't the focused split,
		// while panes in background tabs stay quiet. On non-kitty
		// terminals it falls back to the PID-claim slot. Either way
		// the timer keeps running, so we resume the moment this pane
		// becomes visible (or reclaims the slot) on a later tick.
		//
		// With the shared cache in charge of the view there is nothing to
		// gate: every instance re-reads only what it displays, from the
		// daemon, and the daemon polls GitHub once for all of them.
		if m.sharedDrivesView() {
			cmds = append(cmds, m.refreshDisplayed()...)
			cmds = append(cmds, m.doRefreshAtInterval())
			break
		}
		if !pollgate.ShouldPoll() {
			cmds = append(cmds, m.doRefreshAtInterval())
			break
		}
		cmds = append(cmds, m.softRefreshExistingSections()...)
		cmds = append(cmds, m.prView.RefreshEnrichedCurrRow(), m.doRefreshAtInterval())

	case sharedUpdateMsg:
		// The daemon refreshed something this instance displays; pick it up
		// from the daemon's copy, which costs no GitHub request.
		cmds = append(cmds, waitForSharedUpdate())
		if m.sharedDrivesView() {
			cmds = append(cmds, m.refreshDisplayed()...)
		}

	case userFetchedMsg:
		m.ctx.User = msg.user

	case constants.TaskFinishedMsg:
		task, ok := m.tasks[msg.TaskId]
		if ok {
			log.Info("Task finished", "id", task.Id)
			if msg.Err != nil {
				log.Error("Task finished with error", "id", task.Id, "err", msg.Err)
				task.State = context.TaskError
				task.Error = msg.Err
			} else {
				task.State = context.TaskFinished
			}
			now := time.Now()
			task.FinishedTime = &now
			m.tasks[msg.TaskId] = task
			clearAfter := taskClearDelay
			if msg.Err != nil {
				clearAfter = taskErrorClearDelay
			}
			clear := tea.Tick(clearAfter, func(t time.Time) tea.Msg {
				return constants.ClearTaskMsg{TaskId: msg.TaskId}
			})
			cmds = append(cmds, clear)

			scmd := m.updateSection(msg.SectionId, msg.SectionType, msg.Msg)
			cmds = append(cmds, scmd)

			// Stack membership rides along with the PR list: refresh it for
			// the repos just listed, and right after a merge, which changes
			// the stack.
			switch inner := msg.Msg.(type) {
			case prssection.SectionPullRequestsFetchedMsg:
				cmds = append(cmds, m.fetchStacks(repoNames(inner.Prs))...)
				cmds = append(cmds, m.fetchChecksVerdicts(msg.SectionId))
			case tasks.UpdatePRMsg:
				// A write makes every shared copy of the PR stale.
				data.InvalidateSharedCache()
				if inner.Repo != "" {
					m.ctx.Stacks.Invalidate(inner.Repo)
					cmds = append(cmds, m.fetchStacks([]string{inner.Repo})...)
				}
			}

			// When the *current* section's row data updates (initial
			// load or refetch), the cursor's underlying PR may now be a
			// different PR than what was last viewed. Trigger
			// onViewedRowChanged so EnrichCurrRow fires and the prview
			// gets fresh enriched data. Without this, initial enrichment
			// only fires on the next auto-refresh tick — adding seconds
			// (or minutes, depending on interval) to the perceived
			// load time before the Activity/Checks tabs populate.
			if msg.SectionId == m.currSectionId {
				newKey := m.viewedRowKey()
				if newKey != m.lastViewedRowKey {
					m.lastViewedRowKey = newKey
					cmds = append(cmds, m.onViewedRowChanged())
				} else {
					cmds = append(cmds, m.syncSidebar())
				}
			} else {
				cmds = append(cmds, m.syncSidebar())
			}
		}

	case tasks.OptimisticThreadResolveMsg:
		// Flip the focused thread's resolved state in the sidebar
		// immediately on confirm, then re-render. The GraphQL mutation
		// runs in parallel; the next enriched refetch reconciles.
		m.prView.SetThreadResolvedOptimistic(msg.ThreadId, msg.Resolved)
		cmds = append(cmds, m.syncSidebar())

	case prview.EnrichedPrMsg:
		if msg.Err == nil {
			m.prView.SetEnrichedPR(msg.Data)
			if m.focusUrl != "" && m.prView.FocusActivityUrl(m.focusUrl) {
				m.focusUrl = ""
			}
			m.prs[msg.Id].(*prssection.Model).EnrichPR(msg.Data)
			m.recordChecksVerdict(msg.Id, msg.Data)
			syncCmd := m.syncSidebar()
			cmds = append(cmds, syncCmd)
		} else {
			log.Error("failed enriching pr", "err", msg.Err)
		}

	case listChecksMsg:
		m.onListChecks(msg)

	case commitChecksMsg:
		if m.onCommitChecks(msg) {
			cmds = append(cmds, m.syncSidebar())
		}

	case prview.CopilotWorkMsg:
		if msg.Err == nil {
			m.prView.SetCopilotWork(msg.Url, msg.Work)
			cmds = append(cmds, m.syncSidebar())
		} else {
			log.Error("failed fetching copilot work", "err", msg.Err)
		}

	case prview.ImageReadyMsg:
		if msg.Err != nil {
			cmds = append(cmds, m.notifyErr(fmt.Sprintf("Image fetch failed: %v", msg.Err)))
			break
		}
		proc, err := prview.ViewImageProcess(msg.Path)
		if err != nil {
			os.Remove(msg.Path)
			cmds = append(cmds, m.notifyErr(fmt.Sprintf("Viewer failed: %v", err)))
			break
		}
		path := msg.Path
		cmds = append(cmds, tea.ExecProcess(proc, func(err error) tea.Msg {
			os.Remove(path)
			if err != nil {
				log.Error("image viewer failed", "err", err)
			}
			return imageViewerClosedMsg{}
		}))

	case imageViewerClosedMsg:
		// kitten icat places the image via the Kitty graphics protocol,
		// which lives outside the text-cell grid — a normal repaint (and
		// even ClearScreen) leaves it on screen. Delete all image
		// placements, then force a full repaint of the cells icat disturbed.
		cmds = append(cmds,
			tea.Raw("\x1b_Ga=d,d=A\x1b\\"),
			tea.ClearScreen,
		)

	case notificationPRFetchedMsg:
		if msg.Err == nil {
			// Convert enriched PR to prrow.Data for display
			prData := msg.PR.ToPullRequestData()
			m.notificationView.SetSubjectPR(&prrow.Data{
				Primary:    &prData,
				Enriched:   msg.PR,
				IsEnriched: true,
			}, msg.NotificationId)
			keys.SetNotificationSubject(keys.NotificationSubjectPR)
			// Update sidebar with PR view
			width := m.sidebar.GetSidebarContentWidth()
			m.prView.SetSectionId(0)
			m.prView.SetRow(m.notificationView.GetSubjectPR())
			m.prView.SetWidth(width)
			m.prView.SetEnrichedPR(msg.PR)
			// Switch to Activity tab and scroll to bottom if there's a latest comment
			// (indicates there's new activity to show)
			if msg.LatestCommentUrl != "" {
				m.prView.GoToActivityTab()
				m.prView.SetViewportHeight(m.sidebar.ViewportHeight())
				m.prView.SyncActivity()
				m.sidebar.SetContent(m.prView.View())
				m.sidebar.ScrollToBottom()
			} else {
				// For notifications without comments (new PRs, state changes, etc.)
				// show the Overview tab without scrolling
				m.prView.GoToFirstTab()
				m.prView.SetViewportHeight(m.sidebar.ViewportHeight())
				m.prView.SyncActivity()
				m.sidebar.SetContent(m.prView.View())
			}
			m.markNotificationAsRead(msg.NotificationId)
		} else {
			log.Error("failed fetching notification PR", "err", msg.Err)
		}

	case notificationIssueFetchedMsg:
		if msg.Err == nil {
			m.notificationView.SetSubjectIssue(&msg.Issue, msg.NotificationId)
			keys.SetNotificationSubject(keys.NotificationSubjectIssue)
			// Update sidebar with Issue view
			width := m.sidebar.GetSidebarContentWidth()
			m.issueSidebar.SetSectionId(0)
			m.issueSidebar.SetRow(m.notificationView.GetSubjectIssue())
			m.issueSidebar.SetWidth(width)
			m.sidebar.SetContent(m.issueSidebar.View())
			// Scroll to bottom if there's a latest comment (indicates new activity)
			if msg.LatestCommentUrl != "" {
				m.sidebar.ScrollToBottom()
			}
			m.markNotificationAsRead(msg.NotificationId)
		} else {
			log.Error("failed fetching notification Issue", "err", msg.Err)
		}

	case notificationssection.UpdateNotificationReadStateMsg:
		m.updateNotificationSections(msg)

	case notificationssection.UpdateNotificationCommentsMsg:
		cmds = append(cmds, m.updateNotificationSections(msg))

	case spinner.TickMsg:
		if len(m.tasks) > 0 {
			// Keep the spinner ticking so the running-task toast animates
			// and lifecycle timers fire; the toast itself is rendered as an
			// overlay layer in View(), not in the footer.
			taskSpinner, internalTickCmd := m.taskSpinner.Update(msg)
			m.taskSpinner = taskSpinner
			cmd = internalTickCmd
		}

	case constants.ClearTaskMsg:
		delete(m.tasks, msg.TaskId)

	case section.SectionMsg:
		cmd = m.updateRelevantSection(msg)

		log.Info("SectionMsg", "msgId", msg.Id, "currSectionId", m.currSectionId, "match", msg.Id == m.currSectionId)
		if msg.Id == m.currSectionId {
			// Distinguish "cursor moved" from "data refreshed under the
			// stationary cursor". The former should reset sidebar tab +
			// scroll (a different PR is being viewed); the latter must
			// NOT, otherwise every auto-refresh tick yanks the user back
			// to the Overview tab and scroll-top.
			newKey := m.viewedRowKey()
			log.Info("SectionMsg current section", "newKey", newKey, "lastViewedRowKey", m.lastViewedRowKey, "willTriggerEnrich", newKey != m.lastViewedRowKey)
			if newKey != m.lastViewedRowKey {
				m.lastViewedRowKey = newKey
				cmds = append(cmds, m.onViewedRowChanged())
			} else {
				cmds = append(cmds, m.syncSidebar())
			}
		}

	case execProcessFinishedMsg:
		if currSection != nil {
			cmds = append(cmds, currSection.FetchNextPageSectionRows()...)
		}

	case tea.FocusMsg:
		// Window regained focus — claim the system-wide poll slot
		// (stealing from any other gh-dash instance) and fire a fresh
		// fetch immediately so the user sees current data instead of
		// waiting for the next tick interval.
		if err := pollgate.Claim(); err != nil {
			log.Warn("pollgate claim failed", "err", err)
		}
		if currSection != nil {
			cmds = append(cmds, currSection.FetchNextPageSectionRows()...)
		}
		cmds = append(cmds, m.prView.RefreshEnrichedCurrRow())

	case tea.BlurMsg:
		// Window lost focus — intentionally a no-op. The poll gate is
		// no longer tied to terminal focus: we keep polling while we
		// hold the claim (the user may be viewing a browser or another
		// window in the same kitty tab and still want updates). Only
		// another gh-dash instance claiming the slot via its own
		// FocusMsg will silence this one.

	case tea.MouseWheelMsg:
		if m.handleSidebarWheel(msg) {
			return m, nil
		}

	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		if zone.Get("donate").InBounds(msg) {
			log.Info("Donate clicked", "msg", msg)
			openCmd := func() tea.Msg {
				// Discard stdio — see openBrowser in tasks.go: handing the
				// launcher the live alt-screen (os.Stdout) lets it print
				// out-of-band and ghost the TUI.
				b := browser.New("", io.Discard, io.Discard)
				err := b.Browse("https://github.com/sponsors/dlvhdr")
				if err != nil {
					return constants.ErrMsg{Err: err}
				}
				return nil
			}
			cmds = append(cmds, openCmd)
		}

	case tea.WindowSizeMsg:
		m.onWindowSizeChanged(msg)

	case tea.BackgroundColorMsg:
		markdown.InitializeMarkdownStyle(msg.IsDark())

	case updateFooterMsg:
		cmds = append(cmds, cmd, m.doUpdateFooterAtInterval())

	case stacksFetchedMsg:
		if msg.err != nil {
			log.Debug("failed fetching stacks", "repo", msg.repo, "err", msg.err)
		}
		if m.ctx.Stacks.Done(msg.repo, msg.stacks, msg.err) {
			m.refreshPRRows()
			cmds = append(cmds, m.syncSidebar())
		}

	case reloadUnreadMsg:
		// The daemon appends to the store out of process, so poll it. Only
		// re-render the lists when a count actually changed.
		if m.ctx.Unread.Load() {
			m.refreshPRRows()
		}
		cmds = append(cmds, m.doReloadUnreadAtInterval())

	case constants.ErrMsg:
		m.ctx.Error = msg.Err
	}

	m.ctx.LiveUpdates = m.sharedDrivesView()
	m.syncProgramContext()

	var bsCmd tea.Cmd
	m.branchSidebar, bsCmd = m.branchSidebar.Update(msg)
	cmds = append(cmds, bsCmd)

	m.sidebar, sidebarCmd = m.sidebar.Update(msg)

	if m.prView.IsTextInputBoxFocused() {
		m.prView, prViewCmd = m.prView.Update(msg)
		m.syncSidebar()
	}

	if m.issueSidebar.IsTextInputBoxFocused() {
		m.issueSidebar, issueSidebarCmd, _ = m.issueSidebar.Update(msg)
		m.syncSidebar()
	}

	if currSection != nil {
		// The confirmation prompt is now rendered as a centered modal
		// overlay (see renderModalOverlay); the footer only carries the
		// pager. Blank the pager while a prompt is focused so the bar
		// stays quiet behind the dialog.
		if currSection.IsPromptConfirmationFocused() {
			m.footer.SetLeftSection("")
		} else {
			m.footer.SetLeftSection(currSection.GetPagerContent())
		}
	}

	tm, tabsCmd := m.tabs.Update(msg)
	m.tabs = tm

	sectionCmd := m.updateCurrentSection(msg)
	cmds = append(
		cmds,
		cmd,
		tabsCmd,
		sidebarCmd,
		footerCmd,
		sectionCmd,
		prViewCmd,
		issueSidebarCmd,
		m.fetchCommitChecks(),
	)

	return m, tea.Batch(cmds...)
}

func (m Model) View() tea.View {
	var v tea.View
	v.AltScreen = true
	v.ReportFocus = true
	v.MouseMode = tea.MouseModeCellMotion

	if m.ctx.Config == nil {
		v.Content = lipgloss.Place(
			m.ctx.ScreenWidth,
			m.ctx.ScreenHeight,
			lipgloss.Center,
			lipgloss.Center,
			"Reading config...",
		)
		return v
	}

	s := strings.Builder{}
	if m.ctx.View != config.RepoView {
		s.WriteString(m.tabs.View())
	}
	s.WriteString("\n")
	content := "No sections defined"
	currSection := m.getCurrSection()
	if m.detailFullscreen {
		// Section list hidden — sidebar (with prView content) consumes
		// the entire content area. Tabs and footer remain visible.
		content = m.sidebar.View()
	} else if currSection != nil {
		if m.ctx.PreviewPosition == "bottom" && m.sidebar.IsOpen {
			content = lipgloss.JoinVertical(
				lipgloss.Left,
				m.getCurrSection().View(),
				m.sidebar.View(),
			)
		} else {
			content = lipgloss.JoinHorizontal(
				lipgloss.Top,
				m.getCurrSection().View(),
				m.sidebar.View(),
			)
		}
	}
	s.WriteString(content)
	s.WriteString("\n")
	if m.ctx.Error != nil {
		s.WriteString(
			m.ctx.Styles.Common.ErrorStyle.
				Width(m.ctx.ScreenWidth).
				Render(fmt.Sprintf("%s %s",
					m.ctx.Styles.Common.FailureGlyph,
					lipgloss.NewStyle().
						Foreground(m.ctx.Theme.ErrorText).
						Render(m.ctx.Error.Error()),
				)),
		)
	} else {
		s.WriteString(m.footer.View())
	}

	// Opaque full-screen backing layer painted under everything. The
	// frame-diff renderer only clears cells it repaints; when a frame is
	// shorter/narrower than the previous one (content height varies during
	// navigation), stale cells survive — the ghost tab/separator rows and
	// duplicated footer. A ScreenWidth×ScreenHeight base guarantees every
	// cell is written each frame, flicker-free (unlike per-key ClearScreen).
	base := lipgloss.NewStyle().
		Width(m.ctx.ScreenWidth).
		Height(m.ctx.ScreenHeight).
		Render("")
	// Clamp the content layer to the screen box. The base above pads a
	// frame that renders short; MaxWidth/MaxHeight truncates one that
	// renders tall or wide. Together the composite is *always* exactly
	// ScreenWidth×ScreenHeight, so an over-sized frame can never scroll
	// the alt-screen — the scroll is what desyncs tea's cell model and
	// strands the prior frame as a ghost. This is the structural guard
	// that lets the per-key ClearScreen band-aids go.
	body := lipgloss.NewStyle().
		MaxWidth(m.ctx.ScreenWidth).
		MaxHeight(m.ctx.ScreenHeight).
		Render(zone.Scan(s.String()))
	layers := []*lipgloss.Layer{
		lipgloss.NewLayer(base),
		lipgloss.NewLayer(body),
	}

	// Completions popup X anchor: left edge of the preview pane in split
	// mode (right of the list), small inset from the screen edge in
	// fullscreen (no list to anchor against).
	overlayX := m.ctx.MainContentWidth + 4
	if m.detailFullscreen {
		overlayX = 4
	}

	prCmp := m.prView.ViewCompletions()
	if prCmp != "" {
		y := m.ctx.ScreenHeight - common.FooterHeight - m.prView.InputBoxLineFromBottom() - common.InputBoxHeight - 4
		layers = append(layers, lipgloss.NewLayer(prCmp).X(overlayX).Y(y))
	}

	issueCmp := m.issueSidebar.ViewCompletions()
	if issueCmp != "" {
		y := m.ctx.ScreenHeight - common.FooterHeight - m.issueSidebar.InputBoxLineFromButton() - common.InputBoxHeight - 4
		layers = append(layers, lipgloss.NewLayer(issueCmp).X(overlayX).Y(y))
	}

	// Transient status toast: floats above the footer, right-aligned. As
	// its own layer it sizes to its content and wraps, so long messages
	// (URLs, error text) are never clipped by the footer's fixed chrome.
	if toast := m.renderToastOverlay(); toast != "" {
		x := max(0, m.ctx.ScreenWidth-lipgloss.Width(toast)-2)
		y := max(0, m.ctx.ScreenHeight-lipgloss.Height(toast)-common.FooterHeight-1)
		layers = append(layers, lipgloss.NewLayer(toast).X(x).Y(y))
	}

	// Confirmation modal: centered, on top of everything (added last).
	if modal := m.renderModalOverlay(); modal != "" {
		x := max(0, (m.ctx.ScreenWidth-lipgloss.Width(modal))/2)
		y := max(0, (m.ctx.ScreenHeight-lipgloss.Height(modal))/2)
		layers = append(layers, lipgloss.NewLayer(modal).X(x).Y(y))
	}

	comp := lipgloss.NewCompositor(layers...)
	v.SetContent(comp.Render())

	return v
}

type initMsg struct {
	Config  config.Config
	RepoUrl string
}

// imageViewerClosedMsg is emitted after the external image viewer (kitten
// icat) exits, so Update can wipe any leftover Kitty graphics and repaint.
type imageViewerClosedMsg struct{}

// Message types for notification subject fetching
type notificationPRFetchedMsg struct {
	NotificationId   string
	PR               data.EnrichedPullRequestData
	LatestCommentUrl string
	Err              error
}

type notificationIssueFetchedMsg struct {
	NotificationId   string
	Issue            data.IssueData
	LatestCommentUrl string
	Err              error
}

func (m *Model) setCurrSectionId(newSectionId int) {
	m.currSectionId = newSectionId
	m.tabs.SetCurrSectionId(newSectionId)
}

func (m *Model) updateNotificationSections(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for i := range m.notifications {
		if m.notifications[i] != nil {
			var cmd tea.Cmd
			m.notifications[i], cmd = m.notifications[i].Update(msg)
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) markNotificationAsRead(notificationId string) {
	readStateMsg := notificationssection.UpdateNotificationReadStateMsg{
		Id:     notificationId,
		Unread: false,
	}
	m.updateNotificationSections(readStateMsg)
}

// viewedRowKey returns a stable identifier for the row currently shown
// in the sidebar — section ID combined with the row's PR number. Used to
// detect cursor movement across SectionMsg events (which fire on every
// fetch completion, including auto-refresh ticks). Empty string when no
// row is selected.
func (m *Model) viewedRowKey() string {
	row := m.getCurrRowData()
	if row == nil || reflect.ValueOf(row).IsNil() {
		return ""
	}
	return fmt.Sprintf("%d:%d", m.currSectionId, row.GetNumber())
}

func (m *Model) onViewedRowChanged() tea.Cmd {
	m.lastViewedRowKey = m.viewedRowKey()
	m.prView.SetSummaryViewLess()
	m.prView.GoToFirstTab()
	sidebarCmd := m.syncSidebar()
	enrichCmd := m.prView.EnrichCurrRow()
	if m.sharedDrivesView() {
		// Moving to a PR is a navigation: its detail may be older than the
		// refresh interval even when it was loaded before. The daemon
		// answers from its copy when that is fresh.
		enrichCmd = m.prView.RefreshEnrichedCurrRow()
	}
	m.sidebar.ScrollToTop()
	m.notificationView.ResetSubject()
	keys.SetNotificationSubject(keys.NotificationSubjectNone)
	return tea.Batch(sidebarCmd, enrichCmd)
}

func (m *Model) onWindowSizeChanged(msg tea.WindowSizeMsg) {
	log.Info("window size changed", "width", msg.Width, "height", msg.Height)
	m.footer.SetWidth(msg.Width)
	m.ctx.ScreenWidth = msg.Width
	m.ctx.ScreenHeight = msg.Height
	if m.ctx.Config != nil {
		if m.ctx.Config.Defaults.Preview.Position == "auto" ||
			m.ctx.Config.Defaults.Preview.Position == "" {
			m.positionOverride = ""
		}
		m.syncMainContentDimensions()
		m.syncSidebar()
	}
}

func (m *Model) syncProgramContext() {
	for _, section := range m.getCurrentViewSections() {
		section.UpdateProgramContext(m.ctx)
	}
	m.tabs.UpdateProgramContext(m.ctx)
	m.footer.UpdateProgramContext(m.ctx)
	m.sidebar.UpdateProgramContext(m.ctx)
	m.prView.UpdateProgramContext(m.ctx)
	m.issueSidebar.UpdateProgramContext(m.ctx)
	m.branchSidebar.UpdateProgramContext(m.ctx)
	m.notificationView.UpdateProgramContext(m.ctx)
}

func (m *Model) updateSection(id int, sType string, msg tea.Msg) (cmd tea.Cmd) {
	var updatedSection section.Section
	switch sType {
	case reposection.SectionType:
		m.repo, cmd = m.repo.Update(msg)

	case notificationssection.SectionType:
		if id < len(m.notifications) && m.notifications[id] != nil {
			m.notifications[id], cmd = m.notifications[id].Update(msg)
		}

	case prssection.SectionType:
		updatedSection, cmd = m.prs[id].Update(msg)
		m.prs[id] = updatedSection
	case issuessection.SectionType:
		updatedSection, cmd = m.issues[id].Update(msg)
		m.issues[id] = updatedSection
	}

	// NOTE: this used to unconditionally fire onViewedRowChanged when a
	// SectionPullRequestsFetchedMsg arrived for the current section,
	// which yanked the sidebar back to the Overview tab on every fetch
	// — including silent auto-refresh ticks. The decision now lives in
	// the SectionMsg branch in Update, which compares viewedRowKey and
	// only resets the sidebar when the cursor actually moved.

	return cmd
}

func (m *Model) updateRelevantSection(msg section.SectionMsg) (cmd tea.Cmd) {
	return m.updateSection(msg.Id, msg.Type, msg)
}

func (m *Model) updateCurrentSection(msg tea.Msg) (cmd tea.Cmd) {
	section := m.getCurrSection()
	if section == nil {
		return nil
	}
	return m.updateSection(section.GetId(), section.GetType(), msg)
}

const minTableWidthForRightPreview = 80

func (m *Model) resolvePreviewPosition() string {
	pos := m.ctx.Config.Defaults.Preview.Position
	if pos == "" {
		pos = "auto"
	}

	if m.positionOverride != "" {
		return m.positionOverride
	}

	if pos == "right" || pos == "bottom" {
		return pos
	}

	// auto: check if right mode would leave enough room for the main content
	w := m.ctx.Config.Defaults.Preview.Width
	if w > 0 && w < 1 {
		w *= float64(m.ctx.ScreenWidth)
	}
	previewWidth := min(int(w), m.ctx.ScreenWidth)
	tableWidth := m.ctx.ScreenWidth - previewWidth
	if tableWidth < minTableWidthForRightPreview {
		return "bottom"
	}
	return "right"
}

func (m *Model) getBaseContentHeight() int {
	if m.footer.ShowAll {
		// Measure actual footer height — the ExpandedHelpHeight constant
		// doesn't account for custom keybindings or view-specific bindings.
		footerHeight := lipgloss.Height(m.footer.View())
		return m.ctx.ScreenHeight - common.TabsHeight - footerHeight
	}
	return m.ctx.ScreenHeight - common.TabsHeight - common.FooterHeight
}

func (m *Model) syncMainContentDimensions() {
	m.ctx.PreviewPosition = m.resolvePreviewPosition()

	if m.detailFullscreen {
		// Preview occupies the entire content area; the section list is
		// hidden. Keep MainContentWidth populated so overlay positioning
		// (input completions, prompts) and any preview-internal layout
		// that reads it still get sane numbers.
		m.ctx.SidebarOpen = true
		m.ctx.DynamicPreviewWidth = m.ctx.ScreenWidth
		m.ctx.DynamicPreviewHeight = m.getBaseContentHeight()
		m.ctx.MainContentWidth = m.ctx.ScreenWidth
		m.ctx.MainContentHeight = m.getBaseContentHeight()
		return
	}

	if !m.sidebar.IsOpen {
		m.ctx.MainContentWidth = m.ctx.ScreenWidth
		m.ctx.MainContentHeight = m.getBaseContentHeight()
		m.ctx.DynamicPreviewWidth = 0
		m.ctx.DynamicPreviewHeight = 0
		m.ctx.SidebarOpen = false
		return
	}

	m.ctx.SidebarOpen = true

	if m.ctx.PreviewPosition == "bottom" {
		m.ctx.MainContentWidth = m.ctx.ScreenWidth

		// Subtract border height: lipgloss Height() sets content height,
		// and BorderTop adds an extra row outside of that.
		availableHeight := m.getBaseContentHeight() - m.ctx.Styles.Sidebar.BorderWidth
		h := m.ctx.Config.Defaults.Preview.Height
		if h > 0 && h < 1 {
			h *= float64(availableHeight)
		}
		m.ctx.DynamicPreviewHeight = min(int(h), availableHeight)
		m.ctx.MainContentHeight = availableHeight - m.ctx.DynamicPreviewHeight
		m.ctx.DynamicPreviewWidth = m.ctx.ScreenWidth
	} else {
		m.ctx.MainContentHeight = m.getBaseContentHeight()

		w := m.ctx.Config.Defaults.Preview.Width
		if w > 0 && w < 1 {
			w *= float64(m.ctx.ScreenWidth)
		}
		m.ctx.DynamicPreviewWidth = min(int(w), m.ctx.ScreenWidth)
		m.ctx.MainContentWidth = m.ctx.ScreenWidth - m.ctx.DynamicPreviewWidth
		m.ctx.DynamicPreviewHeight = 0
	}
}

func (m *Model) openSidebarForPRInput(setFunc func(bool) tea.Cmd) tea.Cmd {
	m.prView.GoToFirstTab()
	return m.openSidebarForInput(setFunc)
}

func (m *Model) openSidebarForInput(setFunc func(bool) tea.Cmd) tea.Cmd {
	m.sidebar.IsOpen = true
	cmd := setFunc(true)
	m.syncMainContentDimensions()
	m.syncSidebar()
	m.sidebar.ScrollToBottom()
	return cmd
}

// openSidebarForReply opens the review-thread reply input WITHOUT
// switching to the Overview tab. The inline editor renders at the bottom
// of the selected thread's detail pane; SyncActivity pins the detail to
// its bottom while in reply mode, so the input is always visible. The
// extra ScrollDetailToBottom is belt-and-suspenders for the first render.
func (m *Model) openSidebarForReply(setFunc func(bool) tea.Cmd) tea.Cmd {
	m.sidebar.IsOpen = true
	cmd := setFunc(true)
	m.syncMainContentDimensions()
	m.syncSidebar()
	m.prView.ScrollDetailToBottom()
	return cmd
}

func (m *Model) backToNotification() tea.Cmd {
	if m.notificationView.GetSubjectPR() == nil && m.notificationView.GetSubjectIssue() == nil {
		return nil
	}

	m.notificationView.ClearSubject()
	keys.SetNotificationSubject(keys.NotificationSubjectNone)
	m.sidebar.ScrollToTop()
	return m.syncSidebar()
}

func (m *Model) promptConfirmation(currSection section.Section, action string) tea.Cmd {
	if currSection != nil {
		currSection.SetPromptConfirmationAction(action)
		return currSection.SetIsPromptConfirmationShown(true)
	}
	return nil
}

// moveCommitCursor moves the Commits tab selection and keeps the selected row in view.
func (m *Model) moveCommitCursor(delta int) {
	m.prView.MoveCommitCursor(delta)
	m.syncSidebar()
	line := m.prView.CommitCursorLine()
	top, height := m.sidebar.YOffset(), m.sidebar.ViewportHeight()
	switch {
	case line < top:
		m.sidebar.ScrollToLine(line)
	case line+prview.CommitRowLines > top+height:
		m.sidebar.ScrollToLine(line + prview.CommitRowLines - height)
	}
}

// openCommitDiff opens the selected commit of the viewed PR in diff-tui.
func (m *Model) openCommitDiff() tea.Cmd {
	row := m.getCurrRowData()
	oid, ok := m.prView.SelectedCommitOid()
	if row == nil || !ok {
		return nil
	}
	if !common.HasPatchViewer() {
		return m.notifyErr("diff-tui not found on PATH")
	}
	return common.ViewCommitPatch(row.GetRepoNameWithOwner(), oid)
}

const sidebarWheelLines = 3

// handleSidebarWheel scrolls the preview pane when the wheel is used over
// it. It reports whether the event was consumed. On the PR Activity tab the
// outer viewport is pinned and only the inner detail pane scrolls, so the
// wheel is routed there (same as j/k in fullscreen); every other tab scrolls
// the outer sidebar viewport.
func (m *Model) handleSidebarWheel(msg tea.MouseWheelMsg) bool {
	if !m.sidebar.IsOpen {
		return false
	}

	mouse := msg.Mouse()
	var delta int
	switch mouse.Button {
	case tea.MouseWheelUp:
		delta = -sidebarWheelLines
	case tea.MouseWheelDown:
		delta = sidebarWheelLines
	default:
		return false
	}

	overSidebar := m.detailFullscreen
	if !overSidebar {
		if m.ctx.PreviewPosition == "bottom" {
			overSidebar = mouse.Y >= common.TabsHeight+m.ctx.MainContentHeight
		} else {
			overSidebar = mouse.X >= m.ctx.ScreenWidth-m.ctx.DynamicPreviewWidth
		}
	}
	if !overSidebar {
		return false
	}

	showsPR := false
	switch m.getCurrRowData().(type) {
	case *prrow.Data:
		showsPR = true
	case *notificationrow.Data:
		showsPR = m.notificationView.GetSubjectPR() != nil
	}

	if showsPR && m.prView.SelectedTab() == prview.ActivityTab {
		m.prView.ScrollDetail(delta)
		m.syncSidebar()
		return true
	}
	m.sidebar.ScrollBy(delta)
	return true
}

func (m *Model) syncSidebar() tea.Cmd {
	if !m.sidebar.IsOpen {
		return nil
	}

	currRowData := m.getCurrRowData()
	width := m.sidebar.GetSidebarContentWidth()
	var cmd tea.Cmd

	if currRowData == nil {
		m.sidebar.SetContent("")
		return nil
	}

	switch row := currRowData.(type) {
	case branch.BranchData:
		cmd = m.branchSidebar.SetRow(&row)
		m.sidebar.SetContent(m.branchSidebar.View())
	case *prrow.Data:
		m.prView.SetSectionId(m.currSectionId)
		m.prView.SetRow(row)
		m.prView.SetWidth(width)
		// Feed the current viewport height in before rendering so the
		// Activity tab's bottom scroll-pad (n/N top-anchor) is sized right.
		m.prView.SetViewportHeight(m.sidebar.ViewportHeight())
		m.prView.SetViewportHeight(m.sidebar.ViewportHeight())
		m.prView.SyncActivity()
		m.markActivityRead(row)
		m.sidebar.SetContent(m.prView.View())
		// Scroll to bottom if in input mode to keep inputbox visible —
		// EXCEPT for reply-review mode, where the input renders inline
		// at the focused thread's position (not at the document end).
		// openSidebarForReply handles the scroll for that case; calling
		// ScrollToBottom here on every keystroke would override that
		// position and shove the input toward the viewport top.
		if m.prView.IsTextInputBoxFocused() && !m.prView.GetIsReplyingToReview() {
			m.sidebar.ScrollToBottom()
		}
	case *data.IssueData:
		m.issueSidebar.SetSectionId(m.currSectionId)
		m.issueSidebar.SetRow(row)
		m.issueSidebar.SetWidth(width)
		m.sidebar.SetContent(m.issueSidebar.View())
		// Scroll to bottom if in input mode to keep inputbox visible
		if m.issueSidebar.IsTextInputBoxFocused() {
			m.sidebar.ScrollToBottom()
		}
	case *notificationrow.Data:
		notifId := row.GetId()

		// Check if we already have cached data for this notification (user already viewed it)
		if m.notificationView.GetSubjectId() == notifId {
			// Use cached data
			if m.notificationView.GetSubjectPR() != nil {
				m.prView.SetSectionId(0)
				m.prView.SetRow(m.notificationView.GetSubjectPR())
				m.prView.SetWidth(width)
				m.prView.SetViewportHeight(m.sidebar.ViewportHeight())
				m.prView.SyncActivity()
				m.sidebar.SetContent(m.prView.View())
				// Scroll to bottom if in input mode to keep inputbox visible
				if m.prView.IsTextInputBoxFocused() {
					m.sidebar.ScrollToBottom()
				}
			} else if m.notificationView.GetSubjectIssue() != nil {
				m.issueSidebar.SetSectionId(0)
				m.issueSidebar.SetRow(m.notificationView.GetSubjectIssue())
				m.issueSidebar.SetWidth(width)
				m.sidebar.SetContent(m.issueSidebar.View())
				// Scroll to bottom if in input mode to keep inputbox visible
				if m.issueSidebar.IsTextInputBoxFocused() {
					m.sidebar.ScrollToBottom()
				}
			}
			return nil
		}

		// Clear cached subject when navigating to a different notification
		// so key dispatch doesn't route keys to the wrong subject's handler.
		m.notificationView.ClearSubject()
		keys.SetNotificationSubject(keys.NotificationSubjectNone)
		// Show prompt to view notification (don't auto-fetch)
		// User must press Enter to view content and mark as read
		m.sidebar.SetContent(m.renderNotificationPrompt(row))
	}

	return cmd
}

func (m *Model) renderNotificationPrompt(row *notificationrow.Data) string {
	var content strings.Builder

	subjectType := row.GetSubjectType()
	leftMargin := "      " // Left margin for content

	// Styles
	normalText := lipgloss.NewStyle().Foreground(m.ctx.Theme.PrimaryText)
	faintText := lipgloss.NewStyle().Foreground(m.ctx.Theme.FaintText)
	// Highlighted key style for main prompt (with background)
	highlightKeyStyle := lipgloss.NewStyle().
		Foreground(m.ctx.Theme.PrimaryText).
		Background(m.ctx.Theme.FaintBorder).
		Padding(0, 1)
	// Simple key style for table (no background)
	keyStyle := lipgloss.NewStyle().
		Foreground(m.ctx.Theme.PrimaryText)
	actionStyle := lipgloss.NewStyle().Foreground(m.ctx.Theme.SuccessText)
	headerStyle := lipgloss.NewStyle().
		Foreground(m.ctx.Theme.PrimaryText).
		Bold(true)

	// Determine subject type display name and primary action
	typeName := "PR"
	enterAction := "view"
	if subjectType == "Issue" {
		typeName = "Issue"
	} else if subjectType != "PullRequest" {
		typeName = subjectType
		enterAction = "open in browser"
	}

	// Main prompt: "Press Enter to view the PR" or "Press Enter to open in browser"
	content.WriteString("\n")
	content.WriteString(leftMargin)
	content.WriteString(normalText.Render("Press "))
	content.WriteString(highlightKeyStyle.Render("Enter"))
	if enterAction == "view" {
		content.WriteString(normalText.Render(fmt.Sprintf(" to %s the %s", enterAction, typeName)))
	} else {
		content.WriteString(normalText.Render(fmt.Sprintf(" to %s", enterAction)))
	}
	content.WriteString("\n")

	// Note about marking as read
	content.WriteString(leftMargin)
	content.WriteString(faintText.Render("(Note: this will mark it as read)"))
	content.WriteString("\n")

	content.WriteString("\n")

	// Other Actions header
	content.WriteString(leftMargin)
	content.WriteString(headerStyle.Render("Other Actions"))
	content.WriteString("\n\n")

	// Key-action pairs (simple list without borders)
	actions := []struct {
		key    string
		action string
	}{
		{"D", "mark as done"},
		{"m", "mark as read"},
		{"u", "unsubscribe"},
		{"b", "toggle bookmark"},
		{"t", "toggle filtering"},
		{"S", "sort by repo"},
		{"o", "open in browser"},
	}

	keyWidth := 7 // Width for key column
	for _, a := range actions {
		content.WriteString(leftMargin)
		// Right-align the key in its column
		padding := strings.Repeat(" ", keyWidth-len(a.key))
		content.WriteString(padding)
		content.WriteString(keyStyle.Render(a.key))
		content.WriteString("  ")
		content.WriteString(actionStyle.Render(a.action))
		content.WriteString("\n")
	}

	// Add Enter and Esc at the end
	content.WriteString(leftMargin)
	padding := strings.Repeat(" ", keyWidth-len("Enter"))
	content.WriteString(padding)
	content.WriteString(keyStyle.Render("Enter"))
	content.WriteString("  ")
	content.WriteString(actionStyle.Render(enterAction))
	content.WriteString("\n")
	content.WriteString(leftMargin)
	escPadding := strings.Repeat(" ", keyWidth-len("Esc"))
	content.WriteString(escPadding)
	content.WriteString(keyStyle.Render("Esc"))
	content.WriteString("  ")
	content.WriteString(actionStyle.Render("go back"))

	return content.String()
}

// loadNotificationContent fetches and displays notification content, marking it as read
func (m *Model) loadNotificationContent() tea.Cmd {
	currRowData := m.getCurrRowData()
	row, ok := currRowData.(*notificationrow.Data)
	if !ok || row == nil {
		return nil
	}

	notifId := row.GetId()
	subjectType := row.GetSubjectType()
	subjectUrl := row.GetUrl()
	latestCommentUrl := row.GetLatestCommentUrl()

	// Show loading indicator
	width := m.sidebar.GetSidebarContentWidth()
	m.notificationView.SetRow(row)
	m.notificationView.SetWidth(width)
	m.sidebar.SetContent(m.notificationView.View())

	switch subjectType {
	case "PullRequest":
		return tea.Batch(
			func() tea.Msg {
				_ = data.MarkNotificationRead(notifId)
				return notificationssection.UpdateNotificationReadStateMsg{
					Id:     notifId,
					Unread: false,
				}
			},
			func() tea.Msg {
				pr, err := data.FetchPullRequest(subjectUrl)
				return notificationPRFetchedMsg{
					NotificationId:   notifId,
					PR:               pr,
					LatestCommentUrl: latestCommentUrl,
					Err:              err,
				}
			},
		)
	case "Issue":
		return tea.Batch(
			func() tea.Msg {
				_ = data.MarkNotificationRead(notifId)
				return notificationssection.UpdateNotificationReadStateMsg{
					Id:     notifId,
					Unread: false,
				}
			},
			func() tea.Msg {
				issue, err := data.FetchIssue(subjectUrl)
				return notificationIssueFetchedMsg{
					NotificationId:   notifId,
					Issue:            issue,
					LatestCommentUrl: latestCommentUrl,
					Err:              err,
				}
			},
		)
	default:
		// For discussions, releases, etc. - mark as read and open in browser
		// since we can't show rich content for these types
		return tea.Batch(
			func() tea.Msg {
				_ = data.MarkNotificationRead(notifId)
				return notificationssection.UpdateNotificationReadStateMsg{
					Id:     notifId,
					Unread: false,
				}
			},
			m.openBrowser(),
		)
	}
}

func (m *Model) fetchAllViewSections() ([]section.Section, tea.Cmd) {
	cmds := make([]tea.Cmd, 0)
	cmds = append(cmds, m.tabs.SetAllLoading()...)

	switch m.ctx.View {
	case config.RepoView:
		var cmd tea.Cmd
		s, cmd := reposection.FetchAllBranches(m.ctx)
		cmds = append(cmds, cmd)
		m.repo = &s
		return nil, tea.Batch(cmds...)
	case config.NotificationsView:
		s, notifCmd := notificationssection.FetchAllSections(m.ctx, m.notifications)
		cmds = append(cmds, notifCmd)
		m.notifications = s
		return s, tea.Batch(cmds...)
	case config.PRsView:
		only := -1
		if m.sharedDrivesView() {
			// Only the tab on screen is fetched; the others load when the
			// user first navigates to them.
			only = max(m.currSectionId, 1)
		}
		s, prcmds := prssection.FetchSections(m.ctx, m.prs, only)
		cmds = append(cmds, prcmds)
		return s, tea.Batch(cmds...)
	default:
		s, issuecmds := issuessection.FetchAllSections(m.ctx)
		cmds = append(cmds, issuecmds)
		return s, tea.Batch(cmds...)
	}
}

func (m *Model) getCurrentViewSections() []section.Section {
	switch m.ctx.View {
	case config.RepoView:
		if m.repo == nil {
			return []section.Section{}
		}
		return []section.Section{m.repo}
	case config.NotificationsView:
		if len(m.notifications) == 0 {
			return []section.Section{}
		}
		return m.notifications
	case config.PRsView:
		return m.prs
	default:
		return m.issues
	}
}

func (m *Model) getCurrentViewDefaultSection() int {
	switch m.ctx.View {
	case config.RepoView:
		return 0
	case config.NotificationsView:
		return 1 // First notification section after search section
	case config.PRsView:
		return 1
	default:
		return 1
	}
}

func (m *Model) setCurrentViewSections(newSections []section.Section) {
	if newSections == nil {
		return
	}

	// Handle notifications view with search section like PRs/Issues
	if m.ctx.View == config.NotificationsView {
		missingSearchSection := len(newSections) == 0 ||
			(len(newSections) > 0 && newSections[0].GetId() != 0)
		s := make([]section.Section, 0)
		if missingSearchSection {
			// Check if we have an existing search section to preserve
			if len(m.notifications) > 0 && m.notifications[0] != nil &&
				m.notifications[0].GetId() == 0 {
				// Preserve existing search section with its filter state
				s = append(s, m.notifications[0])
			} else {
				// Create new search section only if none exists
				search := notificationssection.NewModel(
					0,
					m.ctx,
					config.NotificationsSectionConfig{
						Title:   "",
						Filters: "archived:false",
					},
					time.Now(),
				)
				s = append(s, &search)
			}
		}
		m.notifications = append(s, newSections...)
		m.tabs.SetSections(m.notifications)
		return
	}

	missingSearchSection := len(newSections) == 0 ||
		(len(newSections) > 0 && newSections[0].GetId() != 0)
	s := make([]section.Section, 0)
	if m.ctx.View == config.PRsView {
		if missingSearchSection {
			search := prssection.NewModel(
				0,
				m.ctx,
				config.PrsSectionConfig{
					Title:   "",
					Filters: "archived:false",
				},
				time.Now(),
				time.Now(),
			)
			s = append(s, &search)
		}
		m.prs = append(s, newSections...)
		newSections = m.prs
	} else {
		if missingSearchSection {
			search := issuessection.NewModel(
				0,
				m.ctx,
				config.IssuesSectionConfig{
					Title:   "",
					Filters: "",
				},
				time.Now(),
				time.Now(),
			)
			s = append(s, &search)
		}
		m.issues = append(s, newSections...)
		newSections = m.issues
	}

	m.tabs.SetSections(newSections)
}

func (m *Model) switchSelectedView() tea.Cmd {
	repoFF := config.IsFeatureEnabled(config.FF_REPO_VIEW)

	// Reset notification subject when leaving notifications view
	if m.ctx.View == config.NotificationsView {
		keys.SetNotificationSubject(keys.NotificationSubjectNone)
		m.notificationView.ClearSubject()
	}

	// View cycle: Notifications → PRs → Issues (→ Repo if enabled) → Notifications
	if repoFF {
		switch m.ctx.View {
		case config.NotificationsView:
			m.ctx.View = config.PRsView
		case config.PRsView:
			m.ctx.View = config.IssuesView
		case config.IssuesView:
			m.ctx.View = config.RepoView
		case config.RepoView:
			m.ctx.View = config.NotificationsView
		}
	} else {
		switch m.ctx.View {
		case config.NotificationsView:
			m.ctx.View = config.PRsView
		case config.PRsView:
			m.ctx.View = config.IssuesView
		default:
			m.ctx.View = config.NotificationsView
		}
	}

	m.syncMainContentDimensions()
	m.setCurrSectionId(m.getCurrentViewDefaultSection())

	var cmds []tea.Cmd
	currSections := m.getCurrentViewSections()
	if len(currSections) == 0 {
		newSections, fetchSectionsCmds := m.fetchAllViewSections()
		currSections = newSections
		cmds = append(cmds, m.tabs.SetAllLoading()...)
		cmds = append(cmds, fetchSectionsCmds)
	}
	m.setCurrentViewSections(currSections)
	cmds = append(cmds, m.onViewedRowChanged())

	return tea.Batch(cmds...)
}

func (m *Model) isUserDefinedKeybinding(msg tea.KeyMsg) bool {
	if m.ctx == nil || m.ctx.Config == nil {
		return false
	}
	for _, keybinding := range m.ctx.Config.Keybindings.Universal {
		if keybinding.Builtin == "" && keybinding.Key == msg.String() {
			return true
		}
	}

	if m.ctx.View == config.IssuesView {
		for _, keybinding := range m.ctx.Config.Keybindings.Issues {
			if keybinding.Builtin == "" && keybinding.Key == msg.String() {
				return true
			}
		}
	}

	if m.ctx.View == config.PRsView {
		for _, keybinding := range m.ctx.Config.Keybindings.Prs {
			if keybinding.Builtin == "" && keybinding.Key == msg.String() {
				return true
			}
		}
	}

	if m.ctx.View == config.RepoView {
		for _, keybinding := range m.ctx.Config.Keybindings.Branches {
			if keybinding.Builtin == "" && keybinding.Key == msg.String() {
				return true
			}
		}
	}

	if m.ctx.View == config.NotificationsView {
		for _, keybinding := range m.ctx.Config.Keybindings.Notifications {
			if keybinding.Builtin == "" && keybinding.Key == msg.String() {
				return true
			}
		}

		currRowData := m.getCurrRowData()
		if nData, ok := currRowData.(*notificationrow.Data); ok {
			switch nData.Notification.Subject.Type {
			case "PullRequest":
				for _, keybinding := range m.ctx.Config.Keybindings.Prs {
					if keybinding.Builtin == "" && keybinding.Key == msg.String() {
						return true
					}
				}
			case "Issue":
				for _, keybinding := range m.ctx.Config.Keybindings.Issues {
					if keybinding.Builtin == "" && keybinding.Key == msg.String() {
						return true
					}
				}
			}
		}
	}

	return false
}

func (m *Model) renderToastOverlay() string {
	tasks := make([]context.Task, 0, len(m.tasks))
	for _, value := range m.tasks {
		// Silent tasks are background fetches (e.g. auto-refresh); they
		// have lifecycle in m.tasks but never surface as a toast.
		if value.Silent {
			continue
		}
		tasks = append(tasks, value)
	}
	if len(tasks) == 0 {
		return ""
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].FinishedTime != nil && tasks[j].FinishedTime == nil {
			return false
		}
		if tasks[j].FinishedTime != nil && tasks[i].FinishedTime == nil {
			return true
		}
		if tasks[j].FinishedTime != nil && tasks[i].FinishedTime != nil {
			return tasks[i].FinishedTime.After(*tasks[j].FinishedTime)
		}

		return tasks[i].StartTime.After(tasks[j].StartTime)
	})
	task := tasks[0]

	var numProcessing int
	for _, t := range m.tasks {
		if t.State == context.TaskStart {
			numProcessing += 1
		}
	}

	var icon, message string
	var accent color.Color
	switch task.State {
	case context.TaskStart:
		icon = m.taskSpinner.View()
		accent = m.ctx.Theme.FaintText
		message = task.StartText
	case context.TaskError:
		icon = m.ctx.Styles.Common.FailureGlyph
		accent = m.ctx.Theme.ErrorText
		message = task.Error.Error()
	case context.TaskFinished:
		icon = m.ctx.Styles.Common.SuccessGlyph
		accent = m.ctx.Theme.SuccessText
		message = task.FinishedText
	}

	// Multi-task badge when several actions run at once.
	if numProcessing > 1 {
		message = fmt.Sprintf("[%d] %s", numProcessing, message)
	}

	return overlay.Toast(m.ctx, icon, accent, message)
}

// renderModalOverlay renders the active confirmation dialog as a centered
// modal (empty string = none). It unifies the three previously footer-bound
// confirmation flows (quit, section actions, notification actions) into one
// prominent, bordered dialog.
func (m *Model) renderModalOverlay() string {
	accent := m.ctx.Theme.WarningText

	if m.footer.ShowConfirmQuit {
		return overlay.Modal(m.ctx, "Quit gh-dash?", accent,
			"Are you sure you want to quit?",
			"y/enter confirm · any other key cancel")
	}

	if cs := m.getCurrSection(); cs != nil && cs.IsPromptConfirmationFocused() {
		title, hint := "Confirm", "y/enter confirm · esc cancel"
		switch cs.GetPromptConfirmationAction() {
		case "new", "create_pr":
			title, hint = "Input required", "enter submit · esc cancel"
		}
		return overlay.Modal(m.ctx, title, accent, cs.GetPromptConfirmation(), hint)
	}

	if m.notificationView.HasPendingAction() {
		if prompt := m.notificationView.GetPendingActionPrompt(); prompt != "" {
			return overlay.Modal(m.ctx, "Confirm", accent, prompt,
				"y/enter confirm · any other key cancel")
		}
	}

	return ""
}

type userFetchedMsg struct {
	user string
}

func fetchUser() tea.Msg {
	user, err := data.CurrentLoginName()
	if err != nil {
		return constants.ErrMsg{
			Err: err,
		}
	}

	return userFetchedMsg{
		user: user,
	}
}

type intervalRefresh time.Time

// refetchInterval returns the effective auto-refresh interval. Seconds
// wins over minutes when both are set, so a user can drop a 30 or 15 in
// `refetchIntervalSeconds` for live CI watching without rewriting the
// minutes default. Returns 0 to disable.
func (m *Model) refetchInterval() time.Duration {
	if m.sharedInterval > 0 {
		return m.sharedInterval
	}
	if s := m.ctx.Config.Defaults.RefetchIntervalSeconds; s > 0 {
		return time.Duration(s) * time.Second
	}
	if min := m.ctx.Config.Defaults.RefetchIntervalMinutes; min > 0 {
		return time.Duration(min) * time.Minute
	}
	return 0
}

func (m *Model) doRefreshAtInterval() tea.Cmd {
	interval := m.refetchInterval()
	if interval == 0 {
		return nil
	}

	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return intervalRefresh(t)
	})
}

// softRefreshExistingSections triggers a non-blanking re-fetch on every
// PR section that's already in m.prs. We deliberately skip the
// FetchAllSections path (which constructs fresh section instances from
// config) because that drops in-session state — most importantly the
// user's search override. SoftReset clears just enough state for the
// next fetch to be treated as a first page; existing PRs stay rendered
// until the new data arrives. Non-PR views fall back to the full rebuild
// for now since their search/filter state is less prone to in-session
// edits.
func (m *Model) softRefreshExistingSections() []tea.Cmd {
	if m.ctx.View != config.PRsView || len(m.prs) == 0 {
		newSections, fetchSectionsCmds := m.fetchAllViewSections()
		m.setCurrentViewSections(newSections)
		return []tea.Cmd{fetchSectionsCmds}
	}
	cmds := make([]tea.Cmd, 0, len(m.prs))
	for _, s := range m.prs {
		prSection, ok := s.(*prssection.Model)
		if !ok || prSection == nil {
			continue
		}
		prSection.SoftReset()
		cmds = append(cmds, prSection.FetchNextPageSectionRows()...)
	}
	return cmds
}

// stacksFetchedMsg carries one repo's stack list from fetchStacks.
type stacksFetchedMsg struct {
	repo   string
	stacks []stacks.Stack
	err    error
}

// fetchStacks starts a stack fetch for each repo whose cache is stale and not
// already being fetched.
func (m *Model) fetchStacks(repos []string) []tea.Cmd {
	var cmds []tea.Cmd
	for _, repo := range repos {
		if !m.ctx.Stacks.Begin(repo) {
			continue
		}
		cmds = append(cmds, func() tea.Msg {
			s, err := stacks.Fetch(repo)
			return stacksFetchedMsg{repo: repo, stacks: s, err: err}
		})
	}
	return cmds
}

// repoNames returns the distinct repos of a PR list.
func repoNames(prs []prrow.Data) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range prs {
		if p.Primary == nil {
			continue
		}
		repo := p.Primary.Repository.NameWithOwner
		if repo != "" && !seen[repo] {
			seen[repo] = true
			out = append(out, repo)
		}
	}
	return out
}

// reloadUnreadMsg fires on a timer to re-read the unread store the
// gh-pr-watch daemon writes to.
type reloadUnreadMsg struct{}

func (m *Model) doReloadUnreadAtInterval() tea.Cmd {
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg {
		return reloadUnreadMsg{}
	})
}

// refreshPRRows re-renders every PR section's rows so the unread counts in
// the comments column match the store.
func (m *Model) refreshPRRows() {
	for _, s := range m.prs {
		if prSection, ok := s.(*prssection.Model); ok && prSection != nil {
			prSection.RefreshRows()
		}
	}
}

// markActivityRead records that the Activity tab is showing this PR, so
// everything on it up to its newest item counts as read. It does nothing
// until the PR is enriched, since only then is the activity actually on
// screen, and it never marks anything newer than what was loaded.
func (m *Model) markActivityRead(pr *prrow.Data) {
	if pr == nil || pr.Primary == nil || !pr.IsEnriched || m.ctx.User == "" {
		return
	}
	if m.prView.SelectedTab() != prview.ActivityTab {
		return
	}
	through := latestActivity(&pr.Enriched, m.ctx.User)
	if through.IsZero() {
		return
	}
	repo, number := pr.Primary.Repository.NameWithOwner, pr.Primary.Number
	changed, err := m.ctx.Unread.MarkRead(repo, number, through)
	if err != nil {
		log.Error("failed to mark PR activity read", "repo", repo, "pr", number, "err", err)
		return
	}
	if changed {
		m.refreshPRRows()
	}
}

// latestActivity returns the time of the newest comment, review comment or
// review on a PR by someone other than self, so posting a comment does not mark
// earlier unread items read. Authors hidden by config are included on purpose:
// the tab was opened, and the daemon counts their activity too.
func latestActivity(e *data.EnrichedPullRequestData, self string) time.Time {
	var latest time.Time
	bump := func(author string, t time.Time) {
		if strings.EqualFold(author, self) {
			return
		}
		if t.After(latest) {
			latest = t
		}
	}
	for _, c := range e.Comments.Nodes {
		bump(c.Author.Login, c.CreatedAt)
	}
	for _, t := range e.ReviewThreads.Nodes {
		for _, c := range t.Comments.Nodes {
			bump(c.Author.Login, c.CreatedAt)
		}
	}
	for _, r := range e.Reviews.Nodes {
		bump(r.Author.Login, r.CreatedAt)
		bump(r.Author.Login, r.UpdatedAt)
	}
	return latest
}

type updateFooterMsg struct{}

func (m *Model) doUpdateFooterAtInterval() tea.Cmd {
	return tea.Tick(
		time.Second*10,
		func(t time.Time) tea.Msg {
			return updateFooterMsg{}
		},
	)
}

// promptConfirmationForNotificationPR shows a confirmation prompt for PR actions
// when viewing a PR from a notification. This is separate from section-based
// confirmation because the notification section doesn't know about PR actions.
func (m *Model) promptConfirmationForNotificationPR(action string) tea.Cmd {
	prompt := m.notificationView.SetPendingPRAction(action)
	if prompt == "" {
		return nil
	}
	// Prompt is rendered as a centered modal overlay (renderModalOverlay),
	// sourced from the notification view's pending action.
	return nil
}

// promptConfirmationForNotificationIssue shows a confirmation prompt for Issue actions
// when viewing an Issue from a notification.
func (m *Model) promptConfirmationForNotificationIssue(action string) tea.Cmd {
	prompt := m.notificationView.SetPendingIssueAction(action)
	if prompt == "" {
		return nil
	}
	// Prompt is rendered as a centered modal overlay (renderModalOverlay),
	// sourced from the notification view's pending action.
	return nil
}

// executeNotificationAction executes a PR/Issue action after user confirmation
func (m *Model) executeNotificationAction(action string) tea.Cmd {
	if action == "" {
		return nil
	}

	sid := tasks.SectionIdentifier{Id: m.currSectionId, Type: notificationssection.SectionType}
	pr := m.notificationView.GetSubjectPR()
	issue := m.notificationView.GetSubjectIssue()

	switch action {
	case "pr_close":
		if pr != nil {
			return tasks.ClosePR(m.ctx, sid, pr)
		}
	case "pr_reopen":
		if pr != nil {
			return tasks.ReopenPR(m.ctx, sid, pr)
		}
	case "pr_ready":
		if pr != nil {
			return tasks.PRReady(m.ctx, sid, pr)
		}
	case "pr_markDraft":
		if pr != nil {
			return tasks.PRMarkDraft(m.ctx, sid, pr)
		}
	case "pr_merge":
		if pr != nil {
			// The notification prompt does not list a stack, so a PR with open PRs
			// below it is refused rather than merged together with them.
			return tasks.MergePR(m.ctx, sid, pr, nil)
		}
	case "pr_update":
		if pr != nil {
			return tasks.UpdatePR(m.ctx, sid, pr)
		}
	case "pr_approveWorkflows":
		if pr != nil {
			return tasks.ApproveWorkflows(m.ctx, sid, pr)
		}
	case "issue_close":
		if issue != nil {
			return tasks.CloseIssue(m.ctx, sid, issue)
		}
	case "issue_reopen":
		if issue != nil {
			return tasks.ReopenIssue(m.ctx, sid, issue)
		}
	}

	return nil
}
