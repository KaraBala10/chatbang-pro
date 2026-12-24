package prompt

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/mattn/go-runewidth"
)

const (
	prefix       = "> "
	continuation = "  "
	placeholder  = "Ask anything… (type exit to quit)"
	tabStop      = 4
)

// editor edits one question on the terminal. The text may have several lines;
// long lines wrap. The terminal must be in raw mode.
type editor struct {
	in     *keyReader
	out    io.Writer
	size   func() (width, height int)
	notice string // shown instead of an empty line on Ctrl+C

	text []rune
	pos  int // cursor, as an index into text

	history []string
	at      int    // entry being shown; len(history) is the new question
	draft   []rune // the new question while an entry is shown

	column    int // column to keep while moving up and down; -1 when unset
	cursorRow int // screen row of the cursor below the first row drawn
}

func newEditor(in *keyReader, out io.Writer, size func() (int, int), history []string) *editor {
	return &editor{in: in, out: out, size: size, history: history, at: len(history), column: -1}
}

// read returns the question once Enter is pressed, or io.EOF on Ctrl+D.
func (e *editor) read() (string, error) {
	e.draw()
	for {
		k, err := e.in.next()
		if err != nil {
			e.close()
			return "", err
		}
		if k.code != keyUp && k.code != keyDown {
			e.column = -1
		}
		switch k.code {
		case keyEnter:
			if e.pos == len(e.text) && e.pos > 0 && e.text[e.pos-1] == '\\' {
				e.text[e.pos-1] = '\n' // a line that ends in \ goes on
				break
			}
			e.close()
			return string(e.text), nil
		case keyInterrupt:
			if len(e.text) == 0 {
				e.erase()
				fmt.Fprint(e.out, e.notice+"\r\n")
			}
			e.set(nil)
			e.at = len(e.history)
		case keyEOF:
			if len(e.text) == 0 {
				e.close()
				return "", io.EOF
			}
			e.remove(e.pos, e.after(e.pos))
		case keyClear:
			fmt.Fprint(e.out, "\x1b[H\x1b[2J")
			e.cursorRow = 0
		default:
			e.handle(k)
		}
		if !e.in.pending() { // draw once for a burst of keys
			e.draw()
		}
	}
}

func (e *editor) handle(k key) {
	switch k.code {
	case keyText:
		e.insert(k.text)
	case keyNewLine:
		e.insert("\n")
	case keyLeft:
		e.pos = e.before(e.pos)
	case keyRight:
		e.pos = e.after(e.pos)
	case keyWordLeft:
		e.pos = e.wordLeft()
	case keyWordRight:
		e.pos = e.wordRight()
	case keyHome:
		e.pos = e.lineStart()
	case keyEnd:
		e.pos = e.lineEnd()
	case keyUp:
		if !e.vertical(-1) {
			e.recall(e.at - 1)
		}
	case keyDown:
		if !e.vertical(1) {
			e.recall(e.at + 1)
		}
	case keyBackspace:
		e.remove(e.backspaceStart(), e.pos)
	case keyDelete:
		e.remove(e.pos, e.after(e.pos))
	case keyDeleteWord:
		e.remove(e.wordLeft(), e.pos)
	case keyDeleteToStart:
		e.remove(e.lineStart(), e.pos)
	case keyDeleteToEnd:
		end := e.lineEnd()
		if end == e.pos {
			end = e.after(e.pos) // join with the next line
		}
		e.remove(e.pos, end)
	}
}

func (e *editor) set(text []rune) {
	e.text, e.pos = append([]rune(nil), text...), len(text)
}

func (e *editor) insert(s string) {
	add := []rune(s)
	e.text = append(e.text[:e.pos], append(add, e.text[e.pos:]...)...)
	e.pos += len(add)
}

func (e *editor) remove(from, to int) {
	e.text = append(e.text[:from], e.text[to:]...)
	e.pos = from
}

// recall shows an earlier question, or the unfinished one again.
func (e *editor) recall(at int) {
	if at < 0 || at > len(e.history) || at == e.at {
		return
	}
	if e.at == len(e.history) {
		e.draft = append([]rune(nil), e.text...)
	}
	e.at = at
	if at == len(e.history) {
		e.set(e.draft)
	} else {
		e.set([]rune(e.history[at]))
	}
}

// joined reports whether the character at i belongs to the one before it, like
// an Arabic vowel mark, a skin tone, or the parts of a family emoji.
func (e *editor) joined(i int) bool {
	if i <= 0 || i >= len(e.text) {
		return false
	}
	return attaches(e.text[i]) || e.text[i-1] == '\u200d'
}

func attaches(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me) || r == '\u200d' || (r >= 0x1F3FB && r <= 0x1F3FF)
}

func (e *editor) before(i int) int {
	if i > 0 {
		i--
	}
	for e.joined(i) {
		i--
	}
	return i
}

func (e *editor) after(i int) int {
	if i < len(e.text) {
		i++
	}
	for e.joined(i) {
		i++
	}
	return i
}

