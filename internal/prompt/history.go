package prompt

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const maxHistory = 1000

// History keeps the questions asked in chats, for the arrow keys. With a file it
// lasts between sessions; without one it is only remembered until exit.
type History struct {
	path    string
	entries []string
}

// OpenHistory reads the history file at path. An empty path keeps nothing.
func OpenHistory(path string) *History {
	h := &History{path: path}
	if path == "" {
		return h
	}
	f, err := os.Open(path)
	if err != nil {
		return h
	}
	defer f.Close()
	lines := 0
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		var text string
		if json.Unmarshal([]byte(line), &text) == nil {
			h.remember(text)
			lines++
		}
		if err != nil {
			break
		}
	}
	if lines > 2*maxHistory {
		h.rewrite()
	}
	return h
}

func (h *History) remember(text string) bool {
	if strings.TrimSpace(text) == "" || (len(h.entries) > 0 && h.entries[len(h.entries)-1] == text) {
		return false
	}
	h.entries = append(h.entries, text)
	if len(h.entries) > maxHistory {
		h.entries = h.entries[len(h.entries)-maxHistory:]
	}
	return true
}

// Add remembers a question. A failure to save it is not worth interrupting for.
func (h *History) Add(text string) {
	if !h.remember(text) || h.path == "" {
		return
	}
	line, err := json.Marshal(text)
	if err != nil {
		return
	}
	// Appending keeps the entries of other sessions that run at the same time.
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func (h *History) rewrite() {
	tmp, err := os.CreateTemp(filepath.Dir(h.path), ".history-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	enc := json.NewEncoder(tmp)
	for _, e := range h.entries {
		if err := enc.Encode(e); err != nil {
			tmp.Close()
			return
		}
	}
	if tmp.Close() == nil {
		_ = os.Rename(tmp.Name(), h.path)
	}
}
