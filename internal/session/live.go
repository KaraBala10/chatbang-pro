package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	termtext "github.com/MichaelMure/go-term-text"
)

const (
	frameInterval = 33 * time.Millisecond
	// Text arrives in bursts. Showing this fraction of what is waiting with each
	// frame spreads a burst out until about the next one.
	revealFraction = 8
)

// livePrinter types a reply on the terminal while ChatGPT writes it.
//
// Finished paragraphs are printed for good. The one being written is drawn
// below them, fully formatted, and redrawn as it grows; only lines that change
// are touched.
type livePrinter struct {
	mu     sync.Mutex
	out    io.Writer
	render func(string) string
	width  int
	height int
	manual bool // tests draw the frames themselves

	id    string // message being shown
	text  string // everything received of it
	whole bool   // ChatGPT said the message is complete
	shown int    // bytes of text that are revealed

	source  string   // finished part of text that is printed
	printed string   // the same, rendered
	area    []string // lines drawn after it; the first continues its last line
	opened  bool
	running bool
	closed  bool
}

func newLivePrinter(out io.Writer, width, height int, render func(string) string) *livePrinter {
	return &livePrinter{out: out, width: width, height: height, render: render, area: []string{""}}
}

// update takes the text of a message as received so far; whole means it is all.
func (l *livePrinter) update(id, text string, whole bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || text == "" {
		return
	}
	if visibleAssistantText(text) == "" || strings.HasPrefix(strings.TrimSpace(text), `{"`) {
		return // status words or the arguments of an image request
	}
	if id != l.id || !strings.HasPrefix(text, l.text[:l.shown]) {
		l.startOver()
	}
	l.id, l.text, l.whole = id, text, whole
	if !l.running && !l.manual {
		l.running = true
		go l.run()
	}
}

// startOver keeps what was printed and begins a new text below it.
func (l *livePrinter) startOver() {
	l.draw(l.printed, l.printed)
	if l.printed != "" {
		fmt.Fprint(l.out, "\n\n")
	}
	l.source, l.printed, l.shown = "", "", 0
}

func (l *livePrinter) run() {
	for {
		start := time.Now()
		if !l.frame() {
			return
		}
		// Long replies take longer to render; leave the processor half of the time.
		time.Sleep(max(frameInterval, time.Since(start)))
	}
}

// frame reveals a little more text. It reports false once the reply is closed.
func (l *livePrinter) frame() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	if waiting := utf8.RuneCountInString(l.text[l.shown:]); waiting > 0 {
		for range max(2, waiting/revealFraction) {
			_, size := utf8.DecodeRuneInString(l.text[l.shown:])
			l.shown += size
		}
		l.show(l.text[:l.shown], l.whole && l.shown == len(l.text))
	}
	return true
}

// show draws text; its finished part, or all of it when whole, stays for good.
func (l *livePrinter) show(text string, whole bool) bool {
	done, tail := finishedPart(text), ""
	if whole {
		done = strings.TrimRight(text, "\n")
	} else {
		tail = presentable(text[len(done):])
	}
	if len(done) < len(l.source) {
		done = l.source
	}
	stable := l.printed
	if done != l.source {
		stable = l.render(localSandboxLinks(done))
	}
	if !strings.HasPrefix(stable, l.printed) {
		return false // later text changed earlier formatting; wait for more
	}
	rendered := stable
	if tail != "" {
		rendered = l.render(localSandboxLinks(done + tail))
		if !strings.HasPrefix(rendered, stable) {
			rendered = stable
		}
	}
	l.draw(stable, rendered)
	l.source = done
	return true
}