// backspaceStart takes back a vowel mark alone, but an emoji as a whole.
func (e *editor) backspaceStart() int {
	if e.pos == 0 {
		return 0
	}
	start := e.before(e.pos)
	if e.pos-start > 1 && unicode.IsLetter(e.text[start]) {
		return e.pos - 1
	}
	return start
}

func (e *editor) lineStart() int {
	i := e.pos
	for i > 0 && e.text[i-1] != '\n' {
		i--
	}
	return i
}

func (e *editor) lineEnd() int {
	i := e.pos
	for i < len(e.text) && e.text[i] != '\n' {
		i++
	}
	return i
}

func (e *editor) wordLeft() int {
	i := e.pos
	for i > 0 && unicode.IsSpace(e.text[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(e.text[i-1]) {
		i--
	}
	return i
}

func (e *editor) wordRight() int {
	i := e.pos
	for i < len(e.text) && unicode.IsSpace(e.text[i]) {
		i++
	}
	for i < len(e.text) && !unicode.IsSpace(e.text[i]) {
		i++
	}
	return i
}

func runeWidth(r rune) int {
	if attaches(r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	return runewidth.RuneWidth(r)
}

// row is one line on the screen.
type row struct {
	shown      string
	start, end int // the part of text it shows
}

// layout breaks text into screen rows and finds the cursor among them.
func (e *editor) layout(width int) (rows []row, cursorRow, cursorColumn int) {
	limit := max(width-1, len(prefix)+2) // a full last column makes terminals wrap
	var b strings.Builder
	b.WriteString(prefix)
	column, start := len(prefix), 0
	finish := func(end int) {
		rows = append(rows, row{b.String(), start, end})
		b.Reset()
		b.WriteString(continuation)
		column, start = len(continuation), end
	}
	for i, r := range e.text {
		w, shown := runeWidth(r), string(r)
		if r == '\t' {
			w = tabStop - (column-len(prefix))%tabStop
			shown = strings.Repeat(" ", w)
		}
		if r != '\n' && column+w > limit {
			finish(i)
		}
		if i == e.pos {
			cursorRow, cursorColumn = len(rows), column
		}
		if r == '\n' {
			finish(i)
			start = i + 1
			continue
		}
		b.WriteString(shown)
		column += w
	}
	if e.pos == len(e.text) {
		cursorRow, cursorColumn = len(rows), column
	}
	rows = append(rows, row{b.String(), start, len(e.text)})
	return rows, cursorRow, cursorColumn
}

// vertical moves the cursor one screen row. It reports false at the first and
// last row, where the arrow keys go through the history instead.
func (e *editor) vertical(step int) bool {
	width, _ := e.size()
	rows, at, column := e.layout(width)
	if at+step < 0 || at+step >= len(rows) {
		return false
	}
	if e.column < 0 {
		e.column = column
	}
	target := rows[at+step]
	e.pos = target.start
	for c := len(prefix); e.pos < target.end; {
		next := e.after(e.pos)
		for _, r := range e.text[e.pos:next] {
			if r == '\t' {
				c += tabStop - (c-len(prefix))%tabStop
			} else {
				c += runeWidth(r)
			}
		}
		if c > e.column || (next == target.end && at+step < len(rows)-1 && e.text[target.end] != '\n') {
			break // the end of a wrapped row is the start of the next
		}
		e.pos = next
	}
	return true
}

func (e *editor) erase() {
	if e.cursorRow > 0 {
		fmt.Fprintf(e.out, "\x1b[%dA", e.cursorRow)
	}
	fmt.Fprint(e.out, "\r\x1b[J")
	e.cursorRow = 0
}

func (e *editor) draw() {
	width, height := e.size()
	rows, at, column := e.layout(width)
	if len(e.text) == 0 {
		hint := []rune(placeholder)
		rows[0].shown += "\x1b[2m" + string(hint[:min(len(hint), max(width-1-len(prefix), 0))]) + "\x1b[0m"
	}
	// Text taller than the screen: keep the part around the cursor in view.
	if limit := max(height-1, 1); len(rows) > limit {
		top := min(max(at-limit/2, 0), len(rows)-limit)
		rows, at = rows[top:top+limit], at-top
	}
	var b strings.Builder
	b.WriteString("\x1b[?2026h")
	if e.cursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.cursorRow)
	}
	b.WriteString("\r\x1b[J")
	for i, r := range rows {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(r.shown)
	}
	if up := len(rows) - 1 - at; up > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", up)
	}
	b.WriteString("\r")
	if column > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", column)
	}
	b.WriteString("\x1b[?2026l")
	fmt.Fprint(e.out, b.String())
	e.cursorRow = at
}

// close leaves the complete question on the screen and goes to the next line.
func (e *editor) close() {
	width, _ := e.size()
	rows, _, _ := e.layout(width)
	e.erase()
	for _, r := range rows {
		fmt.Fprint(e.out, r.shown+"\r\n")
	}
}
