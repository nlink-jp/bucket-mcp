package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

func TestACursorComesBackOnlyForItsOwnQuery(t *testing.T) {
	q := Fingerprint("list_objects", "s3", "bkt", "logs/", "/")
	tok := Seal(q, "UPSTREAM==")
	if got, err := Unseal(q, tok); err != nil || got != "UPSTREAM==" {
		t.Fatalf("%q, %v", got, err)
	}
	if Seal(q, "") != "" {
		t.Error("no upstream token became a continuation token")
	}
	if got, err := Unseal(q, ""); got != "" || err != nil {
		t.Errorf("no token: %q, %v", got, err)
	}
	for name, other := range map[string][]byte{
		"tool":             Fingerprint("list_object_versions", "s3", "bkt", "logs/", "/"),
		"provider":         Fingerprint("list_objects", "gcs", "bkt", "logs/", "/"),
		"bucket":           Fingerprint("list_objects", "s3", "bkt2", "logs/", "/"),
		"prefix":           Fingerprint("list_objects", "s3", "bkt", "logs", "/"),
		"delimiter":        Fingerprint("list_objects", "s3", "bkt", "logs/", ""),
		"a byte moved":     Fingerprint("list_objects", "s3", "bk", "tlogs/", "/"),
		"fewer parts":      Fingerprint("list_objects", "s3", "bkt", "logs//"),
		"parts run on one": Fingerprint("list_objectss3bktlogs//"),
	} {
		if _, err := Unseal(other, tok); !refusesToken(err) {
			t.Errorf("another %s: %v", name, err)
		}
	}
}

func TestUnsealRefusesWhatItDidNotGive(t *testing.T) {
	q := Fingerprint("x")
	enc := base64.RawURLEncoding.EncodeToString
	for _, tok := range []string{
		"x", "!!!", enc([]byte("{}")), enc([]byte(`{"v":1,"q":"","t":"a"}`)), enc([]byte(`{"v":2}`)), enc([]byte(`null`)),
		Seal(q, "a") + "=", Seal(q, strings.Repeat("a", maxCursorBytes)),
	} {
		if _, err := Unseal(q, tok); !refusesToken(err) {
			t.Errorf("%.40q: %v", tok, err)
		}
	}
}

func refusesToken(err error) bool {
	var te *mcptool.Error
	return errors.As(err, &te) && te.Code == toolerr.CodeInvalidArguments && te.Details["argument"] == "continuation_token"
}

// upstream is a list of n entries served in pages, some short or empty, the
// way GCS may. Its token is the next index, with the request number so that an
// empty page moves on too.
type upstream struct {
	n        int
	size     int // bytes per entry
	shorten  bool
	requests int
	asked    []int
}

func (u *upstream) fetch(got *[]int) func(context.Context, string, int) (int, int, string, error) {
	return func(_ context.Context, token string, max int) (int, int, string, error) {
		u.requests++
		u.asked = append(u.asked, max)
		at, turn := 0, 0
		if token != "" {
			if _, err := fmt.Sscanf(token, "%d/%d", &at, &turn); err != nil {
				return 0, 0, "", err
			}
		}
		n := max
		if u.shorten {
			n = []int{0, 1, max, max / 2}[turn%4]
		}
		n = min(n, u.n-at)
		for i := range n {
			*got = append(*got, at+i)
		}
		next := ""
		if at+n < u.n {
			next = fmt.Sprintf("%d/%d", at+n, turn+1)
		}
		return n, n * u.size, next, nil
	}
}

// Whatever max_entries is, following the tokens gives every entry once and in
// order, and no call returns more than it was asked for.
func TestContinuedListsJoinToTheWholeList(t *testing.T) {
	for _, shorten := range []bool{false, true} {
		for _, total := range []int{0, 1, 999, 1000, 1001, 2500} {
			for _, max := range []int{1, 7, 999, 1000, 1001, 10000} {
				if total/max > 400 {
					continue
				}
				u := &upstream{n: total, size: 10, shorten: shorten}
				var all []int
				token := ""
				for calls := 0; ; calls++ {
					if calls > 3000 {
						t.Fatal("the list does not end")
					}
					var got []int
					next, err := Collect(context.Background(), NewBudget(max, 10000), token, u.fetch(&got))
					if err != nil {
						t.Fatal(err)
					}
					if len(got) > max {
						t.Fatalf("total %d, max %d: a call returned %d", total, max, len(got))
					}
					all = append(all, got...)
					if token = next; token == "" {
						break
					}
				}
				if len(all) != total {
					t.Fatalf("total %d, max %d, short pages %v: got %d", total, max, shorten, len(all))
				}
				for i, v := range all {
					if v != i {
						t.Fatalf("entry %d is %d", i, v)
					}
				}
				for _, a := range u.asked {
					if a < 1 || a > PageSize {
						t.Fatalf("asked for %d entries", a)
					}
				}
			}
		}
	}
}

