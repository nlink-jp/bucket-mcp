package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/bucket-mcp/internal/config"
	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// bucket is a provider holding objects; calls counts what reaches it.
type bucket struct {
	keys    []string // listed, in pages of at most two
	object  store.Object
	content string
	short   int // bytes missing from what Open gives
	err     error
	calls   []string
}

func (b *bucket) ListBuckets(_ context.Context, token string, max int) (store.BucketPage, error) {
	b.calls = append(b.calls, fmt.Sprintf("buckets %q %d", token, max))
	if token == "" {
		return store.BucketPage{Buckets: []store.Bucket{{Name: "one", Location: "ASIA"}}, Unreachable: []string{"far"}, Next: "T"}, b.err
	}
	return store.BucketPage{Buckets: []store.Bucket{{Name: "two"}}}, b.err
}

func (b *bucket) List(_ context.Context, q store.ListQuery) (store.Page, error) {
	call := fmt.Sprintf("list %s %q %q %q %d", q.Bucket, q.Prefix, q.Delimiter, q.Token, q.Max)
	if q.Ranged() {
		call += fmt.Sprintf(" %q-%q", q.After, q.Before)
	}
	b.calls = append(b.calls, call)
	if b.err != nil {
		return store.Page{}, b.err
	}
	at := 0
	_, _ = fmt.Sscan(q.Token, &at)
	end := min(at+min(q.Max, 2), len(b.keys))
	var p store.Page
	for _, k := range b.keys[at:end] {
		if strings.HasSuffix(k, "/") {
			p.Prefixes = append(p.Prefixes, k)
		} else {
			p.Entries = append(p.Entries, store.Entry{Key: k})
		}
	}
	if end < len(b.keys) {
		p.Next = fmt.Sprint(end)
	}
	return p, nil
}

func (b *bucket) ListVersions(ctx context.Context, q store.ListQuery) (store.Page, error) {
	p, err := b.List(ctx, q)
	for _, e := range p.Entries {
		p.Versions = append(p.Versions, store.VersionEntry{Key: e.Key, Version: "v1", IsLatest: true, DeleteMarker: true})
	}
	p.Entries = nil
	return p, err
}

func (b *bucket) Stat(_ context.Context, r store.Ref) (store.Object, error) {
	b.calls = append(b.calls, strings.TrimSpace("stat "+r.Bucket+" "+r.Key+" "+r.Version))
	o := b.object
	o.Size = int64(len(b.content))
	return o, b.err
}

func (b *bucket) Open(_ context.Context, r store.Ref, p store.Pin, rng *store.Range) (io.ReadCloser, error) {
	if rng == nil {
		b.calls = append(b.calls, fmt.Sprintf("open %s %+v whole", r.Key, p))
		return io.NopCloser(strings.NewReader(b.content[:len(b.content)-b.short])), nil
	}
	b.calls = append(b.calls, fmt.Sprintf("open %s %+v %+v", r.Key, p, *rng))
	part := b.content[rng.Offset : rng.Offset+rng.Length]
	return io.NopCloser(strings.NewReader(part[:len(part)-b.short])), nil
}

var limits = config.Limits{ReadDefaultBytes: 64, ReadMaxBytes: 1024, ListDefault: 100, ListMax: 500, DownloadMaxBytes: 4096, BatchMaxObjects: 50, BatchMaxBytes: 8192}

