package s3store

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// held is what the fake holds, sorted by bytes: names that continue each
// other, a control character, and characters that sort otherwise in UTF-16.
var held = []string{"p/1", "p/1\n", "p/1.gz", "p/10", "p/2", "p/2/a", "p/é", "p/日", "p/\uffff", "p/\U0001f600"}

// ends are the ends tried: none, every key, what stands before, between and
// after them, and beginnings of them.
func ends() []string {
	out := []string{"", "p/", "p/0", "p/1.", "p/11", "p/3", "p/z", "p/\U0001f601", "a", "z"}
	return append(out, held...)
}

// shelf answers lists of held as S3 documents them: after start-after, or
// after a token, which here is a position.
type shelf struct {
	lists int
	query url.Values
}

func (s *shelf) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.Header().Set("X-Amz-Bucket-Region", "ap-northeast-1")
		return
	}
	q := r.URL.Query()
	s.lists++
	s.query = q
	at := 0
	if t := q.Get("continuation-token"); t != "" {
		at, _ = strconv.Atoi(t)
	} else {
		for at < len(held) && held[at] <= q.Get("start-after") {
			at++
		}
	}
	max, _ := strconv.Atoi(q.Get("max-keys"))
	end := min(at+max, len(held))
	fmt.Fprintf(w, "<ListBucketResult><Name>bkt</Name><EncodingType>url</EncodingType><KeyCount>%d</KeyCount>", end-at)
	if end < len(held) {
		fmt.Fprintf(w, "<IsTruncated>true</IsTruncated><NextContinuationToken>%d</NextContinuationToken>", end)
	}
	for _, k := range held[at:end] {
		fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>1</Size><ETag>&quot;e&quot;</ETag></Contents>", url.QueryEscape(k))
	}
	_, _ = io.WriteString(w, "</ListBucketResult>")
}

// Every range, in pages of every size, gives what sorting and filtering
// everything gives, and asks for nothing past its end.
func TestAKeyRangeIsWhatFilteringGives(t *testing.T) {
	sh := &shelf{}
	s := connect(t, sh)
	for _, after := range ends() {
		for _, before := range ends() {
			var want []string
			seen := 0 // keys S3 shows up to the first one past the end
			for _, k := range held {
				if k <= after {
					continue
				}
				seen++
				if before != "" && k >= before {
					break
				}
				want = append(want, k)
			}
			for max := 1; max <= len(held)+1; max++ {
				var got []string
				q := store.ListQuery{Bucket: "bkt", Prefix: "p/", Max: max, After: after, Before: before}
				sh.lists = 0
				for {
					p, err := s.List(ctx, q)
					if err != nil {
						t.Fatal(err)
					}
					if (sh.query.Get("start-after") != "") != (q.Token == "" && after != "") {
						t.Fatalf("asked %v", sh.query)
					}
					for _, e := range p.Entries {
						got = append(got, e.Key)
					}
					if q.Token = p.Next; p.Next == "" {
						break
					}
				}
				if pages := (max - 1 + seen) / max; !slices.Equal(got, want) || sh.lists != pages && !(seen == 0 && sh.lists == 1) {
					t.Errorf("%q to %q by %d: %q in %d pages, want %q in %d", after, before, max, got, sh.lists, want, pages)
				}
			}
		}
	}
}

func TestAKeyRangeNeedsTheOrder(t *testing.T) {
	list := func(keys ...string) answer {
		b := "<ListBucketResult><Name>bkt</Name>"
		for _, k := range keys {
			b += "<Contents><Key>" + k + "</Key><Size>1</Size></Contents>"
		}
		return answer{status: 200, body: b + "</ListBucketResult>"}
	}
	for _, keys := range [][]string{{"b", "a"}, {"a", "a"}, {"a", "y", "x"}} { // also past the end
		s, _ := newFake(t, list(keys...))
		if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 9, Before: "m"}); code(err) != toolerr.CodeUpstreamError {
			t.Errorf("%q: %v", keys, err)
		}
		if p, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 9}); err != nil || len(p.Entries) != len(keys) {
			t.Errorf("%q without a range: %+v, %v", keys, p, err)
		}
	}
	s, _ := newFake(t, list("a", "n")) // before the start
	if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 9, After: "m"}); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("%v", err)
	}
	s, f := newFake(t, answer{status: 500})
	for _, q := range []store.ListQuery{{Bucket: "bkt", Max: 1, After: "a"}, {Bucket: "bkt", Max: 1, Before: "a"}} {
		if _, err := s.ListVersions(ctx, q); code(err) != toolerr.CodeInternalError || len(f.requests) != 0 {
			t.Errorf("%v, %d requests", err, len(f.requests))
		}
	}
}

// A list's entry opens the object it showed: S3 compares If-Match with the
// quotes on.
func TestAListsPinOpens(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `<ListBucketResult><Name>bkt</Name><Contents><Key>a</Key><Size>1</Size><ETag>&quot;e1&quot;</ETag></Contents></ListBucketResult>`}, answer{status: 200, body: "x"})
	p, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	if err != nil {
		t.Fatal(err)
	}
	body, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "a"}, p.Entries[0].Pin, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = body.Close()
	if r := f.requests[1]; r.Header.Get("If-Match") != `"e1"` || strings.Contains(r.URL.RawQuery, "versionId") {
		t.Errorf("%s, If-Match %s", r.URL, r.Header.Get("If-Match"))
	}
}