// draw makes the screen show rendered, of which stable is final from now on.
func (l *livePrinter) draw(stable, rendered string) {
	if !l.opened {
		if rendered == "" {
			return
		}
		l.opened = true
		fmt.Fprintln(l.out, replyOpen)
	}
	final := strings.Split(stable[len(l.printed):], "\n")
	area := strings.Split(rendered[len(stable):], "\n")
	// The cursor cannot go back above the top of the screen, so of a very long
	// paragraph or code block only the end is drawn until it is finished.
	if limit := max(l.height-2, 4); len(area) > limit {
		area = append([]string{area[0]}, area[len(area)-limit+1:]...)
	}
	last := len(final) - 1
	lines := append(append([]string{}, final[:last]...), final[last]+area[0])
	lines = append(lines, area[1:]...)

	first := 0 // first line that differs from what is on the screen
	for first < len(lines) && first < len(l.area) && lines[first] == l.area[first] {
		first++
	}
	// Drafts are cut at the edge of the screen; final lines are not.
	for i, line := range final {
		if i < first && i > 0 && termtext.Len(line) > l.width {
			first = i
		}
	}

	if first < len(lines) || len(l.area) > len(lines) {
		var b strings.Builder
		b.WriteString("\x1b[?2026h") // show the change at once, where supported
		from := first
		if first == len(l.area) {
			b.WriteString("\n")
		} else {
			if first == len(lines) { // only lines to remove: rewrite the last one
				from--
			}
			if up := len(l.area) - 1 - from; up > 0 {
				fmt.Fprintf(&b, "\x1b[%dA", up)
			}
			b.WriteString("\r\x1b[J")
		}
		before := l.printed + strings.Join(lines[:from], "\n")
		b.WriteString(activeStyle(before))
		if from == 0 {
			b.WriteString(l.printed[strings.LastIndexByte(l.printed, '\n')+1:])
		}
		for i := from; i < len(lines); i++ {
			if i > from {
				b.WriteString("\n")
			}
			if i >= last && len(area) > 1 || i > last {
				b.WriteString("\x1b[?7l")
			}
			b.WriteString(lines[i])
		}
		b.WriteString("\x1b[0m\x1b[?7h\x1b[?2026l")
		fmt.Fprint(l.out, b.String())
	}
	l.printed, l.area = stable, area
}

var styleSequence = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// activeStyle returns the color and font codes in effect at the end of s.
func activeStyle(s string) string {
	active := ""
	for _, seq := range styleSequence.FindAllString(s, -1) {
		if seq == "\x1b[0m" || seq == "\x1b[m" {
			active = ""
		} else {
			active += seq
		}
	}
	return active
}

// active reports whether a part of the reply is on the screen already.
func (l *livePrinter) active() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opened
}

// finish prints what is missing of the reply and closes the block. It reports
// false, printing nothing, when the reply was not shown live at all.
func (l *livePrinter) finish(reply string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return l.opened
	}
	l.closed = true
	if !l.opened {
		return false
	}
	body, saved := splitSavedLines(reply)
	rest, ok := "", true
	if !l.whole {
		rest, ok = missingPart(l.text, body)
	}
	switch full := strings.TrimRight(l.text, "\n") + rest; {
	case ok:
		// What was received is complete, or the rest can be added to it.
		if !l.show(full, true) {
			l.draw(l.printed, l.printed)
			fmt.Fprint(l.out, "\n\n"+l.render(localSandboxLinks(full)))
		}
	case strings.TrimSpace(body) != "":
		l.startOver()
		l.draw(l.render(body), l.render(body))
	}
	for _, line := range saved {
		fmt.Fprint(l.out, "\n"+line)
	}
	fmt.Fprint(l.out, "\n"+replyClose+"\n")
	return true
}

var (
	openLink   = regexp.MustCompile(`!?\[([^\[\]\n]*)(?:\]\([^)\n]*|\])?$`)
	bareMarker = regexp.MustCompile(`^[ \t]*(?:[-*+>=|:_~ \t]*|#{1,6}|\d{1,3}[.)]?)[ \t]*$`)
)

