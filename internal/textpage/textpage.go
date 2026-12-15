// Package textpage decides whether a range of an object is text, and cuts it
// at character boundaries (design §8). It is pure: bytes in, an answer out.
package textpage

import (
	"bytes"
	"errors"
	"unicode/utf8"
)

// MinBytes is the smallest range that always advances by a character: up to
// three leading bytes skipped, up to three trailing bytes dropped.
const MinBytes = 16

var (
	// ErrCompressed is an object that begins as gzip does.
	ErrCompressed = errors.New("compressed")
	// ErrNotText is content with a NUL, or that is not UTF-8.
	ErrNotText = errors.New("not text")
)

// Page returns the text in b. atStart says b begins at the object's first
// byte, atEnd that it reaches the last one. skipped counts the bytes passed
// over at the front: the rest of a character that began before b.
func Page(b []byte, atStart, atEnd bool) (text string, skipped int, err error) {
	if atStart && bytes.HasPrefix(b, []byte{0x1f, 0x8b}) {
		return "", 0, ErrCompressed
	}
	if !atStart {
		for skipped < len(b) && skipped < utf8.UTFMax-1 && !utf8.RuneStart(b[skipped]) {
			skipped++
		}
		b = b[skipped:]
	}
	if !atEnd {
		b = b[:len(b)-cutAtEnd(b)]
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return "", 0, ErrNotText
	}
	return string(b), skipped, nil
}

// cutAtEnd is the length of a character that b begins but does not finish.
func cutAtEnd(b []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		tail := b[len(b)-n:]
		if utf8.RuneStart(tail[0]) {
			if !utf8.FullRune(tail) {
				return n
			}
			return 0
		}
	}
	return 0
}
