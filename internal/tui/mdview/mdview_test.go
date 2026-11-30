package mdview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestReloadAddsHintsAndStripsComments(t *testing.T) {
	dir := t.TempDir()
	shot := filepath.Join(dir, "ss_01.png")
	md := filepath.Join(dir, "pr.md")
	body := "# Title\n\n<!-- screenshot: ss_01.png -->\n![shot](" + shot + ")\n\n" +
		"<details><summary>More</summary>\n\nhidden text\n\n</details>\n"
	if err := os.WriteFile(md, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	m := New(md, "")
	m.resize(80, 24)
	m.setStyle(true)

	if len(m.hints) != 1 || m.hints[0].Label != "1" {
		t.Fatalf("hints = %+v", m.hints)
	}
	out := ansi.Strip(m.vp.GetContent())
	for _, want := range []string{"[1]", "More", "hidden text"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "screenshot: ss_01") {
		t.Errorf("HTML comment leaked into output:\n%s", out)
	}
}

func TestLocalPath(t *testing.T) {
	m := New("/a/b/pr.md", "")
	cases := map[string]string{
		"https://x/y.png":   "",
		"/abs/ss.png":       "/abs/ss.png",
		"rel/ss.png":        "/a/b/rel/ss.png",
		"file:///abs/s.png": "/abs/s.png",
		"/abs/a%20b.png":    "/abs/a b.png",
	}
	for in, want := range cases {
		if got := m.localPath(in); got != want {
			t.Errorf("localPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrollbarLines(t *testing.T) {
	join := func(l []string) string { return strings.Join(l, "") }
	if got := join(scrollbarLines(10, 10, 0)); strings.TrimSpace(got) != "" {
		t.Errorf("content that fits should leave the bar blank, got %q", got)
	}
	// 40 lines in a 10-row view: a 2-row thumb.
	if got, want := join(scrollbarLines(40, 10, 0)), "██││││││││"; got != want {
		t.Errorf("top: got %q, want %q", got, want)
	}
	if got, want := join(scrollbarLines(40, 10, 1)), "││││││││██"; got != want {
		t.Errorf("bottom: got %q, want %q", got, want)
	}
	if got := join(scrollbarLines(1000, 10, 0.5)); strings.Count(got, "█") != 1 {
		t.Errorf("thumb must be at least one row, got %q", got)
	}
}

func TestViewKeepsBarOnRightEdge(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "pr.md")
	long := strings.Repeat("A line of text that is long enough to wrap around the narrow view.\n\n", 40)
	for name, body := range map[string]string{"long": long, "short": "# Short\n"} {
		if err := os.WriteFile(md, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		m := New(md, "")
		m.resize(50, 12)
		m.setStyle(true)
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) != 12 {
			t.Fatalf("%s: got %d rows, want 12", name, len(lines))
		}
		for i, l := range lines[:11] {
			if w := ansi.StringWidth(l); w != 50 {
				t.Errorf("%s: row %d is %d columns wide, want 50", name, i, w)
			}
			last := string([]rune(ansi.Strip(l))[49:])
			hasBar := last == thumbGlyph || last == trackGlyph
			if name == "long" && !hasBar {
				t.Errorf("long: row %d has no bar glyph in the last column: %q", i, last)
			}
			if name == "short" && hasBar {
				t.Errorf("short: row %d draws a bar although the file fits", i)
			}
		}
	}
}
