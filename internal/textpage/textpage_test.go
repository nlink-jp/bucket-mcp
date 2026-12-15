package textpage

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// read pages through src as read_object does and joins the pages.
func read(t *testing.T, src []byte, offset, max int) (string, int) {
	t.Helper()
	var out strings.Builder
	first := -1
	for offset < len(src) {
		end := min(offset+max, len(src))
		text, skipped, err := Page(src[offset:end], offset == 0, end == len(src))
		if err != nil {
			t.Fatalf("offset %d, max %d: %v", offset, max, err)
		}
		if first < 0 {
			first = offset + skipped
		}
		if len(text) == 0 && end != len(src) {
			t.Fatalf("offset %d, max %d: no progress", offset, max)
		}
		out.WriteString(text)
		offset += skipped + len(text)
		if len(text) == 0 {
			break
		}
	}
	return out.String(), first
}

// Pages joined are the original, for every offset and every size down to the
// smallest. The expected text is the source itself.
func TestPagesJoinToTheOriginal(t *testing.T) {
	src := []byte(strings.Repeat("aé日😀\nb", 12) + "日")
	for max := MinBytes; max <= 64; max++ {
		for offset := 0; offset <= len(src); offset++ {
			got, first := read(t, src, offset, max)
			if offset == len(src) {
				continue
			}
			want := offset
			for want < len(src) && !utf8.RuneStart(src[want]) {
				want++
			}
			if first != want || got != string(src[want:]) {
				t.Fatalf("offset %d, max %d: first %d (want %d), joined text differs", offset, max, first, want)
			}
		}
	}
}

func TestPageRefuses(t *testing.T) {
	for _, c := range []struct {
		name           string
		b              []byte
		atStart, atEnd bool
		want           error
	}{
		{"gzip", []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0}, true, true, ErrCompressed},
		{"gzip bytes later on are just not text", []byte{0x1f, 0x8b, 8, 'a'}, false, true, ErrNotText},
		{"png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), true, false, ErrNotText},
		{"utf-16", []byte("\xff\xfea\x00b\x00"), true, true, ErrNotText},
		{"utf-16 without a mark", []byte("a\x00b\x00"), true, true, ErrNotText},
		{"shift_jis", []byte("\x93\xfa\x96\x7b\x8c\xea"), true, true, ErrNotText},
		{"nul", []byte("ab\x00cd"), true, true, ErrNotText},
		{"broken in the middle", []byte("ab\xe6\x97cd"), true, true, ErrNotText},
		{"broken in the middle, more to come", []byte("ab\xe6\x97cd"), true, false, ErrNotText},
		{"cut off at the object's end", []byte("ab\xe6\x97"), true, true, ErrNotText},
		{"continuation at the object's start", []byte("\x97ab"), true, true, ErrNotText},
		{"an invalid byte at the end is not a cut character", []byte("abcdefgh\xff"), true, false, ErrNotText},
		{"surrogate", []byte("ab\xed\xa0\x80cd"), true, true, ErrNotText},
	} {
		if _, _, err := Page(c.b, c.atStart, c.atEnd); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestPageAccepts(t *testing.T) {
	for _, c := range []struct {
		name           string
		b              []byte
		atStart, atEnd bool
		text           string
		skipped        int
	}{
		{"empty", nil, true, true, "", 0},
		{"a cut character is left for the next page", []byte("ab\xe6\x97"), true, false, "ab", 0},
		{"a byte order mark is kept", []byte("\xef\xbb\xbfab"), true, true, "\xef\xbb\xbfab", 0},
		{"the rest of a character is passed over", []byte("\x97\xa5ab"), false, true, "ab", 2},
		{"only the rest of the last character", []byte("\x97\xa5"), false, true, "", 2},
	} {
		text, skipped, err := Page(c.b, c.atStart, c.atEnd)
		if err != nil || text != c.text || skipped != c.skipped {
			t.Errorf("%s: %q, %d, %v", c.name, text, skipped, err)
		}
	}
}

// Whatever the bytes, an accepted page is valid UTF-8 without NUL and is
// exactly the range it claims to be.
func FuzzPage(f *testing.F) {
	f.Add([]byte("aé日😀"), true, true)
	f.Add([]byte("\x97\xa5ab\xe6"), false, false)
	f.Fuzz(func(t *testing.T, b []byte, atStart, atEnd bool) {
		text, skipped, err := Page(b, atStart, atEnd)
		if err != nil {
			return
		}
		if !utf8.ValidString(text) || strings.Contains(text, "\x00") {
			t.Fatalf("accepted %q", text)
		}
		if !bytes.HasPrefix(b[skipped:], []byte(text)) {
			t.Fatalf("%q is not at %d in %q", text, skipped, b)
		}
		if rest := len(b) - skipped - len(text); rest > 3 || (atEnd && rest != 0) {
			t.Fatalf("dropped %d bytes", rest)
		}
	})
}
