// Package prompt reads questions in an interactive chat.
package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const (
	pasteOn  = "\x1b[?2004h"
	pasteOff = "\x1b[?2004l"

	escapeWait = 50 * time.Millisecond
)

var (
	stdinOnce   sync.Once
	stdinReader *bufio.Reader

	rawMu    sync.Mutex
	rawState *term.State
)

// readPlainLine reads one line of any length from piped input. The reader is
// shared between calls: a new one each time would drop the lines it buffered.
func readPlainLine() (string, error) {
	stdinOnce.Do(func() { stdinReader = bufio.NewReader(os.Stdin) })
	return readLineFrom(stdinReader)
}

func readLineFrom(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// RestoreTerminal leaves raw mode if a prompt is being read. Safe to call any time.
func RestoreTerminal() {
	rawMu.Lock()
	defer rawMu.Unlock()
	if rawState != nil {
		fmt.Fprint(screen(), pasteOff)
		_ = term.Restore(int(os.Stdin.Fd()), rawState)
		rawState = nil
	}
}

// screen is where the question is edited: not in the output when that goes to a
// file or another program.
func screen() *os.File {
	if term.IsTerminal(int(os.Stdout.Fd())) {
		return os.Stdout
	}
	return os.Stderr
}

func screenSize() (width, height int) {
	width, height, err := term.GetSize(int(screen().Fd()))
	if err != nil || width <= 0 || height <= 0 {
		return 80, 24
	}
	return width, height
}

// stdinReady reports whether input is waiting, or arrives within escapeWait.
func stdinReady(wait bool) bool {
	timeout := 0
	if wait {
		timeout = int(escapeWait.Milliseconds())
	}
	fds := []unix.PollFd{{Fd: int32(os.Stdin.Fd()), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, timeout)
	return err == nil && n > 0
}

// ReadLine reads one question from stdin.
func ReadLine(history *History) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return readPlainLine()
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		fmt.Fprint(screen(), prefix)
		return readPlainLine()
	}
	rawMu.Lock()
	rawState = state
	rawMu.Unlock()
	defer RestoreTerminal()

	fmt.Fprint(screen(), pasteOn)
	e := newEditor(&keyReader{in: os.Stdin, ready: stdinReady}, screen(), screenSize, history.entries)
	e.notice = "Type exit or quit to leave."
	return e.read()
}

// Loop reads questions until EOF, an exit command, or an error from onPrompt.
// Empty ones are skipped.
func Loop(history *History, isExit func(string) bool, onPrompt func(string) error) error {
	for {
		line, err := ReadLine(history)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("prompt: %w", err)
		}
		prompt := strings.TrimSpace(line)
		if prompt == "" {
			continue
		}
		if isExit(prompt) {
			return nil
		}
		history.Add(prompt)
		if err := onPrompt(prompt); err != nil {
			return err
		}
	}
}
