package keys

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	log "charm.land/log/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
)

// applyRebind mutates b in place from a config Keybinding entry.
// Treats `key: none` (or an empty string) as "disable this binding"
// — the binding is marked disabled (so key.Matches always returns
// false and help.FullHelp filters it out) and its keys/help are
// cleared so no stale "none" label leaks into rendered output.
// Otherwise: standard SetKeys + SetHelp behavior.
//
// helpDesc is computed by the caller because notification/universal
// rebinds also fall back to kb.Command when kb.Name is empty; PR/
// issue/branch use kb.Name only.
func applyRebind(b *key.Binding, kb config.Keybinding, helpDesc string) {
	if kb.Key == "" || kb.Key == "none" {
		b.SetKeys()
		b.SetHelp("", "")
		b.SetEnabled(false)
		return
	}
	b.SetKeys(kb.Key)
	b.SetHelp(kb.Key, helpDesc)
	b.SetEnabled(true)
}

// retiredBuiltins are builtin names an older config may still use. They are
// skipped with a warning instead of failing the whole config.
var retiredBuiltins = map[string][]string{
	"universal": {"redraw"},
	"pr":        {"markDraft", "reopen", "copilotReview"},
	"issue":     {"reopen"},
}

func isRetiredBuiltin(scope, builtin string) bool {
	if !slices.Contains(retiredBuiltins[scope], builtin) {
		return false
	}
	log.Warn("Ignoring retired builtin keybinding", "scope", scope, "builtin", builtin)
	return true
}

// NotificationSubjectType indicates what type of content is being viewed in the notifications view
type NotificationSubjectType int

const (
	NotificationSubjectNone NotificationSubjectType = iota
	NotificationSubjectPR
	NotificationSubjectIssue
)

// notificationSubject tracks the current notification subject type for help display
var notificationSubject NotificationSubjectType

// SetNotificationSubject sets the current notification subject type for help display
func SetNotificationSubject(subjectType NotificationSubjectType) {
	notificationSubject = subjectType
}

type KeyMap struct {
	viewType              config.ViewType
	Up                    key.Binding
	Down                  key.Binding
	FirstLine             key.Binding
	LastLine              key.Binding
	TogglePreview         key.Binding
	TogglePreviewPosition key.Binding
	EnterDetail           key.Binding
	ExitDetail            key.Binding
	OpenGithub            key.Binding
	Refresh               key.Binding
	RefreshAll            key.Binding
	PageDown              key.Binding
	PageUp                key.Binding
	NextSection           key.Binding
	PrevSection           key.Binding
	Search                key.Binding
	CopyUrl               key.Binding
	CopyNumber            key.Binding
	CopyTitle             key.Binding
	Help                  key.Binding
	Quit                  key.Binding
}

func CreateKeyMapForView(viewType config.ViewType) help.KeyMap {
	Keys.viewType = viewType
	return Keys
}

func (k KeyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Help}
}

// FullHelp lays out the help screen as columns. The leading Move and App
// columns are universal (identical across every view) so they don't shift as
// you switch views. The view-specific bindings are returned already split into
// functional groups (one slice per column) so a long action list spreads across
// several balanced columns instead of one tall one.
func (k KeyMap) FullHelp() [][]key.Binding {
	var additionalGroups [][]key.Binding
	var customKeys []key.Binding

	if len(CustomUniversalBindings) > 0 {
		customKeys = append(customKeys, CustomUniversalBindings...)
	}

	switch k.viewType {
	case config.PRsView:
		additionalGroups = PRFullHelp()
		customKeys = append(customKeys, CustomPRBindings...)
	case config.RepoView:
		additionalGroups = BranchFullHelp()
		customKeys = append(customKeys, CustomBranchBindings...)
	case config.NotificationsView:
		additionalGroups = NotificationFullHelp()
		customKeys = append(customKeys, CustomNotificationBindings...)
		// Include PR or Issue keys when viewing that subject type
		switch notificationSubject {
		case NotificationSubjectPR:
			additionalGroups = append(additionalGroups, PRFullHelp()...)
			customKeys = append(customKeys, CustomPRBindings...)
		case NotificationSubjectIssue:
			additionalGroups = append(additionalGroups, IssueFullHelp()...)
			customKeys = append(customKeys, CustomIssueBindings...)
		}
	default:
		additionalGroups = IssueFullHelp()
		customKeys = append(customKeys, CustomIssueBindings...)
	}

	sections := [][]key.Binding{
		k.NavigationKeys(),
		k.AppKeys(),
	}
	sections = append(sections, additionalGroups...)

	if len(customKeys) > 0 {
		sections = append(sections, customKeys)
	}

	sections = append(sections, k.QuitAndHelpKeys())

	return sections
}

