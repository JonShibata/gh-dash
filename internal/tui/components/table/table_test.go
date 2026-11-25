package table

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/constants"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

func newTable(t *testing.T, rows []Row) (Model, *context.ProgramContext) {
	t.Helper()
	cfg, err := config.ParseConfig(config.Location{
		ConfigFlag:       "../../../config/testdata/test-config.yml",
		SkipGlobalConfig: true,
	})
	require.NoError(t, err)
	ctx := &context.ProgramContext{Config: &cfg}
	ctx.Theme = theme.ParseTheme(ctx.Config)
	ctx.Styles = context.InitStyles(ctx.Theme)

	width := 20
	m := NewModel(*ctx,
		constants.Dimensions{Width: 80, Height: 10},
		time.Now(), time.Now(),
		[]Column{{Title: "Title", Grow: boolPtr(true)}, {Title: "N", Width: &width}},
		rows, "PR", nil, "loading", false,
	)
	m.SyncViewPortContent()
	return m, ctx
}

func boolPtr(b bool) *bool { return &b }

func rows(n int) []Row {
	out := make([]Row, n)
	for i := range out {
		out[i] = Row{"title " + strings.Repeat("x", i), "1"}
	}
	return out
}

func TestSyncSkipsWorkWhenNothingChanged(t *testing.T) {
	m, ctx := newTable(t, rows(5))
	base := m.renders
	require.Equal(t, 1, base)

	// What the program does after every message.
	for range 50 {
		m.UpdateProgramContext(ctx)
		m.SyncViewPortContent()
	}
	require.Equal(t, base, m.renders, "unchanged inputs must not re-render the rows")
}

func TestSyncRebuildsWhenAnInputChanges(t *testing.T) {
	for name, change := range map[string]func(m *Model, ctx *context.ProgramContext){
		"rows replaced": func(m *Model, _ *context.ProgramContext) { m.SetRows(rows(6)) },
		"cell edited":   func(m *Model, _ *context.ProgramContext) { m.Rows[0][0] = "changed" },
		"rows cleared":  func(m *Model, _ *context.ProgramContext) { m.Rows = nil },
		"cursor moved":  func(m *Model, _ *context.ProgramContext) { m.rowsViewport.SetCurrItem(2) },
		"dimensions": func(m *Model, _ *context.ProgramContext) {
			m.SetDimensions(constants.Dimensions{Width: 60, Height: 10})
		},
		"column hidden":  func(m *Model, _ *context.ProgramContext) { m.Columns[1].Hidden = boolPtr(true) },
		"column width":   func(m *Model, _ *context.ProgramContext) { w := 9; m.Columns[1].Width = &w },
		"column title":   func(m *Model, _ *context.ProgramContext) { m.Columns[0].Title = "Other" },
		"content height": func(m *Model, _ *context.ProgramContext) { m.ContentHeight = 3 },
		"config replaced": func(m *Model, ctx *context.ProgramContext) {
			c := *ctx.Config
			ctx.Config = &c
			m.UpdateProgramContext(ctx)
		},
		"compact toggled": func(m *Model, ctx *context.ProgramContext) {
			c := *ctx.Config
			c.Theme.Ui.Table.Compact = !c.Theme.Ui.Table.Compact
			ctx.Config = &c
			m.UpdateProgramContext(ctx)
		},
		"separator toggled": func(m *Model, ctx *context.ProgramContext) {
			c := *ctx.Config
			c.Theme.Ui.Table.ShowSeparator = !c.Theme.Ui.Table.ShowSeparator
			ctx.Config = &c
			m.UpdateProgramContext(ctx)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, ctx := newTable(t, rows(5))
			before := m.renders
			change(&m, ctx)
			m.SyncViewPortContent()
			require.Greater(t, m.renders, before, "a changed input must re-render")
		})
	}
}

func TestRepinnedCursorIsHighlightedByTheNextSync(t *testing.T) {
	// SetCurrItem does not sync by itself; the program's per-message sync
	// is what paints the new highlight, so it must still do so.
	m, _ := newTable(t, rows(5))
	m.SetCurrItem(3)
	require.Equal(t, 3, m.GetCurrItem())
	before := m.renders
	m.SyncViewPortContent()
	require.Equal(t, before+1, m.renders)
}
