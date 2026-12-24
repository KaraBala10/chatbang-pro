package session

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/fatih/color"
)

// screen replays terminal output the way a terminal of the given height shows
// it, scrollback included. Colors and fonts are part of the result.
func screen(t *testing.T, out string, height int) string {
	t.Helper()
	type cell struct {
		r     rune
		style string
	}
	lines, row, col, style := [][]cell{{}}, 0, 0, ""
	for i, r := 0, []rune(out); i < len(r); i++ {
		switch {
		case r[i] == '\n':
			row, col = row+1, 0
			if row == len(lines) {
				lines = append(lines, nil)
			}
		case r[i] == '\r':
			col = 0
		case r[i] == '\x1b':
			j := i + 2
			for ; r[j] < '@' || r[j] > '~'; j++ {
			}
			seq := string(r[i+2 : j+1])
			switch n := 0; {
			case seq[len(seq)-1] == 'A':
				fmt.Sscanf(seq, "%dA", &n)
				row -= n
				if row < 0 || len(lines)-row > height {
					t.Fatalf("cursor left the screen")
				}
			case seq == "J":
				lines = lines[:row+1]
				lines[row] = lines[row][:min(col, len(lines[row]))]
			case seq == "0m":
				style = ""
			case seq[len(seq)-1] == 'm':
				style += seq
			case seq[0] == '?':
			default:
				t.Fatalf("unexpected sequence %q", seq)
			}
			i = j
		default:
			if col != len(lines[row]) {
				t.Fatalf("overwriting text at %d,%d", row, col)
			}
			lines[row] = append(lines[row], cell{r[i], style})
			col++
		}
	}
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		was := ""
		for _, c := range l {
			if c.style != was {
				b.WriteString("<" + c.style + ">")
				was = c.style
			}
			b.WriteRune(c.r)
		}
	}
	return b.String()
}

func manualPrinter(out io.Writer, height int) *livePrinter {
	l := newLivePrinter(out, 60, height, renderTerminalMarkdown)
	l.manual = true
	return l
}

const liveReply = "## عنوان Title\n\nA **bold** word and `code`.\n\n1. One\n   - nested\n\n2. Two\n\n```go\nfunc main() {\n\n\tprintln(1)\n}\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n> quote\n\nLast paragraph, long enough to be previewed on a single line while it is still being written."

func TestLivePrinterEndsLikeTheWholeReply(t *testing.T) {
	defer func(was bool) { color.NoColor = was }(color.NoColor)
	for _, plain := range []bool{true, false} {
		color.NoColor = plain
		testEndsLikeTheWholeReply(t)
	}
}

func testEndsLikeTheWholeReply(t *testing.T) {
	t.Helper()
	long := liveReply + "\n\n```go\n" + strings.Repeat("x := 1 // a line of code that is quite a bit wider than the screen is\n", 30) + "```\n\nThe end, **with bold text that runs over the end of its line and on**."
	for _, reply := range []string{liveReply, long} {
		whole := replyOpen + "\n" + renderTerminalMarkdown(reply) + "\n" + replyClose + "\n"
		for _, height := range []int{8, 24} {
			want := screen(t, whole, height)
			steps := []int{1, 5, 40, 120}
			if reply == long { // rendering it thousands of times takes minutes
				steps = []int{37, 120}
			}
			for _, step := range steps {
				var out strings.Builder
				l := manualPrinter(&out, height)
				r := []rune(reply)
				for i := step; i < len(r); i += step {
					l.update("m", string(r[:i]), false)
					l.frame()
				}
				l.finish(reply + "\n")
				l.update("m", reply+" too late", false)
				l.finish("")
				if got := screen(t, out.String(), height); got != want {
					t.Fatalf("height %d step %d:\n%s\nwant:\n%s", height, step, got, want)
				}
			}
		}
	}
}

func TestLivePrinterTypesGradually(t *testing.T) {
	var out strings.Builder
	l := manualPrinter(&out, 24)
	l.update("m", "Some **bold words** here", false)
	sizes := map[int]bool{}
	for range 40 {
		l.frame()
		sizes[l.shown] = true
		if got := screen(t, out.String(), 24); strings.Contains(got, "*") {
			t.Fatalf("markup visible: %q", got)
		}
	}
	if len(sizes) < 5 || l.shown != len(l.text) {
		t.Fatalf("revealed in %d steps, %d of %d", len(sizes), l.shown, len(l.text))
	}
}

