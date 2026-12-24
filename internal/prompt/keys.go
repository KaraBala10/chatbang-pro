package prompt

import (
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

type keyCode int

const (
	keyNone keyCode = iota
	keyText         // typed or pasted text
	keyEnter
	keyNewLine
	keyInterrupt
	keyEOF
	keyClear
	keyLeft
	keyRight
	keyUp
	keyDown
	keyWordLeft
	keyWordRight
	keyHome
	keyEnd
	keyBackspace
	keyDelete
	keyDeleteWord
	keyDeleteToStart
	keyDeleteToEnd
)

type key struct {
	code keyCode
	text string
}

const (
	pasteStart = "200~"
	pasteEnd   = "\x1b[201~"
)

// keyReader turns terminal input into keys.
type keyReader struct {
	in io.Reader
	// ready reports whether more input is there or arrives within a moment. It
	// tells the Escape key from the start of a sequence.
	ready func(wait bool) bool
}

func (k *keyReader) pending() bool { return k.ready(false) }

func (k *keyReader) byte() (byte, error) {
	var b [1]byte
	_, err := io.ReadFull(k.in, b[:])
	return b[0], err
}

var controlKeys = map[byte]keyCode{
	1: keyHome, 2: keyLeft, 3: keyInterrupt, 4: keyEOF, 5: keyEnd, 6: keyRight,
	8: keyBackspace, '\n': keyNewLine, 11: keyDeleteToEnd, 12: keyClear, '\r': keyEnter,
	14: keyDown, 16: keyUp, 21: keyDeleteToStart, 23: keyDeleteWord, 127: keyBackspace,
}

// next waits for a key. Input without a meaning is skipped.
func (k *keyReader) next() (key, error) {
	for {
		b, err := k.byte()
		if err != nil {
			return key{}, err
		}
		if b == 27 {
			found, err := k.escape()
			if err != nil || found.code != keyNone {
				return found, err
			}
			continue
		}
		if code, ok := controlKeys[b]; ok {
			return key{code: code}, nil
		}
		if b == '\t' {
			return key{keyText, "\t"}, nil
		}
		r, err := k.rune(b)
		if err != nil {
			return key{}, err
		}
		if r != utf8.RuneError && visible(r) {
			return key{keyText, string(r)}, nil
		}
	}
}

func visible(r rune) bool {
	return unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) || r == '\u00a0' || r == '\u3000'
}

// rune completes a UTF-8 character whose first byte was read.
func (k *keyReader) rune(first byte) (rune, error) {
	buf := []byte{first}
	for !utf8.FullRune(buf) {
		b, err := k.byte()
		if err != nil {
			return 0, err
		}
		buf = append(buf, b)
	}
	r, _ := utf8.DecodeRune(buf)
	return r, nil
}

// escape reads what follows an Escape byte.
func (k *keyReader) escape() (key, error) {
	if !k.ready(true) {
		return key{}, nil // the Escape key alone
	}
	b, err := k.byte()
	if err != nil {
		return key{}, err
	}
	switch b {
	case '\r', '\n':
		return key{code: keyNewLine}, nil // Alt+Enter
	case 'b':
		return key{code: keyWordLeft}, nil
	case 'f':
		return key{code: keyWordRight}, nil
	case 8, 127:
		return key{code: keyDeleteWord}, nil
	case '[', 'O':
	default:
		return key{}, nil
	}
	var seq strings.Builder
	for {
		c, err := k.byte()
		if err != nil {
			return key{}, err
		}
		seq.WriteByte(c)
		if c >= '@' && c <= '~' {
			break
		}
	}
	if seq.String() == pasteStart {
		text, err := k.pasted()
		return key{keyText, text}, err
	}
	return key{code: sequenceKey(seq.String())}, nil
}

func sequenceKey(seq string) keyCode {
	params, final := seq[:len(seq)-1], seq[len(seq)-1]
	// "1;5C" is Ctrl+Right, "1;3D" Alt+Left.
	word := strings.HasSuffix(params, ";5") || strings.HasSuffix(params, ";3")
	switch final {
	case 'A':
		return keyUp
	case 'B':
		return keyDown
	case 'C':
		if word {
			return keyWordRight
		}
		return keyRight
	case 'D':
		if word {
			return keyWordLeft
		}
		return keyLeft
	case 'H':
		return keyHome
	case 'F':
		return keyEnd
	case 'u': // terminals that tell Shift+Enter from Enter
		if strings.HasPrefix(params, "13;") {
			return keyNewLine
		}
	case '~':
		switch first, _, _ := strings.Cut(params, ";"); first {
		case "1", "7":
			return keyHome
		case "4", "8":
			return keyEnd
		case "3":
			return keyDelete
		case "27":
			if strings.HasSuffix(params, ";13") {
				return keyNewLine
			}
		}
	}
	return keyNone
}

// pasted reads up to the end of a paste. Nothing in it acts as a key.
func (k *keyReader) pasted() (string, error) {
	var raw []byte
	for !strings.HasSuffix(string(raw[max(0, len(raw)-len(pasteEnd)):]), pasteEnd) {
		b, err := k.byte()
		if err != nil {
			return "", err
		}
		raw = append(raw, b)
	}
	return cleanPaste(string(raw[:len(raw)-len(pasteEnd)])), nil
}

func cleanPaste(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.ToValidUTF8(s, ""))
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || visible(r) {
			return r
		}
		return -1
	}, s)
	return strings.TrimRight(s, "\n")
}
