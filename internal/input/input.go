// Package input gathers what goes with a prompt: attached files and piped text.
package input

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxInline is the most piped text that is put into the prompt itself. Longer
// text is attached as a file, which ChatGPT handles better.
const MaxInline = 30_000

// waitNotice is how long to wait for piped text before saying so.
const waitNotice = 2 * time.Second

// Files checks that every path is a readable file and makes it absolute.
func Files(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		abs, err := check(p)
		if err != nil {
			return nil, err
		}
		out = append(out, abs)
	}
	return out, nil
}

func check(path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", fmt.Errorf("cannot attach %s: %w", path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	switch {
	case err != nil:
		return "", fmt.Errorf("cannot attach %s: %w", path, err)
	case !st.Mode().IsRegular():
		return "", fmt.Errorf("cannot attach %s: not a file", path)
	case st.Size() == 0:
		return "", fmt.Errorf("cannot attach %s: the file is empty", path)
	}
	return abs, nil
}

// Mentions finds files written as @path in a typed prompt: @notes.txt,
// @"my photo.png", or @my\ photo.png. Only existing files count, so names like
// @someone stay as they are. The mention is replaced by the file's name.
func Mentions(text string) (prompt string, files []string) {
	var out strings.Builder
	seen := map[string]bool{}
	previous := ' '
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == '@' && (unicode.IsSpace(previous) || previous == '(') {
			if path, length := mentionedPath(text[i+1:]); length > 0 {
				if abs, err := check(path); err == nil {
					if !seen[abs] {
						seen[abs] = true
						files = append(files, abs)
					}
					out.WriteString(filepath.Base(abs))
					i += 1 + length
					previous = 'x'
					continue
				}
			}
		}
		out.WriteString(text[i : i+size])
		previous = r
		i += size
	}
	return out.String(), files
}

// mentionedPath reads a path as a shell would and returns how long it is in s.
func mentionedPath(s string) (path string, length int) {
	if s == "" {
		return "", 0
	}
	if quote := s[0]; quote == '"' || quote == '\'' {
		end := strings.IndexByte(s[1:], quote)
		if end <= 0 {
			return "", 0
		}
		return s[1 : 1+end], end + 2
	}
	var b strings.Builder
	i := 0
	for i < len(s) {
		if s[i] == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			break
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	path = b.String()
	// "look at @notes.txt." ends with punctuation, not with part of the name.
	for path != "" {
		if _, err := check(path); err == nil {
			return path, i
		}
		r, size := utf8.DecodeLastRuneInString(path)
		if !strings.ContainsRune(".,;:!?)،؛؟", r) {
			break
		}
		path, i = path[:len(path)-size], i-size
	}
	return "", 0
}

// Piped returns the text another program or a file feeds into stdin, or "" when
// there is none.
func Piped(stdin *os.File, notice io.Writer) (string, error) {
	st, err := stdin.Stat()
	if err != nil || (st.Mode()&os.ModeNamedPipe == 0 && !st.Mode().IsRegular()) {
		return "", nil
	}
	timer := time.AfterFunc(waitNotice, func() {
		fmt.Fprintln(notice, "Waiting for piped text… (add < /dev/null if there is none)")
	})
	defer timer.Stop()
	data, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("read piped text: %w", err)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("piped data is not text; attach it with --file instead")
	}
	return strings.TrimSpace(string(data)), nil
}

// WithPiped adds piped text to a prompt. When it is too long for that it returns
// the text to attach as a file instead.
func WithPiped(prompt, piped string) (combined, attach string) {
	switch {
	case piped == "":
		return prompt, ""
	case len(piped) > MaxInline:
		return prompt, piped
	default:
		return prompt + "\n\n" + piped, ""
	}
}
