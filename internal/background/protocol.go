// Package background keeps one headless browser open between `-m` commands, so
// only the first one pays for starting the browser and loading ChatGPT.
//
// A command connects to a Unix socket and hands over its own stdout and stderr;
// the server prints the reply straight to them.
package background

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// Request kinds.
const (
	kindTurn = "turn"
	kindQuit = "quit"
)

// Answers. A finished turn is answered with its exit code instead.
const (
	answerBusy  = "busy"  // another command is being answered
	answerStale = "stale" // the server is an older build or on its way out
	answerQuit  = "quit"  // the server is quitting on request
)

const stopLine = "stop\n"

type request struct {
	Kind    string   `json:"kind"`
	Build   string   `json:"build"`
	ChatURL string   `json:"chatUrl,omitempty"`
	Message string   `json:"message,omitempty"`
	Files   []string `json:"files,omitempty"` // absolute paths
	// NoColor is decided by the command: the server has no terminal of its own.
	NoColor bool `json:"noColor,omitempty"`
}

func socketPath(stateDir string) string { return filepath.Join(stateDir, "background.sock") }

// Build identifies the running program and its settings, so that a server left
// over from an older build or configuration is replaced instead of used.
func Build(version string, settings ...string) string {
	h := sha256.New()
	fmt.Fprintln(h, version, settings)
	if exe, err := os.Executable(); err == nil {
		if st, err := os.Stat(exe); err == nil {
			fmt.Fprintln(h, exe, st.Size(), st.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
