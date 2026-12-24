package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadLineFromKeepsEveryLine(t *testing.T) {
	long := strings.Repeat("x", 200_000)
	r := bufio.NewReader(strings.NewReader("one\r\ntwo\n" + long + "\nlast"))
	for _, want := range []string{"one", "two", long, "last"} {
		got, err := readLineFrom(r)
		if err != nil || got != want {
			t.Fatalf("got %.20q err=%v, want %.20q", got, err, want)
		}
	}
	if _, err := readLineFrom(r); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want EOF", err)
	}
}

// fakeTerminal shows output the way a terminal does. Marks without a width stay
// with the character before them.
type fakeTerminal struct {
	t             *testing.T
	width, height int
	lines         [][]string
	row, col      int
}

func (f *fakeTerminal) Write(p []byte) (int, error) {
	r := []rune(string(p))
	for i := 0; i < len(r); i++ {
		switch r[i] {
		case '\r':
			f.col = 0
		case '\n':
			f.row++
		case '\x1b':
			j := i + 2
			for r[j] < '@' || r[j] > '~' {
				j++
			}
			seq, n := string(r[i+2:j+1]), 1
			fmt.Sscanf(seq, "%d", &n)
			switch seq[len(seq)-1] {
			case 'A':
				f.row -= n
				if f.row < 0 || len(f.lines)-f.row > f.height {
					f.t.Fatal("cursor left the screen")
				}
			case 'C':
				f.col += n
				if f.col >= f.width {
					f.t.Fatal("cursor beyond the edge")
				}
			case 'J':
				f.lines = f.lines[:min(f.row+1, len(f.lines))]
				if f.row < len(f.lines) {
					f.lines[f.row] = f.lines[f.row][:min(f.col, len(f.lines[f.row]))]
				}
			case 'm', 'h', 'l':
			default:
				f.t.Fatalf("unexpected sequence %q", seq)
			}
			i = j
		default:
			for len(f.lines) <= f.row {
				f.lines = append(f.lines, nil)
			}
			line := f.lines[f.row]
			if w := runeWidth(r[i]); w == 0 {
				line[len(line)-1] += string(r[i])
			} else {
				if f.col != len(line) || f.col+w >= f.width {
					f.t.Fatalf("wrote at column %d of a line with %d", f.col, len(line))
				}
				line = append(line, string(r[i]))
				for range w - 1 {
					line = append(line, "")
				}
				f.col += w
			}
			f.lines[f.row] = line
		}
	}
	return len(p), nil
}

