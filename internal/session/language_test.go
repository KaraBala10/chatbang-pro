package session

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Runs a real chat with ChatGPT's page in another language, given a logged-in
// profile that no browser is using:
//
//	CHATBANG_LIVE_LANG=ja CHATBANG_LIVE_BROWSER=… CHATBANG_LIVE_PROFILE=… go test -run TestLiveLanguage
func TestLiveLanguage(t *testing.T) {
	lang, exe, profile := os.Getenv("CHATBANG_LIVE_LANG"), os.Getenv("CHATBANG_LIVE_BROWSER"), os.Getenv("CHATBANG_LIVE_PROFILE")
	if lang == "" || exe == "" || profile == "" {
		t.Skip("set CHATBANG_LIVE_LANG, CHATBANG_LIVE_BROWSER and CHATBANG_LIVE_PROFILE")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "browser")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec '"+exe+"' --accept-lang="+lang+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := filepath.Join(home, "chatbang", "files")
	var out bytes.Buffer
	healthy := Doctor(&out, wrapper, profile, "", files, true)
	t.Logf("\n%s", out.String())
	if !healthy || strings.Contains(out.String(), "\n! ") {
		t.Error("doctor found problems")
	}
	if !strings.Contains(out.String(), "language "+lang) {
		t.Error("the page is not in the requested language")
	}

	s, err := New(wrapper, profile, "", t.TempDir(), true, "https://chatgpt.com/?temporary-chat=true")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reply, _, err := s.runTurn("Use Python to create a text file named lang test.txt containing the word mango, and give me the download link.", nil)
	t.Logf("%s err=%v", reply, err)
	if err != nil || !strings.Contains(string(reply), "[file] ") {
		t.Error("the file was not saved")
	}
}