// presentable makes a paragraph that is cut off in the middle of its markdown
// look the way it will when it is complete.
func presentable(tail string) string {
	var code codeFence
	for _, line := range strings.Split(tail, "\n") {
		code.contains(line)
	}
	if code != "" {
		if strings.HasSuffix(strings.TrimRight(tail, " "), "\n"+strings.Repeat(string(code[:1]), 1)) ||
			strings.HasSuffix(tail, "\n"+strings.Repeat(string(code[:1]), 2)) {
			tail = strings.TrimRight(tail, string(code[:1])) // a closing fence that is arriving
		}
		return strings.TrimRight(tail, "\n") + "\n" + string(code)
	}
	tail = strings.TrimRight(tail, " \t\n")
	if strings.HasSuffix(tail, "```") {
		return tail // the code block just ended
	}
	// A line that is only markup so far would be mistaken for something else.
	if i := strings.LastIndexByte(tail, '\n'); bareMarker.MatchString(tail[i+1:]) {
		tail = strings.TrimRight(tail[:i+1], "\n")
	}
	// A table is recognized by its second line and looks like noise before.
	block := strings.TrimLeft(tail, "\n")
	if start := strings.LastIndex("\n"+block, "\n|"); start >= 0 {
		lines := strings.Split(block, "\n")
		n := 0
		for n < len(lines) && strings.HasPrefix(lines[len(lines)-1-n], "|") {
			n++
		}
		if n > 0 && n < 3 {
			tail = strings.TrimRight(tail[:len(tail)-len(strings.Join(lines[len(lines)-n:], "\n"))], "\n")
		}
	}
	i := strings.LastIndexByte(tail, '\n') + 1
	head, line := tail[:i], tail[i:]
	line = strings.TrimRight(line, "*_`~ ")
	if strings.Count(line, "`")%2 == 1 {
		return head + line + "`"
	}
	line = openLink.ReplaceAllString(line, "$1")
	if strings.Count(line, "**")%2 == 1 {
		line += "**"
	}
	return head + line
}

// splitSavedLines separates the [image] and [file] lines from the reply.
func splitSavedLines(reply string) (body string, saved []string) {
	var text []string
	for _, line := range strings.Split(strings.TrimRight(reply, "\n"), "\n") {
		if strings.HasPrefix(line, "[image] ") || strings.HasPrefix(line, "[file] ") {
			saved = append(saved, line)
		} else {
			text = append(text, line)
		}
	}
	return strings.Join(text, "\n"), saved
}

var (
	linkTarget = regexp.MustCompile(`\]\([^)\s]*\)`)
	// Link targets and code block languages, which the page writes differently.
	notCompared = regexp.MustCompile("\\]\\([^)\\s]*\\)|(?m:^[ \\t]*(?:```|~~~)[^\\n]*$)")
)

// missingPart returns the end of reply that received does not have. Both hold
// the same words but not quite the same markdown (the page's copy adds emphasis
// and tags links), so only letters and digits of the text itself count.
// ok is false when they are different texts.
func missingPart(received, reply string) (rest string, ok bool) {
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	mask := func(s string) string {
		return notCompared.ReplaceAllStringFunc(s, func(m string) string { return strings.Repeat(" ", len(m)) })
	}
	masked := mask(received)
	tail := received // what follows the last word received
	if i := strings.LastIndexFunc(masked, word); i >= 0 {
		_, size := utf8.DecodeRuneInString(received[i:])
		tail = received[i+size:]
	}
	var have []rune
	for _, r := range masked {
		if word(r) {
			have = append(have, r)
		}
	}
	n := 0
	for i, r := range mask(reply) {
		if n == len(have) {
			rest = reply[i:]
			break
		}
		if !word(r) {
			continue
		}
		if r != have[n] {
			return "", false
		}
		n++
	}
	if strings.IndexFunc(mask(rest), word) < 0 {
		// Only the closing punctuation or emoji can be missing.
		plain := strings.NewReplacer("*", "", "_", "", "`", "", "~", "", "\n", "", " ", "")
		end, _ := strings.CutPrefix(plain.Replace(linkTarget.ReplaceAllString(rest, "")), plain.Replace(linkTarget.ReplaceAllString(tail, "")))
		return end, true
	}
	// Leave out the punctuation that was received as well.
	if strings.HasPrefix(tail, "](") {
		if target := linkTarget.FindStringIndex(rest); target != nil && target[0] == 0 {
			rest = rest[target[1]:]
			tail = tail[len(linkTarget.FindString(tail)):]
		}
	}
	for rest != "" && tail != "" && rest[0] == tail[0] {
		rest, tail = rest[1:], tail[1:]
	}
	return rest, true
}