func TestCollectStops(t *testing.T) {
	var got []int
	big := &upstream{n: 100000, size: 3000}
	next, err := Collect(context.Background(), NewBudget(50000, 50000), "", big.fetch(&got))
	if err != nil || next == "" || big.requests != 2 || len(got) != 2000 {
		t.Errorf("by size: %d requests, %d entries, next %q, %v", big.requests, len(got), next, err)
	}

	requests := 0
	next, err = Collect(context.Background(), NewBudget(10, 10000), "", func(context.Context, string, int) (int, int, string, error) {
		requests++
		return 0, 0, "more", nil
	})
	if err != nil || next != "more" || requests != 30 {
		t.Errorf("on endless empty pages: %d requests, next %q, %v", requests, next, err)
	}

	boom := errors.New("boom")
	if _, err := Collect(context.Background(), NewBudget(10, 10), "", func(context.Context, string, int) (int, int, string, error) {
		return 0, 0, "", boom
	}); !errors.Is(err, boom) {
		t.Errorf("an upstream error became %v", err)
	}
}

func TestCheckRange(t *testing.T) {
	for _, c := range []struct {
		header string
		offset int64
		ok     bool
	}{
		{"bytes 0-9/100", 0, true}, {"bytes 10-19/100", 10, true}, {"bytes 10-19/*", 10, true},
		{"", 0, false}, {"bytes 0-9/100", 10, false}, {"bytes */100", 0, false}, {"0-9/100", 0, false},
		{"bytes 99999999999999999999-1/2", 0, false},
	} {
		if err := CheckRange(c.header, c.offset); (err == nil) != c.ok {
			t.Errorf("%q at %d: %v", c.header, c.offset, err)
		}
	}
	if h := (Range{Offset: 10, Length: 5}).Header(); h != "bytes=10-14" {
		t.Error(h)
	}
}

// stalling gives data, then nothing until its context ends.
type stalling struct {
	data io.Reader
	ctx  context.Context
}

func (s stalling) Read(p []byte) (int, error) {
	if n, _ := s.data.Read(p); n > 0 {
		return n, nil
	}
	<-s.ctx.Done()
	return 0, s.ctx.Err()
}
func (stalling) Close() error { return nil }

func TestGuard(t *testing.T) {
	ctx, cancel := IdleContext(context.Background())
	body := Guard(stalling{strings.NewReader("abc"), ctx}, cancel, -1, 20*time.Millisecond, func(err error) error { return fmt.Errorf("mapped: %w", err) })
	got, err := io.ReadAll(body)
	if string(got) != "abc" || !errors.Is(err, ErrIdle) || !strings.HasPrefix(err.Error(), "mapped") {
		t.Errorf("a stalled body: %q, %v", got, err)
	}

	ctx, cancel = IdleContext(context.Background())
	body = Guard(io.NopCloser(strings.NewReader("abcdef")), cancel, 4, time.Minute, nil)
	if got, err := io.ReadAll(body); string(got) != "abcd" || err != nil {
		t.Errorf("limited: %q, %v", got, err)
	}
	if body.Close(); ctx.Err() == nil {
		t.Error("closing does not release the request")
	}
}

func TestDetailsKeepOnlyCodes(t *testing.T) {
	d := Upstream{Status: 403, Code: "AccessDenied", RequestID: "AB12/+=="}.Details()
	if d["http_status"] != 403 || d["upstream_code"] != "AccessDenied" || d["request_id"] != "AB12/+==" {
		t.Errorf("%v", d)
	}
	d = Upstream{Code: "token ya29.x was refused", RequestID: "a b"}.Details()
	if len(d) != 0 {
		t.Errorf("free text went out: %v", d)
	}
	for _, code := range []string{"invalid_grant", "PERMISSION_DENIED", "Some.Code-1"} {
		if (Upstream{Code: code}).Details()["upstream_code"] != code {
			t.Errorf("%s was left out", code)
		}
	}
}

func TestTime(t *testing.T) {
	if got := Time(time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.FixedZone("", 9*3600))); got != "2026-01-01T18:04:05Z" {
		t.Error(got)
	}
	if Time(time.Time{}) != "" {
		t.Error("no time is not empty")
	}
}
