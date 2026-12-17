package store

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

const (
	cursorVersion  = 1
	maxCursorBytes = 16 << 10
)

// cursor is a continuation token's content: upstream's token and the query it
// belongs to. It is not a secret and not signed; the fingerprint only stops a
// token from silently continuing a different list.
type cursor struct {
	V int    `json:"v"`
	Q []byte `json:"q"`
	T string `json:"t"`
}

// Fingerprint identifies a query by the parts that decide what it lists. Each
// part is length-prefixed, so moving a byte between parts changes it.
func Fingerprint(parts ...string) []byte {
	h := sha256.New()
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return h.Sum(nil)[:16]
}

// Seal makes the continuation token for upstream's token; "" stays "".
func Seal(query []byte, upstream string) string {
	if upstream == "" {
		return ""
	}
	b, _ := json.Marshal(cursor{V: cursorVersion, Q: query, T: upstream}) // cannot fail: plain fields
	return base64.RawURLEncoding.EncodeToString(b)
}

// Unseal returns upstream's token from a continuation token given with query;
// "" starts from the beginning.
func Unseal(query []byte, token string) (string, error) {
	if token == "" {
		return "", nil
	}
	if len(token) > maxCursorBytes {
		return "", badCursor("continuation_token is not one this server gave")
	}
	var c cursor
	b, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || !utf8.Valid(b) || json.Unmarshal(b, &c) != nil || c.V != cursorVersion || c.T == "" {
		return "", badCursor("continuation_token is not one this server gave")
	}
	if string(c.Q) != string(query) {
		return "", badCursor("continuation_token belongs to another call; repeat that call's arguments, or leave the token out to start again")
	}
	return c.T, nil
}

// BadToken is the refusal of a token whose inside a provider cannot read.
func BadToken() error { return badCursor("continuation_token is not one this server gave") }

func badCursor(msg string) error {
	return mcptool.NewError(toolerr.CodeInvalidArguments, msg).With("argument", "continuation_token")
}
