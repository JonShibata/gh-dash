package prview

import (
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

func newTestModelForAction(t *testing.T) Model {
	t.Helper()
	cfg, err := config.ParseConfig(config.Location{
		ConfigFlag:       "../../../config/testdata/test-config.yml",
		SkipGlobalConfig: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	thm := theme.ParseTheme(&cfg)
	ctx := &context.ProgramContext{
		Config: &cfg,
		Theme:  thm,
		Styles: context.InitStyles(thm),
	}

	m := NewModel(ctx)
	m.ctx = ctx
	m.pr = &prrow.PullRequest{
		Ctx: ctx,
		Data: &prrow.Data{
			Primary:    &data.PullRequestData{},
			IsEnriched: true,
		},
	}
	return m
}

func TestIsTextInputBoxFocusedWhenCommenting(t *testing.T) {
	m := newTestModelForAction(t)
	cmd := m.SetIsCommenting(true)

	require.NotNil(t, cmd)
	require.True(
		t,
		m.IsTextInputBoxFocused(),
		"expected text input box focused when in commenting mode",
	)
}

func TestIsTextInputBoxFocusedWhenApproving(t *testing.T) {
	m := newTestModelForAction(t)
	cmd := m.SetIsApproving(true)

	require.NotNil(t, cmd)
	require.True(
		t,
		m.IsTextInputBoxFocused(),
		"expected text input box focused when in approving mode",
	)
}

func TestIsTextInputBoxFocusedWhenAssigning(t *testing.T) {
	m := newTestModelForAction(t)
	cmd := m.SetIsAssigning(true)

	require.NotNil(t, cmd)
	require.True(
		t,
		m.IsTextInputBoxFocused(),
		"expected text input box focused when in assigning mode",
	)
}

func TestIsTextInputBoxFocusedWhenUnassigning(t *testing.T) {
	m := newTestModelForAction(t)
	cmd := m.SetIsUnassigning(true)

	require.NotNil(t, cmd)
	require.True(
		t,
		m.IsTextInputBoxFocused(),
		"expected text input box focused when in unassigning mode",
	)
}

func TestUpdateHandlesSidebarTabNavigation(t *testing.T) {
	t.Run("prev sidebar tab", func(t *testing.T) {
		m := newTestModelForAction(t)
		// Move to a non-first tab first
		m.carousel.MoveRight()
		initialTab := m.carousel.SelectedItem()

		msg := tea.KeyPressMsg{Text: "["}
		m, _ = m.Update(msg)

		require.NotEqual(t, initialTab, m.carousel.SelectedItem(),
			"carousel should have moved to previous tab")
	})

	t.Run("next sidebar tab", func(t *testing.T) {
		m := newTestModelForAction(t)
		initialTab := m.carousel.SelectedItem()

		msg := tea.KeyPressMsg{Text: "]"}
		m, _ = m.Update(msg)

		require.NotEqual(t, initialTab, m.carousel.SelectedItem(),
			"carousel should have moved to next tab")
	})
}

func TestIsTextInputBoxFocusedWhenLabeling(t *testing.T) {
	m := newTestModelForAction(t)
	cmd := m.SetIsLabeling(true)

	require.NotNil(t, cmd)
	require.True(
		t,
		m.IsTextInputBoxFocused(),
		"expected text input box focused when in labeling mode",
	)
}

func TestGetIsLabeling(t *testing.T) {
	t.Run("returns false initially", func(t *testing.T) {
		m := newTestModelForAction(t)
		require.False(t, m.GetIsLabeling(), "expected GetIsLabeling to return false initially")
	})

	t.Run("returns true when labeling", func(t *testing.T) {
		m := newTestModelForAction(t)
		cmd := m.SetIsLabeling(true)
		require.NotNil(t, cmd)
		require.True(t, m.GetIsLabeling(), "expected GetIsLabeling to return true when labeling")
	})
}

func TestSetIsLabelingWithNilPR(t *testing.T) {
	m := newTestModelForAction(t)
	m.pr = nil

	cmd := m.SetIsLabeling(true)

	require.Nil(t, cmd, "expected nil command when PR is nil")
}

// SetIsReplyingToReview must be a no-op when there is no eligible thread,
// so the keypress doesn't open an empty editor with no submit target.
func TestSetIsReplyingToReviewNoThreadsIsNoOp(t *testing.T) {
	m := newTestModelForAction(t)
	cmd := m.SetIsReplyingToReview(true)
	require.Nil(t, cmd, "expected nil cmd when there are no review threads")
	require.False(t, m.GetIsReplyingToReview(), "editor should not enter reply mode without a target")
}

// pickReplyTarget targets whatever thread the activity-tab cursor is
// pointing at. The cursor walks all threads (resolved and unresolved) so
// z can toggle resolve/unresolve. allThreads() orders them oldest-first
// to match the rendered activity body (top-to-bottom = old-to-new), so
// the default cursor (idx 0) lands on the topmost/oldest thread and
// MoveThreadCursor(1) — the "next review thread" (n) action — moves DOWN
// the page to the newer one. The threads are appended in the opposite of
// their chronological order here to prove allThreads() sorts by time, not
// by GraphQL array position.
func TestPickReplyTargetUsesCursor(t *testing.T) {
	m := newTestModelForAction(t)
	enriched := data.EnrichedPullRequestData{}
	mkThread := func(id int, resolved bool, created time.Time) data.ReviewThread {
		return data.ReviewThread{
			Id:         fmt.Sprintf("thread-%d", id),
			IsResolved: resolved,
			Comments: data.ReviewComments{Nodes: []data.ReviewComment{
				{DatabaseId: id, CreatedAt: created},
			}},
		}
	}
	older := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	enriched.ReviewThreads.Nodes = append(enriched.ReviewThreads.Nodes,
		mkThread(222, true, newer),  // newer — rendered at the top
		mkThread(111, false, older), // older — rendered lower on the page
	)
	m.pr.Data.Enriched = enriched
	m.pr.Data.IsEnriched = true
	buildActivity(t, &m)

	// Default cursor (idx 0) targets the newest/topmost thread.
	require.Equal(t, 222, m.pickReplyTarget())

	// "next review thread" (n / +1) moves DOWN the page to the older thread.
	m.MoveThreadCursor(1)
	require.Equal(t, 111, m.pickReplyTarget())
}
