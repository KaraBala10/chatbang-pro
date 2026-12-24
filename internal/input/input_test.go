package input

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMentions(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"notes.txt", "my photo.png", "صورة.png"} {
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		in, prompt string
		files      []string
	}{
		{"sum up @notes.txt please", "sum up notes.txt please", []string{"notes.txt"}},
		{"see @notes.txt.", "see notes.txt.", []string{"notes.txt"}},
		{`what is in @"my photo.png"?`, "what is in my photo.png?", []string{"my photo.png"}},
		{`@my\ photo.png and @'my photo.png'`, "my photo.png and my photo.png", []string{"my photo.png"}},
		{"شو في @صورة.png؟", "شو في صورة.png؟", []string{"صورة.png"}},
		{"@" + dir + "/notes.txt", "notes.txt", []string{"notes.txt"}},
		{"mail me@notes.txt or ask @someone @missing.txt @", "mail me@notes.txt or ask @someone @missing.txt @", nil},
	} {
		prompt, files := Mentions(c.in)
		var want []string
		for _, f := range c.files {
			want = append(want, filepath.Join(dir, f))
		}
		if prompt != c.prompt || !reflect.DeepEqual(files, want) {
			t.Errorf("%q: got %q %q", c.in, prompt, files)
		}
	}
}

func TestFilesRejectsWhatCannotBeSent(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	_ = os.WriteFile(empty, nil, 0o600)
	for _, p := range []string{dir, empty, filepath.Join(dir, "missing")} {
		if _, err := Files([]string{p}); err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: err = %v", p, err)
		}
	}
}

func TestPiped(t *testing.T) {
	r, w, _ := os.Pipe()
	_, _ = w.WriteString("line 1\nline 2\n")
	w.Close()
	if got, err := Piped(r, io.Discard); err != nil || got != "line 1\nline 2" {
		t.Fatalf("got %q %v", got, err)
	}
	null, _ := os.Open(os.DevNull)
	if got, err := Piped(null, io.Discard); err != nil || got != "" {
		t.Fatalf("/dev/null: %q %v", got, err)
	}
	r, w, _ = os.Pipe()
	_, _ = w.Write([]byte{0xff, 0xfe, 0})
	w.Close()
	if _, err := Piped(r, io.Discard); err == nil {
		t.Fatal("binary data accepted")
	}
}

func TestWithPiped(t *testing.T) {
	if p, a := WithPiped("why?", "err"); p != "why?\n\nerr" || a != "" {
		t.Fatalf("%q %q", p, a)
	}
	long := strings.Repeat("x", MaxInline+1)
	if p, a := WithPiped("why?", long); p != "why?" || a != long {
		t.Fatal("long text should be attached")
	}
}
