package gcsstore

import (
	"encoding/json"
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

// shelf answers lists of held as GCS documents them: from startOffset, which
// is included, to endOffset, which is not. A token is a position in that.
type shelf struct {
	lists int
	query url.Values
}

func (s *shelf) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.lists++
	s.query = q
	var in []string
	for _, k := range held {
		if k >= q.Get("startOffset") && (q.Get("endOffset") == "" || k < q.Get("endOffset")) {
			in = append(in, k)
		}
	}
	at, _ := strconv.Atoi(q.Get("pageToken"))
	max, _ := strconv.Atoi(q.Get("maxResults"))
	end := min(at+max, len(in))
	out := map[string]any{"kind": "storage#objects"}
	var items []map[string]string
	for _, k := range in[at:end] {
		items = append(items, map[string]string{"name": k, "size": "1", "generation": "7"})
	}
	out["items"] = items
	if end < len(in) {
		out["nextPageToken"] = strconv.Itoa(end)
	}
	_ = json.NewEncoder(w).Encode(out)
}

// Every range, in pages of every size, gives what sorting and filtering
// everything gives, and asks for nothing past its end.
func TestAKeyRangeIsWhatFilteringGives(t *testing.T) {
	sh := &shelf{}
	s := connect(t, sh)
	for _, after := range ends() {
		for _, before := range ends() {
			var want []string
			seen := 0 // keys GCS shows: the first may be after itself
			for _, k := range held {
				if k < after || before != "" && k >= before {
					continue
				}
				seen++
				if k != after {
					want = append(want, k)
				}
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
					if sh.query.Get("startOffset") != after || sh.query.Get("endOffset") != before {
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
	body := `{"kind":"storage#objects","items":[{"name":"b","size":"1"},{"name":"a","size":"1"}]}`
	s, _ := newFake(t, answer{status: 200, body: body})
	if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 9, Before: "m"}); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("%v", err)
	}
	s, f := newFake(t, answer{status: 500})
	if _, err := s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Max: 1, After: "a"}); code(err) != toolerr.CodeInternalError || len(f.requests) != 0 {
		t.Errorf("%v, %d requests", err, len(f.requests))
	}
}

// A list's entry opens the generation it showed, and knows about its key.
func TestAListsPinOpens(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `{"kind":"storage#objects","items":[{"name":"a","size":"1","generation":"17","kmsKeyName":"k"}]}`}, answer{status: 403})
	p, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "a"}, p.Entries[0].Pin, nil); code(err) != toolerr.CodeAccessDenied {
		t.Errorf("%v", err)
	}
	if fields := f.requests[0].URL.Query().Get("fields"); !strings.Contains(fields, ",crc32c,kmsKeyName)") {
		t.Errorf("asked for %s", fields)
	}
	if g := f.requests[1].URL.Query().Get("generation"); g != "17" {
		t.Errorf("generation %q", g)
	}
}
