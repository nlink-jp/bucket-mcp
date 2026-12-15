package save

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

const maxName = 200

// Name chooses the file's name: filename when it was given, else what follows
// the last / of the key. One that cannot be used is refused, never shortened
// or replaced, which could make two objects share a name (design §9.1).
func Name(filename *string, key string) (string, error) {
	name, from := key[strings.LastIndex(key, "/")+1:], "the end of the key cannot be a file name here; give filename"
	if filename != nil {
		name, from = *filename, "filename cannot be used"
	}
	if why := unusable(name); why != "" {
		return "", mcptool.NewError(toolerr.CodeInvalidArguments, fmt.Sprintf("%s: %s", from, why)).With("argument", "filename")
	}
	return name, nil
}

// reserved are the names Windows gives to devices, with any extension.
var reserved = func() map[string]bool {
	m := map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}
	for _, d := range []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³"} {
		m["COM"+d], m["LPT"+d] = true, true
	}
	return m
}()

func unusable(name string) string {
	switch {
	case name == "":
		return "it is empty"
	case !utf8.ValidString(name):
		return "it is not valid UTF-8"
	case len(name) > maxName:
		return fmt.Sprintf("it is longer than %d bytes", maxName)
	case strings.ContainsAny(name, `/\:`):
		return `it holds /, \ or :`
	case strings.ContainsFunc(name, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }):
		return "it holds a control or format character"
	case name[0] == '.':
		return "it begins with a dot"
	}
	if last, _ := utf8.DecodeLastRuneInString(name); last == '.' || unicode.IsSpace(last) {
		return "it ends with a dot or a space"
	}
	base, _, _ := strings.Cut(name, ".")
	if reserved[strings.ToUpper(strings.TrimRight(base, " "))] {
		return "Windows reserves it for a device"
	}
	return ""
}
