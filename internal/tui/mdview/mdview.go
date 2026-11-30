// Package mdview is a terminal viewer for one local markdown file. It renders the
// file as the PR sidebar does and adds the numbered image hints.
package mdview

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prview"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/markdown"
)

const (
	pollInterval = 500 * time.Millisecond
	// bgTimeout is how long to wait for the terminal's background colour reply.
	bgTimeout = time.Second
	sidePad   = 2
	// barWidth is the scrollbar column on the right edge.
	barWidth = 1
	// kitty graphics: delete every image placement the viewer left on screen.
	kittyClearImages = "\x1b_Ga=d,d=A\x1b\\"
)

var htmlCommentRe = regexp.MustCompile("(?U)<!--(.|[[:space:]])*-->")

type pollMsg struct{}

type bgTimeoutMsg struct{}

type viewerClosedMsg struct{ err error }

// Model is the bubbletea model for the viewer.
type Model struct {
	path string
	repo string

	vp            viewport.Model
	width, height int

	hints   []prview.ImageHint
	pending string
	status  string

	stamp fileStamp
	// styled is true once the markdown style (dark or light) is chosen.
	styled bool
}

type fileStamp struct {
	mod  time.Time
	size int64
}

// New returns a viewer for path. repo is "owner/name" and signs github.com
// attachment URLs; it may be empty.
func New(path, repo string) Model {
	return Model{
		path: path,
		repo: repo,
		vp:   viewport.New(viewport.WithWidth(0), viewport.WithHeight(0)),
	}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(
		tick(),
		tea.RequestBackgroundColor,
		tea.Tick(bgTimeout, func(time.Time) tea.Msg { return bgTimeoutMsg{} }),
	)
}

// setStyle picks the markdown style once and renders. Later calls do nothing.
func (m *Model) setStyle(dark bool) {
	if m.styled {
		return
	}
	markdown.InitializeMarkdownStyle(dark)
	m.styled = true
	m.reload()
}

func tick() tea.Cmd {
	return tea.Tick(pollInterval, func(time.Time) tea.Msg { return pollMsg{} })
}

func (m *Model) stampNow() (fileStamp, error) {
	fi, err := os.Stat(m.path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{mod: fi.ModTime(), size: fi.Size()}, nil
}

// reload reads the file, builds the hints and renders it, keeping the scroll position.
func (m *Model) reload() {
	if m.width == 0 || !m.styled {
		return
	}
	stamp, err := m.stampNow()
	data, rerr := os.ReadFile(m.path)
	if err != nil || rerr != nil {
		m.status = fmt.Sprintf("cannot read %s", m.path)
		return
	}
	m.stamp = stamp

	body := strings.TrimSpace(htmlCommentRe.ReplaceAllString(string(data), ""))
	m.hints = prview.ExtractImages([]string{body})
	urlToHint := make(map[string]string, len(m.hints))
	for _, h := range m.hints {
		urlToHint[h.URL] = h.Label
	}
	body = prview.RewriteBodyWithHints(body, urlToHint)

	rendered, err := markdown.Render(m.vp.Width()-2*sidePad, body)
	if err != nil {
		m.status = fmt.Sprintf("render failed: %v", err)
		return
	}
	pad := lipgloss.NewStyle().PaddingLeft(sidePad)
	offset := m.vp.YOffset()
	m.vp.SetContent(pad.Render(rendered))
	m.vp.SetYOffset(offset)
}

func (m *Model) resize(w, h int) {
	m.width, m.height = w, h
	m.vp.SetWidth(max(w-barWidth, 1))
	m.vp.SetHeight(max(h-1, 1))
	m.reload()
}

// localPath turns an image reference into a file path, or "" for a remote URL.
func (m Model) localPath(ref string) string {
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return ""
	}
	ref = strings.TrimPrefix(ref, "file://")
	if dec, err := url.PathUnescape(ref); err == nil {
		ref = dec
	}
	if !filepath.IsAbs(ref) {
		ref = filepath.Join(filepath.Dir(m.path), ref)
	}
	return ref
}

func viewImage(path string, cleanup bool) tea.Cmd {
	proc, err := prview.ViewImageProcess(path)
	if err != nil {
		return func() tea.Msg { return viewerClosedMsg{err: err} }
	}
	return tea.ExecProcess(proc, func(err error) tea.Msg {
		if cleanup {
			os.Remove(path)
		}
		return viewerClosedMsg{err: err}
	})
}