func (f *fakeTerminal) String() string {
	var out []string
	for _, l := range f.lines {
		out = append(out, strings.TrimRight(strings.Join(l, ""), " "))
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

func typed(input string) *keyReader {
	r := strings.NewReader(input)
	return &keyReader{in: r, ready: func(bool) bool { return r.Len() > 0 }}
}

func ask(t *testing.T, input string, history ...string) (string, *fakeTerminal, error) {
	t.Helper()
	term := &fakeTerminal{t: t, width: 40, height: 10}
	e := newEditor(typed(input), term, func() (int, int) { return 40, 10 }, history)
	got, err := e.read()
	return got, term, err
}

const (
	up, down, right, left = "\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D"
	home, end, del        = "\x1b[H", "\x1b[F", "\x1b[3~"
	ctrlLeft, ctrlRight   = "\x1b[1;5D", "\x1b[1;5C"
	bs, enter             = "\x7f", "\r"
)

func TestEditing(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"insert in the middle":    {"helo" + left + "l" + enter, "hello"},
		"home and end":            {"bc" + home + "a" + end + "d" + enter, "abcd"},
		"delete forward":          {"abc" + home + del + enter, "bc"},
		"words":                   {"one two three" + ctrlLeft + ctrlLeft + "X" + ctrlRight + "Y" + enter, "one XtwoY three"},
		"delete word":             {"one two\x17three" + enter, "one three"},
		"alt backspace":           {"one two\x1b\x7f" + enter, "one "},
		"to start and end":        {"abcdef" + left + left + "\x15" + right + "\x0b" + enter, "e"},
		"alt enter":               {"a\x1b\rb" + enter, "a\nb"},
		"ctrl j":                  {"a\nb" + enter, "a\nb"},
		"backslash":               {"a\\" + enter + "b" + enter, "a\nb"},
		"shift enter":             {"a\x1b[13;2ub" + enter, "a\nb"},
		"paste":                   {"x\x1b[200~l1\r\nl2\rl3\x03\x1b[A\n\x1b[201~y" + enter, "xl1\nl2\nl3[Ay"},
		"ctrl c clears":           {"wrong\x03right" + enter, "right"},
		"ctrl d deletes":          {"ab" + home + "\x04" + enter, "b"},
		"arabic":                  {"مرحا" + left + "ب" + enter, "مرحبا"},
		"arabic mark":             {"بَ" + bs + enter, "ب"},
		"move over a marked":      {"بَت" + left + left + "x" + enter, "xبَت"},
		"emoji":                   {"a👨‍👩‍👧b" + left + bs + enter, "ab"},
		"skin tone":               {"👍🏽" + bs + "x" + enter, "x"},
		"unknown keys":            {"a\x1b[15~\x1b[5~\x1bOP\x00b" + enter, "ab"},
		"up and down in the text": {"abcd\nef\nghij" + up + "X" + up + "Y" + down + down + "Z" + enter, "abcYd\nefX\nghijZ"},
	} {
		got, _, err := ask(t, c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q err=%v, want %q", name, got, err, c.want)
		}
	}
}

func TestEndOfInput(t *testing.T) {
	if _, _, err := ask(t, "\x04"); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
}

func TestEscapeKeyAlone(t *testing.T) {
	r := strings.NewReader("a\x1bb\r")
	keys := &keyReader{in: r, ready: func(wait bool) bool { return !wait }}
	e := newEditor(keys, io.Discard, func() (int, int) { return 40, 10 }, nil)
	if got, err := e.read(); err != nil || got != "ab" {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestHistoryKeys(t *testing.T) {
	past := []string{"first", "second\nline"}
	for name, c := range map[string]struct{ in, want string }{
		"last":           {up + enter, "second\nline"},
		"older":          {up + up + up + enter, "first"}, // one of them moves within the entry
		"stays at first": {up + up + up + up + up + enter, "first"},
		"back to draft":  {"new" + up + up + up + down + down + down + "!" + enter, "new!"},
		"edit a copy":    {up + up + up + "X" + enter, "firstX"},
	} {
		if got, _, err := ask(t, c.in, past...); err != nil || got != c.want {
			t.Errorf("%s: got %q err=%v, want %q", name, got, err, c.want)
		}
	}
	if past[0] != "first" {
		t.Fatal("history was changed")
	}
}

// Whatever is typed, the screen must look as if the text had been drawn once.
func TestScreenAlwaysMatches(t *testing.T) {
	keys := []string{"a", "كلمة ", "بَ", "漢", "👍🏽", "\t", "long words here ", "\n", "\x1b[200~p\nq\x1b[201~",
		up, down, left, left, right, ctrlLeft, ctrlRight, home, end, bs, bs, del, "\x17", "\x15", "\x0b"}
	rng := rand.New(rand.NewSource(1))
	for round := range 300 {
		width, height := 12+rng.Intn(40), 3+rng.Intn(10)
		size := func() (int, int) { return width, height }
		term := &fakeTerminal{t: t, width: width, height: height}
		e := newEditor(nil, term, size, []string{"قديم", strings.Repeat("older ", 30)})
		var log []string
		e.draw()
		for range 60 {
			k := keys[rng.Intn(len(keys))]
			log = append(log, k)
			in := typed(k)
			parsed, err := in.next()
			if err != nil {
				t.Fatal(err)
			}
			if parsed.code != keyUp && parsed.code != keyDown {
				e.column = -1
			}
			e.handle(parsed)
			e.draw()

			fresh := &fakeTerminal{t: t, width: width, height: height}
			f := newEditor(nil, fresh, size, nil)
			f.text, f.pos = e.text, e.pos
			f.draw()
			if term.String() != fresh.String() || term.row != fresh.row || term.col != fresh.col {
				t.Fatalf("round %d after %q:\n%s\n(%d,%d) want\n%s\n(%d,%d)", round, log, term, term.row, term.col, fresh, fresh.row, fresh.col)
			}
			if e.joined(e.pos) {
				t.Fatalf("cursor inside a character after %q", log)
			}
		}
	}
}

func TestSubmittedQuestionStaysOnScreen(t *testing.T) {
	_, term, _ := ask(t, "one\ntwo"+up+enter)
	if got := term.String(); got != "> one\n  two" || term.row != 2 || term.col != 0 {
		t.Fatalf("%q at %d,%d", got, term.row, term.col)
	}
}

func TestHistoryFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history")
	h := OpenHistory(path)
	for _, q := range []string{"one", "two\nlines \"q\"", "two\nlines \"q\"", " ", "سؤال"} {
		h.Add(q)
	}
	want := []string{"one", "two\nlines \"q\"", "سؤال"}
	if got := OpenHistory(path).entries; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	for i := range 2*maxHistory + 5 {
		h.Add(fmt.Sprint(i))
	}
	if got := OpenHistory(path).entries; len(got) != maxHistory || got[maxHistory-1] != fmt.Sprint(2*maxHistory+4) {
		t.Fatalf("%d entries", len(got))
	}
	if data, _ := os.ReadFile(path); strings.Count(string(data), "\n") != maxHistory {
		t.Fatal("file was not trimmed")
	}
	private := OpenHistory("")
	private.Add("secret")
	if len(private.entries) != 1 {
		t.Fatal("not remembered until exit")
	}
}
