package keys

import (
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
)

// Lowercase r is refresh in every view, so the review-thread reply must not
// take it. R replies and ctrl+r replies and resolves. R no longer refreshes all.
func TestReviewThreadKeysLeaveRefreshAlone(t *testing.T) {
	r := tea.KeyPressMsg{Code: 'r', Text: "r"}
	shiftR := tea.KeyPressMsg{Code: 'R', Text: "R", Mod: tea.ModShift}
	ctrlR := tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}

	tests := []struct {
		name    string
		binding key.Binding
		msg     tea.KeyPressMsg
		want    bool
	}{
		{"r refreshes", Keys.Refresh, r, true},
		{"R does not refresh all", Keys.RefreshAll, shiftR, false},
		{"r does not reply", PRKeys.ReviewThreadReply, r, false},
		{"R replies", PRKeys.ReviewThreadReply, shiftR, true},
		{"r does not reply and resolve", PRKeys.ReviewThreadReplyResolve, r, false},
		{"R does not reply and resolve", PRKeys.ReviewThreadReplyResolve, shiftR, false},
		{"ctrl+r replies and resolves", PRKeys.ReviewThreadReplyResolve, ctrlR, true},
		{"ctrl+r does not refresh", Keys.Refresh, ctrlR, false},
		{"ctrl+r does not reply", PRKeys.ReviewThreadReply, ctrlR, false},
	}
	for _, tc := range tests {
		if got := key.Matches(tc.msg, tc.binding); got != tc.want {
			t.Errorf("%s: Matches = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRefreshAllHasNoDefaultKeyAndStaysOutOfHelp(t *testing.T) {
	if Keys.RefreshAll.Enabled() {
		t.Error("refreshAll should have no default key")
	}
	if Keys.RefreshAll.Help().Key != "" {
		t.Errorf("refreshAll help key = %q, want empty", Keys.RefreshAll.Help().Key)
	}
}

// One key closes an open item and reopens a closed one; ready and draft share W.
func TestToggleKeys(t *testing.T) {
	press := func(s string) tea.KeyPressMsg { return tea.KeyPressMsg{Code: rune(s[0]), Text: s} }

	tests := []struct {
		name    string
		binding key.Binding
		key     string
		want    bool
	}{
		{"x closes or reopens a PR", PRKeys.Close, "x", true},
		{"X is free", PRKeys.Close, "X", false},
		{"x closes or reopens an issue", IssueKeys.Close, "x", true},
		{"X is free for issues", IssueKeys.Close, "X", false},
		{"z resolves a thread", PRKeys.ResolveThread, "z", true},
		{"x does not resolve a thread", PRKeys.ResolveThread, "x", false},
		{"W toggles ready", PRKeys.Ready, "W", true},
		{"B is free", PRKeys.Ready, "B", false},
		{"I is free", PRKeys.RequestReview, "I", false},
	}
	for _, tc := range tests {
		if got := key.Matches(press(tc.key), tc.binding); got != tc.want {
			t.Errorf("%s: Matches = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPreviewToggleSurvivesRequestReviewOnP(t *testing.T) {
	ctrlP := tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}
	p := tea.KeyPressMsg{Code: 'p', Text: "p"}

	if !key.Matches(ctrlP, Keys.TogglePreview) {
		t.Error("ctrl+p should toggle the preview")
	}
	if !key.Matches(p, PRKeys.RequestReview) {
		t.Error("p should request review")
	}
}

func helpKeys(view config.ViewType) []string {
	var got []string
	for _, group := range CreateKeyMapForView(view).FullHelp() {
		for _, b := range group {
			if b.Enabled() {
				got = append(got, b.Help().Key)
			}
		}
	}
	return got
}

func TestHelpListsPOnceInPRViewAndTogglePreviewKeepsCtrlP(t *testing.T) {
	count := func(keys []string, want string) int {
		n := 0
		for _, k := range keys {
			if k == want {
				n++
			}
		}
		return n
	}

	prs := helpKeys(config.PRsView)
	if n := count(prs, "p"); n != 1 {
		t.Errorf("PR view lists p %d times, want 1", n)
	}
	if n := count(prs, "ctrl+p"); n != 1 {
		t.Errorf("PR view lists ctrl+p %d times, want 1", n)
	}

	issues := helpKeys(config.IssuesView)
	if n := count(issues, "p/ctrl+p"); n != 1 {
		t.Errorf("issue view lists p/ctrl+p %d times, want 1", n)
	}
}

func TestHelpListsRInOnlyOnePlace(t *testing.T) {
	for _, view := range []config.ViewType{config.PRsView, config.IssuesView, config.NotificationsView} {
		n := 0
		for _, k := range helpKeys(view) {
			if k == "R" {
				n++
			}
		}
		want := 0
		if view == config.PRsView {
			want = 1
		}
		if n != want {
			t.Errorf("view %v lists R %d times, want %d", view, n, want)
		}
	}
}

func TestRetiredBuiltinsAreIgnoredNotFatal(t *testing.T) {
	err := Rebind(
		[]config.Keybinding{{Builtin: "redraw", Key: "ctrl+l"}},
		[]config.Keybinding{{Builtin: "reopen", Key: "Z"}},
		[]config.Keybinding{
			{Builtin: "markDraft", Key: "Z"},
			{Builtin: "reopen", Key: "Z"},
			{Builtin: "copilotReview", Key: "Z"},
		},
		nil, nil,
	)
	if err != nil {
		t.Fatalf("retired builtins should be ignored, got %v", err)
	}
	if key.Matches(tea.KeyPressMsg{Code: 'Z', Text: "Z"}, PRKeys.Close) {
		t.Error("a retired builtin must not rebind the close key")
	}
}
