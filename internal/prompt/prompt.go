package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	prefix      = "> "
	placeholder = "Ask anything… (type exit to quit)"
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
		_ = term.Restore(int(os.Stdin.Fd()), rawState)
		rawState = nil
	}
}

// escapeFilter drops terminal escape sequences (arrow keys, Home, Delete, …).
type escapeFilter int

const (
	escNone escapeFilter = iota
	escStart
	escCSI
	escSS3
)

// skip reports whether r is part of an escape sequence.
func (e *escapeFilter) skip(r rune) bool {
	switch *e {
	case escStart:
		switch r {
		case '[':
			*e = escCSI
			return true
		case 'O':
			*e = escSS3
			return true
		}
		*e = escNone
	case escCSI:
		if r >= 0x40 && r <= 0x7e {
			*e = escNone
		}
		return true
	case escSS3:
		*e = escNone
		return true
	}
	if r == 27 {
		*e = escStart
		return true
	}
	return false
}

func readRuneFromStdin() (rune, error) {
	buf := make([]byte, 0, utf8.UTFMax)
	for {
		var b [1]byte
		n, err := os.Stdin.Read(b[:])
		if n == 0 {
			if err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		buf = append(buf, b[0])
		r, size := utf8.DecodeRune(buf)
		if r == utf8.RuneError && size == 1 && len(buf) < utf8.UTFMax {
			continue
		}
		return r, nil
	}
}

// ReadLine reads one interactive prompt line from stdin.
func ReadLine() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return readPlainLine()
	}

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		fmt.Print(prefix)
		return readPlainLine()
	}
	rawMu.Lock()
	rawState = oldState
	rawMu.Unlock()
	defer RestoreTerminal()

	fmt.Print(prefix)
	fmt.Print("\x1b[2m" + placeholder + "\x1b[0m")

	var line []rune
	placeholderVisible := true
	var esc escapeFilter

	redraw := func() {
		fmt.Print("\r" + prefix + "\x1b[K")
		fmt.Print(string(line))
	}

	for {
		r, err := readRuneFromStdin()
		if err != nil {
			fmt.Println()
			return "", err
		}
		if esc.skip(r) {
			continue
		}

		switch r {
		case '\r', '\n':
			fmt.Print("\r\n")
			return string(line), nil
		case 4: // Ctrl+D
			fmt.Print("\r\n")
			return "", io.EOF
		case 3: // Ctrl+C
			fmt.Print("\r\x1b[K")
			fmt.Println("Type exit or quit to leave.")
			line = line[:0]
			placeholderVisible = true
			fmt.Print(prefix)
			fmt.Print("\x1b[2m" + placeholder + "\x1b[0m")
			continue
		case 127, 8:
			if len(line) > 0 {
				line = line[:len(line)-1]
				if len(line) == 0 {
					placeholderVisible = true
					fmt.Print("\r" + prefix + "\x1b[K\x1b[2m" + placeholder + "\x1b[0m")
				} else {
					redraw()
				}
			}
		case unicode.ReplacementChar:
			continue
		default:
			if !unicode.IsPrint(r) {
				continue
			}
			if placeholderVisible {
				placeholderVisible = false
				fmt.Print("\r" + prefix + "\x1b[K")
			}
			line = append(line, r)
			fmt.Print(string(r))
		}
	}
}

// Loop reads prompts until EOF, an exit command, or an error from onPrompt.
// Empty lines are skipped.
func Loop(isExit func(string) bool, onPrompt func(string) error) error {
	for {
		line, err := ReadLine()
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
		if err := onPrompt(prompt); err != nil {
			return err
		}
	}
}