// NavigationKeys is the universal "Move" column: cursor moves, then jumps to
// ends, then section switching, then preview paging.
func (k KeyMap) NavigationKeys() []key.Binding {
	return []key.Binding{
		k.Up,
		k.Down,
		k.FirstLine,
		k.LastLine,
		k.PrevSection,
		k.NextSection,
		k.PageDown,
		k.PageUp,
	}
}

// AppKeys is the universal "App" column: view/layout, then open/copy, then
// find/refresh.
func (k KeyMap) AppKeys() []key.Binding {
	return []key.Binding{
		k.togglePreviewForHelp(),
		k.TogglePreviewPosition,
		k.EnterDetail,
		k.ExitDetail,
		k.OpenGithub,
		k.CopyNumber,
		k.CopyUrl,
		k.CopyTitle,
		k.Search,
		k.Refresh,
		k.RefreshAll,
	}
}

// togglePreviewForHelp drops the keys that request review has taken in this view,
// so p is listed once, under the PR actions.
func (k KeyMap) togglePreviewForHelp() key.Binding {
	requestReviewShown := k.viewType == config.PRsView ||
		(k.viewType == config.NotificationsView && notificationSubject == NotificationSubjectPR)
	if !requestReviewShown {
		return k.TogglePreview
	}

	taken := PRKeys.RequestReview.Keys()
	var free []string
	for _, kk := range k.TogglePreview.Keys() {
		if !slices.Contains(taken, kk) {
			free = append(free, kk)
		}
	}

	b := k.TogglePreview
	b.SetKeys(free...)
	b.SetHelp(strings.Join(free, "/"), b.Help().Desc)
	return b
}

func (k KeyMap) QuitAndHelpKeys() []key.Binding {
	return []key.Binding{k.Help, k.Quit}
}

var Keys = &KeyMap{
	Up: key.NewBinding(
		key.WithKeys("up", "k"),
		key.WithHelp("↑/k", "move up"),
	),
	Down: key.NewBinding(
		key.WithKeys("down", "j"),
		key.WithHelp("↓/j", "move down"),
	),
	FirstLine: key.NewBinding(
		key.WithKeys("g", "home"),
		key.WithHelp("g/home", "first item"),
	),
	LastLine: key.NewBinding(
		key.WithKeys("G", "end"),
		key.WithHelp("G/end", "last item"),
	),
	// ctrl+p is the key that always toggles the preview: p is request review in
	// the PR list and on a PR opened from a notification (see ui.go).
	TogglePreview: key.NewBinding(
		key.WithKeys("p", "ctrl+p"),
		key.WithHelp("p/ctrl+p", "toggle preview"),
	),
	TogglePreviewPosition: key.NewBinding(
		key.WithKeys("P"),
		key.WithHelp("P", "toggle preview position"),
	),
	EnterDetail: key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "open detail fullscreen"),
	),
	ExitDetail: key.NewBinding(
		key.WithKeys("esc", "backspace"),
		key.WithHelp("esc/⌫", "exit detail fullscreen"),
	),
	OpenGithub: key.NewBinding(
		key.WithKeys("o"),
		key.WithHelp("o", "open in GitHub"),
	),
	Refresh: key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "refresh"),
	),
	// No default key: R replies to a review thread. Bind it with the refreshAll builtin.
	RefreshAll: key.NewBinding(
		key.WithHelp("", "refresh all"),
	),
	PageDown: key.NewBinding(
		key.WithKeys("ctrl+d"),
		key.WithHelp("Ctrl+d", "preview page down"),
	),
	PageUp: key.NewBinding(
		key.WithKeys("ctrl+u"),
		key.WithHelp("Ctrl+u", "preview page up"),
	),
	NextSection: key.NewBinding(
		key.WithKeys("right", "l"),
		key.WithHelp("󰁔/l", "next section"),
	),
	PrevSection: key.NewBinding(
		key.WithKeys("left", "h"),
		key.WithHelp("󰁍/h", "previous section"),
	),
	Search: key.NewBinding(
		key.WithKeys("/"),
		key.WithHelp("/", "search"),
	),
	CopyNumber: key.NewBinding(
		key.WithKeys("y"),
		key.WithHelp("y", "copy number"),
	),
	CopyUrl: key.NewBinding(
		key.WithKeys("Y"),
		key.WithHelp("Y", "copy url"),
	),
	CopyTitle: key.NewBinding(
		key.WithKeys("T"),
		key.WithHelp("T", "copy title + url"),
	),
	Help: key.NewBinding(
		key.WithKeys("?"),
		key.WithHelp("?", "help"),
	),
	Quit: key.NewBinding(
		key.WithKeys("q", "ctrl+c"),
		key.WithHelp("q", "quit"),
	),
}