func (m *Model) openHint(h *prview.ImageHint) tea.Cmd {
	local := m.localPath(h.URL)
	if local == "" {
		m.status = "fetching image..."
		return prview.DownloadImageCmd(h.URL, m.repo)
	}
	if _, err := os.Stat(local); err != nil {
		m.status = fmt.Sprintf("image not found: %s", local)
		return nil
	}
	return viewImage(local, false)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
		return m, nil

	case tea.BackgroundColorMsg:
		m.setStyle(msg.IsDark())
		return m, nil

	case bgTimeoutMsg:
		m.setStyle(true)
		return m, nil

	case pollMsg:
		if st, err := m.stampNow(); err == nil && st != m.stamp {
			m.reload()
		}
		return m, tick()

	case prview.ImageReadyMsg:
		if msg.Err != nil {
			m.status = fmt.Sprintf("image fetch failed: %v", msg.Err)
			return m, nil
		}
		m.status = ""
		return m, viewImage(msg.Path, true)

	case viewerClosedMsg:
		if msg.err != nil {
			m.status = fmt.Sprintf("image viewer failed: %v", msg.err)
		}
		// kitten icat draws outside the text grid, so clear it and repaint.
		return m, tea.Batch(tea.Raw(kittyClearImages), tea.ClearScreen)

	case tea.KeyPressMsg:
		key := msg.String()
		pending, consumed, target := prview.MatchHintKey(m.hints, m.pending, key)
		m.pending = pending
		if consumed {
			m.status = ""
			if target != nil {
				return m, m.openHint(target)
			}
			return m, nil
		}
		m.status = ""
		switch key {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "j", "down", "enter":
			m.vp.ScrollDown(1)
		case "k", "up":
			m.vp.ScrollUp(1)
		case "space", "f", "pgdown":
			m.vp.PageDown()
		case "b", "pgup":
			m.vp.PageUp()
		case "d", "ctrl+d":
			m.vp.HalfPageDown()
		case "u", "ctrl+u":
			m.vp.HalfPageUp()
		case "g", "home":
			m.vp.GotoTop()
		case "G", "end":
			m.vp.GotoBottom()
		case "r":
			m.reload()
		}
		return m, nil
	}

	var cmd tea.Cmd
	m.vp, cmd = m.vp.Update(msg)
	return m, cmd
}

func (m Model) footer() string {
	faint := lipgloss.NewStyle().Faint(true)
	left := fmt.Sprintf("%s  %d%%", filepath.Base(m.path), int(m.vp.ScrollPercent()*100))
	switch {
	case m.status != "":
		left += "  " + m.status
	case m.pending != "":
		left += "  " + m.pending + "..."
	case len(m.hints) > 0:
		left += fmt.Sprintf("  %s opens image (%d)", hintRange(m.hints), len(m.hints))
	}
	return faint.MaxWidth(m.width).Render(left + "  q quit")
}

func hintRange(hints []prview.ImageHint) string {
	if len(hints) == 1 {
		return hints[0].Label
	}
	return hints[0].Label + ".." + hints[len(hints)-1].Label
}

func (m Model) View() tea.View {
	var v tea.View
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.width == 0 {
		return v
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top, m.vp.View(), m.scrollbar())
	v.Content = lipgloss.JoinVertical(lipgloss.Left, body, m.footer())
	return v
}

// scrollbar draws a track with a thumb sized to the visible share of the file. It is
// blank when the whole file fits on screen.
func (m Model) scrollbar() string {
	lines := scrollbarLines(m.vp.TotalLineCount(), m.vp.Height(), m.vp.ScrollPercent())
	faint := lipgloss.NewStyle().Faint(true)
	for i, l := range lines {
		if l != thumbGlyph {
			lines[i] = faint.Render(l)
		}
	}
	return strings.Join(lines, "\n")
}

const (
	thumbGlyph = "█"
	trackGlyph = "│"
)

// scrollbarLines returns one glyph per row for a bar of the given height.
// total is the content line count and frac is the scroll position from 0 to 1.
func scrollbarLines(total, height int, frac float64) []string {
	lines := make([]string, height)
	if total <= height || height <= 0 {
		for i := range lines {
			lines[i] = " "
		}
		return lines
	}
	thumb := max(1, height*height/total)
	top := int(frac*float64(height-thumb) + 0.5)
	for i := range lines {
		if i >= top && i < top+thumb {
			lines[i] = thumbGlyph
		} else {
			lines[i] = trackGlyph
		}
	}
	return lines
}
