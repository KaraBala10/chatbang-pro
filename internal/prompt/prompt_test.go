package prompt

import (
	"bufio"
	"errors"
	"io"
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

func TestEscapeFilterDropsArrowKeys(t *testing.T) {
	var esc escapeFilter
	var out []rune
	for _, r := range "a\x1b[Ab\x1b[3~c\x1bOHد\x1bx" {
		if !esc.skip(r) {
			out = append(out, r)
		}
	}
	if string(out) != "abcدx" {
		t.Fatalf("got %q", string(out))
	}
}