// Rebind will update our saved keybindings from configuration values.
func Rebind(universal, issueKeys, prKeys, branchKeys, notificationKeys []config.Keybinding) error {
	err := rebindUniversal(universal)
	if err != nil {
		return err
	}

	err = rebindPRKeys(prKeys)
	if err != nil {
		return err
	}

	err = rebindBranchKeys(branchKeys)
	if err != nil {
		return err
	}

	err = rebindIssueKeys(issueKeys)
	if err != nil {
		return err
	}

	return rebindNotificationKeys(notificationKeys)
}

// CustomBindings stores custom keybindings that don't have built-in equivalents
var (
	CustomUniversalBindings    []key.Binding
	CustomPRBindings           []key.Binding
	CustomIssueBindings        []key.Binding
	CustomBranchBindings       []key.Binding
	CustomNotificationBindings []key.Binding
)

func rebindUniversal(universal []config.Keybinding) error {
	log.Debug("Rebinding universal keys", "keys", universal)

	CustomUniversalBindings = []key.Binding{}

	for _, kb := range universal {
		if kb.Builtin == "" {
			// Handle custom commands
			if kb.Command != "" {
				name := kb.Name
				if kb.Name == "" {
					name = config.TruncateCommand(kb.Command)
				}

				customBinding := key.NewBinding(
					key.WithKeys(kb.Key),
					key.WithHelp(kb.Key, name),
				)

				CustomUniversalBindings = append(CustomUniversalBindings, customBinding)
			}
			continue
		}

		if isRetiredBuiltin("universal", kb.Builtin) {
			continue
		}

		log.Debug("Rebinding universal key", "builtin", kb.Builtin, "key", kb.Key)

		var key *key.Binding

		switch kb.Builtin {
		case "up":
			key = &Keys.Up
		case "down":
			key = &Keys.Down
		case "firstLine":
			key = &Keys.FirstLine
		case "lastLine":
			key = &Keys.LastLine
		case "togglePreview":
			key = &Keys.TogglePreview
		case "togglePreviewPosition":
			key = &Keys.TogglePreviewPosition
		case "openGithub":
			key = &Keys.OpenGithub
		case "refresh":
			key = &Keys.Refresh
		case "refreshAll":
			key = &Keys.RefreshAll
		case "pageDown":
			key = &Keys.PageDown
		case "pageUp":
			key = &Keys.PageUp
		case "nextSection":
			key = &Keys.NextSection
		case "prevSection":
			key = &Keys.PrevSection
		case "search":
			key = &Keys.Search
		case "copyurl":
			key = &Keys.CopyUrl
		case "copyNumber":
			key = &Keys.CopyNumber
		case "copyTitle":
			key = &Keys.CopyTitle
		case "help":
			key = &Keys.Help
		case "quit":
			key = &Keys.Quit
		default:
			return fmt.Errorf("unknown built-in universal key: '%s'", kb.Builtin)
		}

		helpDesc := key.Help().Desc
		if kb.Name != "" {
			helpDesc = kb.Name
		} else if kb.Command != "" {
			helpDesc = kb.Command
		}
		applyRebind(key, kb, helpDesc)
	}

	return nil
}