// codeFence tracks fenced code blocks while going through markdown lines.
type codeFence string

// contains reports whether line belongs to a code block, fences included.
func (f *codeFence) contains(line string) bool {
	line = strings.TrimSpace(line)
	if open := string(*f); open != "" {
		if strings.HasPrefix(line, open) && strings.Trim(line, open[:1]) == "" {
			*f = ""
		}
		return true
	}
	if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		*f = codeFence(line[:len(line)-len(strings.TrimLeft(line, line[:1]))])
		return true
	}
	return false
}

// finishedPart returns the leading paragraphs of text that are complete: up to
// the last blank line that is not inside a code block.
func finishedPart(text string) string {
	end, pos := 0, 0
	var code codeFence
	for _, line := range strings.SplitAfter(text, "\n") {
		if !code.contains(line) && strings.TrimSpace(line) == "" && strings.HasSuffix(line, "\n") {
			end = pos
		}
		pos += len(line)
	}
	return strings.TrimRight(text[:end], "\n")
}

// localSandboxLinks keeps only the label of links into ChatGPT's own machine;
// the saved file is listed below the reply.
func localSandboxLinks(text string) string {
	return sandboxMarkdownLink.ReplaceAllStringFunc(text, func(link string) string {
		return link[1:strings.LastIndex(link, "](")]
	})
}

var (
	widgetTag     = regexp.MustCompile("`[^`\n]*`|</?[a-z][A-Za-z0-9-]*(?:\\s[^<>\n]*)?/?>")
	unfinishedTag = regexp.MustCompile(`</?[a-z][^<>\n]*$`)
)

// withoutWidgetTags drops the tags ChatGPT's page turns into badges, icons and
// the like, keeping their text. Code is left alone, and so is a tag at the very
// end that is still being received: it is held back until it is complete.
func withoutWidgetTags(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	lines := strings.Split(text, "\n")
	var code codeFence
	for i, line := range lines {
		if code.contains(line) {
			continue
		}
		line = widgetTag.ReplaceAllStringFunc(line, func(m string) string {
			if m[0] == '`' {
				return m
			}
			return ""
		})
		if i == len(lines)-1 && strings.Count(line, "`")%2 == 0 {
			line = unfinishedTag.ReplaceAllString(line, "")
		}
		if line != lines[i] {
			line = strings.TrimSpace(line)
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// sseReader parses a conversation stream that arrives in pieces.
type sseReader struct {
	state   sseState
	turn    parsedTurn
	pending []byte
}

func (r *sseReader) feed(data []byte) {
	r.pending = append(r.pending, data...)
	for {
		i := bytes.IndexByte(r.pending, '\n')
		if i < 0 {
			return
		}
		line := bytes.TrimSpace(r.pending[:i])
		r.pending = r.pending[i+1:]
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(data, &obj) == nil {
			r.state.apply(obj, &r.turn)
		}
	}
}

// visible returns the answer as far as it can be shown, its message id, and
// whether that is all of it.
func (r *sseReader) visible() (id, text string, whole bool) {
	if r.state.hidden || r.state.replace || r.state.commentary {
		return "", "", false
	}
	text = citationMarker.ReplaceAllString(r.turn.Text, "")
	if i := strings.IndexRune(text, '\ue200'); i >= 0 {
		text = text[:i] // a marker that is still being received
	}
	return r.turn.MessageID, withoutWidgetTags(text), r.state.finished
}