func TestPresentable(t *testing.T) {
	for in, want := range map[string]string{
		"a **bo":                   "a **bo**",
		"a **":                     "a",
		"use `co":                  "use `co`",
		"see [the do":              "see the do",
		"see [docs](https://x.y/z": "see docs",
		"see [docs](https://x.y)":  "see [docs](https://x.y)",
		"text\n-":                  "text",
		"text\n## ":                "text",
		"| a | b |\n|--":           "",
		"| a |\n|---|\n| 1":        "| a |\n|---|\n| 1",
		"```go\nx := 1":            "```go\nx := 1\n```",
		"```go\nx := 1\n``":        "```go\nx := 1\n```",
		"```go\nx := 1\n```":       "```go\nx := 1\n```",
	} {
		if got := presentable(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestLivePrinterCompletesACutStream(t *testing.T) {
	var out strings.Builder
	l := manualPrinter(&out, 24)
	l.update("m", "First one.\n\nSecond [link](https://go.dev) is cut he", false)
	l.frame()
	l.finish("**First** one.\n\nSecond [link](https://go.dev) is cut here.\n\nThird.\n[file] /tmp/a.txt\n")
	got := screen(t, out.String(), 24)
	want := "<<<chatbang-pro\nFirst one.\n\nSecond [link](https://go.dev) is cut here.\n\nThird.\n[file] /tmp/a.txt\n>>>\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestLivePrinterStaysQuiet(t *testing.T) {
	var out strings.Builder
	l := manualPrinter(&out, 24)
	l.update("m", "Thinking", false)
	l.update("m", `{"size":"1024x1024","n":1`, false)
	if l.active() || l.finish("reply") || out.Len() != 0 {
		t.Fatalf("printed %q", out.String())
	}
	var none *livePrinter
	if none.active() || none.finish("x") {
		t.Fatal("nil printer")
	}
}

func TestMissingPart(t *testing.T) {
	for _, c := range []struct {
		have, reply, rest string
		ok                bool
	}{
		{"## A b", "## **A b**", "", true},
		{"one", "one two", " two", true},
		{"one", "**one**.", ".", true},
		{"one.", "**one**.", "", true},
		{"one two", "one", "", true},
		{"[x](https://a.b) and more text here", "[x](https://a.b?utm=c) and more text here", "", true},
		{"See [x](https://a.b)", "See [x](https://a.b?utm=c) now", " now", true},
		{"One.", "**One.** Two", "** Two", true},
		{"a\n```text\n2\n```", "a\n\n```plaintext\n2\n```", "", true},
		{"hello", "something else entirely", "", false},
	} {
		if rest, ok := missingPart(c.have, c.reply); rest != c.rest || ok != c.ok {
			t.Errorf("%q / %q: got %q %v", c.have, c.reply, rest, ok)
		}
	}
}

func TestSSEReaderPieces(t *testing.T) {
	msg := func(id, channel, text string) string {
		b, _ := json.Marshal(map[string]any{"v": map[string]any{"message": map[string]any{
			"id": id, "author": map[string]any{"role": "assistant"}, "recipient": "all", "channel": channel,
			"content": map[string]any{"content_type": "text", "parts": []string{text}}}}})
		return fmt.Sprintf("event: delta\ndata: %s\n\n", b)
	}
	raw := msg("c", "commentary", "Let me check.") + msg("f", "final", "مر") +
		"data: {\"p\":\"/message/content/parts/0\",\"o\":\"append\",\"v\":\"حبا\"}\n\ndata: {\"v\":\" \ue200cite\"}\n\ndata: {\"v\":\"x\ue201.\"}\n\n"
	var r sseReader
	seen := map[string]bool{}
	for i := range len(raw) {
		r.feed([]byte{raw[i]})
		if id, text, _ := r.visible(); text != "" {
			if id != "f" {
				t.Fatalf("showed %q of %s", text, id)
			}
			seen[text] = true
		}
	}
	for _, want := range []string{"مر", "مرحبا", "مرحبا ", "مرحبا ."} {
		if !seen[want] {
			t.Errorf("%q never shown; saw %v", want, seen)
		}
	}
	if len(seen) != 4 {
		t.Errorf("saw %v", seen)
	}
}

func TestWithoutWidgetTags(t *testing.T) {
	for in, want := range map[string]string{
		`<badge color="success"><icon name="check" size="xs" inline/> Created</badge>` + "\n\nDone": "Created\n\nDone",
		"Use `<div>` here, if a < b":               "Use `<div>` here, if a < b",
		"```html\n<p>x</p>\n```\n<badge>y</badge>": "```html\n<p>x</p>\n```\ny",
		`Hi <badge color="suc`:                     "Hi",
	} {
		if got := withoutWidgetTags(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestLivePrinterTrustsAWholeMessage(t *testing.T) {
	var out strings.Builder
	l := manualPrinter(&out, 24)
	l.update("m", "Done.\n\nLast words", true)
	for range 20 {
		l.frame()
	}
	if !strings.HasSuffix(screen(t, out.String(), 24), "Last words") {
		t.Fatalf("last paragraph not shown at once: %q", out.String())
	}
	l.finish("Completely different wording of the page\n[file] /tmp/a\n")
	if got, want := screen(t, out.String(), 24), "<<<chatbang-pro\nDone.\n\nLast words\n[file] /tmp/a\n>>>\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	var r sseReader
	r.feed([]byte("data: {\"v\":{\"message\":{\"id\":\"a\",\"author\":{\"role\":\"assistant\"},\"content\":{\"content_type\":\"text\",\"parts\":[\"hi\"]}}}}\n"))
	if _, _, whole := r.visible(); whole {
		t.Fatal("whole too early")
	}
	r.feed([]byte("data: {\"o\":\"patch\",\"v\":[{\"p\":\"/message/status\",\"o\":\"replace\",\"v\":\"finished_successfully\"}]}\n"))
	if _, text, whole := r.visible(); !whole || text != "hi" {
		t.Fatalf("got %q %v", text, whole)
	}
}