func build(stores Stores) func(testing.TB) *mcptool.Server {
	return func(t testing.TB) *mcptool.Server {
		s, err := mcptool.New(mcptool.Info{Name: "bucket-mcp", Version: "test", Instructions: Instructions}, mcptool.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		if err := Register(s, stores, limits, nil); err != nil {
			t.Fatal(err)
		}
		return s
	}
}

func text(t *testing.T, r *client.ToolResult) string {
	t.Helper()
	var block struct{ Text string }
	if len(r.Content) != 1 || json.Unmarshal(r.Content[0], &block) != nil {
		t.Fatalf("content = %s", r.Content)
	}
	return block.Text
}

// succeed decodes a tool's answer.
func succeed[T any](t *testing.T, c *client.Client, tool, args string) T {
	t.Helper()
	r := tooltest.Call(t, c, tool, args)
	var out T
	if r.IsError || json.Unmarshal([]byte(text(t, r)), &out) != nil {
		t.Fatalf("%s %s: %s", tool, args, text(t, r))
	}
	return out
}

func refuse(t *testing.T, c *client.Client, tool, args, code string) *mcptool.Error {
	t.Helper()
	e, ok := tooltest.ToolError(tooltest.Call(t, c, tool, args))
	if !ok || e.Code != code {
		t.Fatalf("%s %s: %v, want %s", tool, args, e, code)
	}
	return e
}

func TestTheProbesAndTheSchemaContract(t *testing.T) {
	b := build(Stores{objuri.S3: &bucket{}})
	tooltest.ProbeMatrix(t, b)
	tooltest.SchemaContract(t, b(t), tooltest.Contract{PathTools: []string{"download_object", "download_objects"}})
	tools := b(t).Tools()
	if len(tools) != 8 {
		t.Fatalf("%d tools", len(tools))
	}
	for _, tool := range tools {
		if strings.HasPrefix(tool.Name, "download_") {
			if string(tool.Annotations) != writesFiles {
				t.Errorf("%s: annotations %s", tool.Name, tool.Annotations)
			}
			continue
		}
		var a struct{ ReadOnlyHint, OpenWorldHint *bool }
		if json.Unmarshal(tool.Annotations, &a) != nil || a.ReadOnlyHint == nil || !*a.ReadOnlyHint || a.OpenWorldHint == nil || *a.OpenWorldHint != (tool.Name != "get_usage") {
			t.Errorf("%s: annotations %s", tool.Name, tool.Annotations)
		}
	}
}

func TestListObjectsGoesOn(t *testing.T) {
	b := &bucket{keys: []string{"p/a", "p/b/", "p/c", "p/d", "p/e"}}
	c := tooltest.Open(t, build(Stores{objuri.S3: b}))
	all := succeed[objectList](t, c, "list_objects", `{"uri":"s3://bkt/p/"}`)
	if all.Returned != 5 || all.Truncated || all.ContinuationToken != "" || len(all.Prefixes) != 1 || len(all.Objects) != 4 || all.Prefix != "p/" || all.Delimiter != "/" || all.Provider != "s3" || all.Bucket != "bkt" {
		t.Errorf("%+v", all)
	}

	first := succeed[objectList](t, c, "list_objects", `{"uri":"s3://bkt/p/","max_entries":3}`)
	if first.Returned != 3 || !first.Truncated || first.ContinuationToken == "" {
		t.Fatalf("%+v", first)
	}
	rest := succeed[objectList](t, c, "list_objects", fmt.Sprintf(`{"uri":"s3://bkt/p/","max_entries":400,"continuation_token":%q}`, first.ContinuationToken))
	if rest.Returned != 2 || rest.Truncated || rest.Objects[0].Key != "p/d" {
		t.Errorf("%+v", rest)
	}

	// A token of another list is refused before anything is sent.
	n := len(b.calls)
	for _, args := range []string{
		`{"uri":"s3://bkt/q/","continuation_token":%q}`,
		`{"uri":"s3://bkt/p/","delimiter":"","continuation_token":%q}`,
		`{"uri":"s3://bkx/p/","continuation_token":%q}`,
		`{"uri":"gs://bkt/p/","continuation_token":%q}`,
	} {
		if e := refuse(t, c, "list_objects", fmt.Sprintf(args, first.ContinuationToken), toolerr.CodeInvalidArguments); e.Details["argument"] != "continuation_token" {
			t.Errorf("%s: %+v", args, e)
		}
	}
	refuse(t, c, "list_buckets", fmt.Sprintf(`{"provider":"s3","continuation_token":%q}`, first.ContinuationToken), toolerr.CodeInvalidArguments)
	if len(b.calls) != n {
		t.Errorf("sent: %v", b.calls[n:])
	}

	// delimiter "" is not the default.
	succeed[objectList](t, c, "list_objects", `{"uri":"s3://bkt","delimiter":""}`)
	if got := b.calls[n]; got != `list bkt "" "" "" 100` {
		t.Error(got)
	}

	// An empty list is an empty array, not a missing one.
	b.keys = nil
	if got := text(t, tooltest.Call(t, c, "list_objects", `{"uri":"s3://bkt/none/"}`)); !strings.Contains(got, `"objects":[]`) || !strings.Contains(got, `"returned":0,"truncated":false`) {
		t.Error(got)
	}
}

func TestListObjectsTakesAKeyRange(t *testing.T) {
	b := &bucket{keys: []string{"p/a", "p/b", "p/c"}}
	c := tooltest.Open(t, build(Stores{objuri.S3: b}))
	first := succeed[objectList](t, c, "list_objects", `{"uri":"s3://bkt/p/","key_after":"p/1","key_before":"p/x","max_entries":1}`)
	if b.calls[0] != `list bkt "p/" "" "" 1 "p/1"-"p/x"` || first.KeyAfter != "p/1" || first.KeyBefore != "p/x" || first.Delimiter != "" || !first.Truncated {
		t.Errorf("%v, %+v", b.calls, first)
	}
	next := func(ends string) string {
		return fmt.Sprintf(`{"uri":"s3://bkt/p/",%s"continuation_token":%q}`, ends, first.ContinuationToken)
	}
	rest := succeed[objectList](t, c, "list_objects", next(`"delimiter":"","key_after":"p/1","key_before":"p/x",`))
	if rest.Returned != 2 {
		t.Errorf("%+v", rest)
	}
	// An empty end is none, and none changes nothing.
	b.calls = nil
	if got := text(t, tooltest.Call(t, c, "list_objects", `{"uri":"s3://bkt/p/","key_after":"","key_before":""}`)); strings.Contains(got, "key_") || b.calls[0] != `list bkt "p/" "/" "" 100` {
		t.Errorf("%v, %s", b.calls, got)
	}

	b.calls = nil
	for _, k := range []struct{ tool, args, argument string }{
		{"list_objects", next(`"key_after":"p/2","key_before":"p/x",`), "continuation_token"},
		{"list_objects", next(`"key_after":"p/1",`), "continuation_token"},
		{"list_objects", next(`"delimiter":"",`), "continuation_token"},
		{"list_objects", `{"uri":"s3://bkt/p/","key_after":"a"}`, "key_after"},
		{"list_objects", `{"uri":"s3://bkt/p/","key_after":"p/b","key_before":"p/a"}`, "key_before"},
		{"list_objects", `{"uri":"s3://bkt/p/","key_after":"p/b","delimiter":"/"}`, "delimiter"},
		{"list_object_versions", `{"uri":"s3://bkt/p/","key_after":"p/b"}`, "key_after"},
	} {
		if e := refuse(t, c, k.tool, k.args, toolerr.CodeInvalidArguments); e.Details["argument"] != k.argument && !strings.Contains(e.Message, k.argument) {
			t.Errorf("%s: %+v", k.args, e)
		}
	}
	if len(b.calls) != 0 {
		t.Errorf("sent: %v", b.calls)
	}
}

func TestListObjectVersionsGoesOn(t *testing.T) {
	b := &bucket{keys: []string{"p/a", "p/b/", "p/c", "p/d", "p/e"}}
	c := tooltest.Open(t, build(Stores{objuri.S3: b}))
	for max := 1; max <= 6; max++ {
		var got []string
		token := ""
		for {
			l := succeed[versionList](t, c, "list_object_versions", fmt.Sprintf(`{"uri":"s3://bkt/p/","max_entries":%d,"continuation_token":%q}`, max, token))
			if l.Returned != len(l.Prefixes)+len(l.Versions) || l.Returned > max {
				t.Fatalf("max %d: %+v", max, l)
			}
			got = append(got, l.Prefixes...)
			for _, v := range l.Versions {
				got = append(got, v.Key)
			}
			if token = l.ContinuationToken; !l.Truncated {
				break
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, b.keys) {
			t.Errorf("max %d: %q", max, got)
		}
	}

	// The two lists do not take each other's tokens.
	n := len(b.calls)
	first := succeed[versionList](t, c, "list_object_versions", `{"uri":"s3://bkt/p/","max_entries":1}`)
	refuse(t, c, "list_objects", fmt.Sprintf(`{"uri":"s3://bkt/p/","continuation_token":%q}`, first.ContinuationToken), toolerr.CodeInvalidArguments)
	if len(b.calls) != n+1 {
		t.Errorf("sent: %v", b.calls[n:])
	}

	want := `"versions":[{"key":"p/a","version":"v1","is_latest":true,"delete_marker":true}]`
	if got := text(t, tooltest.Call(t, c, "list_object_versions", `{"uri":"s3://bkt/p/","max_entries":1}`)); !strings.Contains(got, want) {
		t.Errorf("%s does not hold %s", got, want)
	}
	b.keys = nil
	if got := text(t, tooltest.Call(t, c, "list_object_versions", `{"uri":"s3://bkt/none/"}`)); !strings.Contains(got, `"versions":[]`) {
		t.Error(got)
	}
}

func TestVersionReachesTheStore(t *testing.T) {
	b := &bucket{content: "x"}
	c := tooltest.Open(t, build(Stores{objuri.S3: b, objuri.GCS: b}))
	for _, tool := range []string{"stat_object", "read_object"} {
		for _, uri := range []string{"s3://bkt/k", "gs://bkt/k"} {
			b.calls = nil
			succeed[map[string]any](t, c, tool, fmt.Sprintf(`{"uri":%q,"version":"17"}`, uri))
			if b.calls[0] != "stat bkt k 17" {
				t.Errorf("%s %s: %v", tool, uri, b.calls)
			}
		}
	}
	// The ends of what is taken.
	for _, uv := range [][2]string{{"gs://bkt/k", "18446744073709551615"}, {"s3://bkt/k", "null"}, {"s3://bkt/k", strings.Repeat("v", 1024)}} {
		succeed[map[string]any](t, c, "stat_object", fmt.Sprintf(`{"uri":%q,"version":%q}`, uv[0], uv[1]))
	}
}

func TestListBuckets(t *testing.T) {
	b := &bucket{}
	c := tooltest.Open(t, build(Stores{objuri.GCS: b}))
	l := succeed[bucketList](t, c, "list_buckets", `{"provider":"gcs"}`)
	if l.Returned != 2 || l.Truncated || len(l.Unreachable) != 1 || l.Buckets[1].Name != "two" {
		t.Errorf("%+v", l)
	}
	l = succeed[bucketList](t, c, "list_buckets", `{"provider":"gcs","max_entries":1}`)
	if l.Returned != 1 || !l.Truncated {
		t.Errorf("%+v", l)
	}
	if e := refuse(t, c, "list_buckets", `{"provider":"s3"}`, toolerr.CodeProviderNotConfigured); e.Details["key"] != "aws" {
		t.Errorf("%+v", e)
	}
	refuse(t, c, "stat_object", `{"uri":"s3://bkt/k"}`, toolerr.CodeProviderNotConfigured)
}

func TestArgumentsAreCheckedBeforeAnythingIsSent(t *testing.T) {
	b := &bucket{content: "x"}
	c := tooltest.Open(t, build(Stores{objuri.S3: b, objuri.GCS: b}))
	for _, k := range []struct{ tool, args, argument string }{
		{"list_buckets", `{"provider":"S3"}`, "provider"},
		{"list_buckets", `{"provider":"s3","max_entries":0}`, "max_entries"},
		{"list_objects", `{"uri":"s3://bkt","max_entries":501}`, "max_entries"},
		{"list_objects", `{"uri":"http://bkt/"}`, "uri"},
		{"list_objects", `{"uri":"s3://bkt","delimiter":"12345678901234567"}`, "delimiter"},
		{"stat_object", `{"uri":"s3://bkt/"}`, "uri"},
		{"read_object", `{"uri":"s3://bkt/k","offset":-1}`, "offset"},
		{"read_object", `{"uri":"s3://bkt/k","max_bytes":15}`, "max_bytes"},
		{"read_object", `{"uri":"s3://bkt/k","max_bytes":1025}`, "max_bytes"},
		{"stat_object", `{"uri":"s3://bkt/k","versoin":"1"}`, "versoin"},
		{"list_object_versions", `{"uri":"s3://bkt","max_entries":501}`, "max_entries"},
		{"list_object_versions", `{"uri":"s3://bkt","delimiter":"12345678901234567"}`, "delimiter"},
		{"stat_object", `{"uri":"s3://bkt/k","version":""}`, "version"},
		{"stat_object", `{"uri":"s3://bkt/k","version":"a\nb"}`, "version"},
		{"stat_object", `{"uri":"s3://bkt/k","version":"é"}`, "version"},
		{"read_object", `{"uri":"s3://bkt/k","version":"` + strings.Repeat("v", 1025) + `"}`, "version"},
		{"stat_object", `{"uri":"gs://bkt/k","version":""}`, "version"},
		{"stat_object", `{"uri":"gs://bkt/k","version":"+1"}`, "version"},
		{"stat_object", `{"uri":"gs://bkt/k","version":"1a"}`, "version"},
		{"read_object", `{"uri":"gs://bkt/k","version":"18446744073709551616"}`, "version"},
		{"get_usage", `{"x":1}`, "x"},
	} {
		e := refuse(t, c, k.tool, k.args, toolerr.CodeInvalidArguments)
		if e.Details["argument"] != k.argument && !strings.Contains(e.Message, k.argument) {
			t.Errorf("%s %s does not name %s: %+v", k.tool, k.args, k.argument, e)
		}
	}
	refuse(t, c, "read_object", `{}`, toolerr.CodeMissingArgument)
	if len(b.calls) != 0 {
		t.Errorf("sent: %v", b.calls)
	}
}

func TestStatObject(t *testing.T) {
	b := &bucket{content: "12345", object: store.Object{ETag: "e", StorageClass: "STANDARD", UserMetadata: map[string]string{"k": "v"}, Pin: store.Pin{ETag: "PIN"}}}
	c := tooltest.Open(t, build(Stores{objuri.S3: b}))
	want := `{"uri":"s3://bkt/a b/%2F?#","size":5,"etag":"e","storage_class":"STANDARD","user_metadata":{"k":"v"}}`
	if got := text(t, tooltest.Call(t, c, "stat_object", `{"uri":"s3://bkt/a b/%2F?#"}`)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	b.content = ""
	if got := text(t, tooltest.Call(t, c, "stat_object", `{"uri":"s3://bkt/empty"}`)); !strings.Contains(got, `"size":0`) {
		t.Errorf("an empty object has no size: %s", got)
	}
}

// Joining the pages gives the whole text, whatever the page size.
func TestReadObjectGoesOn(t *testing.T) {
	b := &bucket{content: strings.Repeat("aé日😀\n", 40), object: store.Object{ETag: "e1", Version: "v1", Pin: store.Pin{Version: "v1", ETag: "PIN", KMS: true}}}
	c := tooltest.Open(t, build(Stores{objuri.GCS: b}))
	for _, max := range []int{16, 17, 63, 1024} {
		var got strings.Builder
		offset := int64(0)
		for pages := 0; ; pages++ {
			if pages > 100 {
				t.Fatal("the text does not end")
			}
			r := succeed[readResult](t, c, "read_object", fmt.Sprintf(`{"uri":"gs://bkt/k","offset":%d,"max_bytes":%d}`, offset, max))
			if r.Offset != offset || r.ReturnedBytes != len(r.Text) || r.ReturnedBytes > max || r.Size != int64(len(b.content)) || r.ETag != "e1" || r.Version != "v1" {
				t.Fatalf("%+v", r)
			}
			got.WriteString(r.Text)
			if !r.Truncated {
				if r.NextOffset != 0 {
					t.Errorf("a last page goes on: %+v", r)
				}
				break
			}
			offset = r.NextOffset
		}
		if got.String() != b.content {
			t.Errorf("max_bytes %d: the pages do not join to the text", max)
		}
	}
	if last := b.calls[len(b.calls)-1]; !strings.Contains(last, "ETag:PIN KMS:true") {
		t.Errorf("the read is not pinned: %s", last)
	}

	// From inside a character, offset moves to the next one.
	if r := succeed[readResult](t, c, "read_object", `{"uri":"gs://bkt/k","offset":2}`); r.Offset != 3 || !strings.HasPrefix(r.Text, "日") {
		t.Errorf("%+v", r)
	}

	// At and past the end there is nothing to ask for.
	n := len(b.calls)
	for _, offset := range []int{len(b.content), len(b.content) + 100} {
		if r := succeed[readResult](t, c, "read_object", fmt.Sprintf(`{"uri":"gs://bkt/k","offset":%d}`, offset)); r.ReturnedBytes != 0 || r.Truncated || r.Text != "" {
			t.Errorf("%+v", r)
		}
	}
	for _, call := range b.calls[n:] {
		if strings.HasPrefix(call, "open") {
			t.Errorf("asked for an empty range: %s", call)
		}
	}
}

func TestReadObjectRefuses(t *testing.T) {
	for _, k := range []struct {
		name string
		b    *bucket
		code string
	}{
		{"gzip by its header", &bucket{content: "x", object: store.Object{ContentEncoding: "gzip"}}, toolerr.CodeCompressed},
		{"one of several encodings", &bucket{content: "x", object: store.Object{ContentEncoding: "aws-chunked, BR"}}, toolerr.CodeCompressed},
		{"gzip by its content", &bucket{content: "\x1f\x8b\x08\x00abc"}, toolerr.CodeCompressed},
		{"binary", &bucket{content: "\x89PNG\r\n\x1a\n\x00"}, toolerr.CodeNotText},
		{"a short body", &bucket{content: "hello", short: 1}, toolerr.CodeIntegrityFailed},
		{"a mapped error", &bucket{err: mcptool.NewError(toolerr.CodeArchived, "x")}, toolerr.CodeArchived},
		{"an unmapped error", &bucket{err: errors.New("x")}, toolerr.CodeInternalError},
	} {
		c := tooltest.Open(t, build(Stores{objuri.S3: k.b}))
		refuse(t, c, "read_object", `{"uri":"s3://bkt/k"}`, k.code)
	}
	b := &bucket{content: "x", object: store.Object{ContentEncoding: "identity, aws-chunked"}}
	if r := succeed[readResult](t, tooltest.Open(t, build(Stores{objuri.S3: b})), "read_object", `{"uri":"s3://bkt/k"}`); r.Text != "x" {
		t.Errorf("%+v", r)
	}
}

func TestUsageHoldsTheErrorTableAndTheRealLimits(t *testing.T) {
	c := tooltest.Open(t, build(Stores{objuri.GCS: &bucket{}}))
	got := text(t, tooltest.Call(t, c, "get_usage", `{}`))
	for _, code := range toolerr.Codes {
		if !strings.Contains(got, "| "+code.Code+" |") {
			t.Errorf("%s is missing", code.Code)
		}
	}
	for _, want := range []string{"Configured here: gcs.", "default 100, at most 500", "default 64, between 16 and 1024", "up to 4096 bytes", "Instructions found", "key_before E1ABC.2026-12-18",
		"max_objects: default and at most 50", "about 8192 bytes in all", "larger than 4096 bytes is a failure", "the first 20 with"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing", want)
		}
	}
	for _, tool := range build(nil)(t).Tools() {
		if tool.Name != "get_usage" && !strings.Contains(got, "- "+tool.Name+"(") {
			t.Errorf("%s is missing", tool.Name)
		}
	}
	if strings.Contains(got, "%!") {
		t.Error("a format went wrong")
	}
}

// The largest answers stay inside one MCP line (design §7.6).
func TestTheLargestAnswerFitsOneLine(t *testing.T) {
	const line = 16 << 20
	key := strings.Repeat("\x01", 1024)
	entries := make([]store.Entry, store.PageSize)
	for i := range entries {
		entries[i] = store.Entry{Key: key, Size: 1 << 60, Updated: "2026-01-02T03:04:05Z", ETag: strings.Repeat("a", 40), Generation: strings.Repeat("9", 20), StorageClass: "STANDARD"}
	}
	perPage := size(entries)
	var all []store.Entry
	for total := 0; ; {
		all = append(all, entries...)
		if total += perPage; total > store.MaxListBytes {
			break
		}
	}
	fits := func(v any) {
		t.Helper()
		inner, _ := json.Marshal(v)
		outer := new(bytes.Buffer)
		if err := json.NewEncoder(outer).Encode(string(inner)); err != nil || outer.Len() > line {
			t.Errorf("a list is %d bytes, %v", outer.Len(), err)
		}
	}
	fits(objectList{Objects: all})

	big := int64(1 << 60)
	versions := make([]store.VersionEntry, store.PageSize)
	for i := range versions {
		versions[i] = store.VersionEntry{Key: key, Version: strings.Repeat("9", 20), Size: &big, Updated: "2026-01-02T03:04:05Z", ETag: strings.Repeat("a", 40), Generation: strings.Repeat("9", 20), StorageClass: "STANDARD"}
	}
	perPage = size(versions)
	var allVersions []store.VersionEntry
	for total := 0; total <= store.MaxListBytes; total += perPage {
		allVersions = append(allVersions, versions...)
	}
	fits(versionList{Versions: allVersions})

	// download_objects holds few keys: this is below a megabyte.
	failures := make([]batchFailure, maxFailuresShown)
	for i := range failures {
		failures[i] = batchFailure{key, toolerr.CodeAccessDenied, strings.Repeat("m", 500), map[string]any{"required_permission": "s3:GetObject", "request_id": strings.Repeat("r", 128)}}
	}
	inner, _ := json.Marshal(batchResult{URI: key, keyRange: keyRange{key, key}, Failures: failures, FirstKey: key, LastKey: key, ContinuationToken: store.Seal(nil, key)})
	outer, _ := json.Marshal(string(inner))
	if len(outer) > 1<<20 {
		t.Errorf("download_objects answers with %d bytes", len(outer))
	}
}

// Even at Debug, with every call logged, no address or content is.
func TestNothingOfACallIsLogged(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b := &bucket{keys: []string{"MARK"}, content: "MARK"}
	t.Run("calls", func(t *testing.T) {
		c := tooltest.Open(t, func(t testing.TB) *mcptool.Server {
			s, err := mcptool.New(mcptool.Info{Name: "bucket-mcp", Version: "test"}, mcptool.Options{Logger: logger, LogCalls: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := Register(s, Stores{objuri.S3: b}, limits, nil); err != nil {
				t.Fatal(err)
			}
			return s
		})
		for _, call := range [][2]string{{"list_objects", `{"uri":"s3://markbucket/MARK"}`}, {"stat_object", `{"uri":"s3://markbucket/MARK"}`}, {"read_object", `{"uri":"s3://markbucket/MARK"}`}, {"stat_object", `{"uri":"MARK"}`}, {"list_object_versions", `{"uri":"s3://markbucket/MARK"}`}, {"download_object", fmt.Sprintf(`{"uri":"s3://markbucket/MARK","work_dir":%q}`, t.TempDir())}, {"download_object", `{"uri":"s3://markbucket/MARK","work_dir":"/MARK"}`},
			{"download_objects", fmt.Sprintf(`{"uri":"s3://markbucket/MARK","work_dir":%q,"key_after":"MARK"}`, t.TempDir())}, {"download_objects", fmt.Sprintf(`{"uri":"s3://markbucket/MARK","work_dir":%q}`, t.TempDir())}} {
			tooltest.Call(t, c, call[0], call[1])
		}
	})
	if !strings.Contains(log.String(), "read_object") || strings.Contains(strings.ToUpper(log.String()), "MARK") {
		t.Errorf("log = %s", log.String())
	}
}
