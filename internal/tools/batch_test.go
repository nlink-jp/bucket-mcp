package tools

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// shelf is a provider whose objects hold "content of <key>"; those named in
// bad answer with that code.
type shelf struct {
	bucket
	entries []store.Entry
	bad     map[string]string
}

func shelve(bad map[string]string, keys ...string) *shelf {
	s := &shelf{bad: bad}
	for _, k := range keys {
		s.entries = append(s.entries, store.Entry{Key: k, Size: int64(len("content of " + k)), Updated: "2026-12-18T01:02:03Z", ETag: "e-" + k, Generation: "7", Pin: store.Pin{Version: "7"}})
	}
	return s
}

func (s *shelf) List(_ context.Context, q store.ListQuery) (store.Page, error) {
	s.calls = append(s.calls, fmt.Sprintf("list %q %q %q-%q", q.Prefix, q.Delimiter, q.After, q.Before))
	var p store.Page
	for _, e := range s.entries {
		if strings.HasPrefix(e.Key, q.Prefix) && e.Key > q.After && (q.Before == "" || e.Key < q.Before) {
			p.Entries = append(p.Entries, e)
		}
	}
	return p, nil
}

func (s *shelf) Open(_ context.Context, r store.Ref, _ store.Pin, _ *store.Range) (io.ReadCloser, error) {
	if code := s.bad[r.Key]; code != "" {
		return nil, objErr(code)
	}
	return io.NopCloser(strings.NewReader("content of " + r.Key)), nil
}

func objErr(code string) error { return mcptool.NewError(code, "theirs").With("n", 1) }

type indexLine struct {
	File, Key, Updated, ETag, Generation, SHA256, Code, Message string
	Size                                                        int64
}

func readIndex(t *testing.T, path string) []indexLine {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []indexLine
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var l indexLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}

func TestDownloadObjects(t *testing.T) {
	s := shelve(map[string]string{"p/4": toolerr.CodeArchived}, "p/0", "p/1/same.gz", "p/2/same.gz", "p/3<&>\n", "p/4", "p/5", "p/9")
	s.entries = slices.Insert(s.entries, 5, store.Entry{Key: "p/4/"})
	c := tooltest.Open(t, build(Stores{objuri.S3: s}))
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	r := succeed[batchResult](t, c, "download_objects", downloadArgsOf("s3://bkt/p/", dir, `,"key_after":"p/0","key_before":"p/9"`))
	if s.calls[0] != `list "p/" "" "p/0"-"p/9"` || len(s.calls) != 1 {
		t.Errorf("%v", s.calls)
	}
	if r.URI != "s3://bkt/p/" || r.KeyAfter != "p/0" || r.KeyBefore != "p/9" || r.Stored != 4 || r.Failed != 1 || r.FolderMarkers != 1 || r.FirstKey != "p/1/same.gz" || r.LastKey != "p/5" ||
		r.Truncated || r.StoppedBy != "" || r.ContinuationToken != "" || r.WorkDir != real || r.Error != nil {
		t.Errorf("%+v", r)
	}
	if len(r.Failures) != 1 || r.Failures[0].Key != "p/4" || r.Failures[0].Code != toolerr.CodeArchived || r.Failures[0].Message != "theirs" || fmt.Sprint(r.Failures[0].Details["n"]) != "1" {
		t.Errorf("%+v", r.Failures)
	}
	if r.AbsPath != filepath.Join(real, filepath.FromSlash(r.Path)) || r.IndexAbsPath != filepath.Join(real, filepath.FromSlash(r.IndexPath)) || r.IndexPath != r.Path+".jsonl" {
		t.Errorf("%+v", r)
	}

	// The index tells what each file is, and the folder holds those files.
	var files []string
	total := int64(0)
	lines := readIndex(t, r.IndexAbsPath)
	for _, l := range lines {
		want := "content of " + l.Key
		if l.Size != int64(len(want)) || l.Updated == "" || l.ETag != "e-"+l.Key || l.Generation != "7" {
			t.Errorf("%+v", l)
		}
		if l.Key == "p/4" {
			if l.File != "" || l.SHA256 != "" || l.Code != toolerr.CodeArchived || l.Message != "theirs" {
				t.Errorf("%+v", l)
			}
			continue
		}
		sum := sha256.Sum256([]byte(want))
		got, err := os.ReadFile(filepath.Join(r.AbsPath, l.File))
		if string(got) != want || l.SHA256 != hex.EncodeToString(sum[:]) || l.Code != "" {
			t.Errorf("%+v holds %q, %v", l, got, err)
		}
		files, total = append(files, l.File), total+l.Size
	}
	es, err := os.ReadDir(r.AbsPath)
	if err != nil {
		t.Fatal(err)
	}
	var there []string
	for _, e := range es {
		there = append(there, e.Name())
	}
	if fmt.Sprint(there) != "[000001-same.gz 000002-same.gz 000003-3____ 000006-5]" || !slices.Equal(there, files) || total != r.Bytes || len(lines) != 5 {
		t.Errorf("there: %v\nindex: %v, %d bytes of %d, %d lines", there, files, total, r.Bytes, len(lines))
	}
	if raw, _ := os.ReadFile(r.IndexAbsPath); !strings.Contains(string(raw), `"key":"p/3<&>\n"`) {
		t.Errorf("%s", raw)
	}
}

func TestDownloadObjectsGoesOn(t *testing.T) {
	var keys []string
	for i := range 130 {
		keys = append(keys, fmt.Sprintf("p/%03d\n", i))
	}
	bad := map[string]string{}
	for _, k := range keys[:30] {
		bad[k] = toolerr.CodeNotFound
	}
	s := shelve(bad, keys...)
	c := tooltest.Open(t, build(Stores{objuri.GCS: s}))
	var got []string
	token := ""
	first := ""
	for _, want := range []struct{ stored, failed int }{{20, 30}, {50, 0}, {30, 0}} {
		// The work directory and max_objects may change.
		r := succeed[batchResult](t, c, "download_objects", downloadArgsOf("gs://bkt/p/", t.TempDir(), fmt.Sprintf(`,"key_before":"p/z","continuation_token":%q`, token)))
		if r.Stored != want.stored || r.Failed != want.failed || len(r.Failures) != min(want.failed, 20) || r.Truncated != (len(got) < 80) || r.Truncated != (r.StoppedBy == "max_objects") {
			t.Fatalf("%+v", r)
		}
		for _, l := range readIndex(t, r.IndexAbsPath) {
			got = append(got, l.Key)
		}
		if token = r.ContinuationToken; first == "" {
			first = token
		}
	}
	if !slices.Equal(got, keys) || token != "" {
		t.Errorf("%d of %d", len(got), len(keys))
	}

	// All failed: an index, no folder. Nothing there: neither.
	for k := range 130 {
		bad[keys[k]] = toolerr.CodeNotFound
	}
	for _, k := range []struct {
		uri  string
		left int
	}{{"gs://bkt/p/", 1}, {"gs://bkt/none/", 0}} {
		dir := t.TempDir()
		r := succeed[batchResult](t, c, "download_objects", downloadArgsOf(k.uri, dir, ""))
		es, _ := os.ReadDir(filepath.Join(dir, "bucket-mcp"))
		if r.Path != "" || r.AbsPath != "" || (r.IndexPath != "") != (k.left == 1) || len(es) != k.left || (r.FirstKey != "") != (k.left == 1) {
			t.Errorf("%s: %+v, %v", k.uri, r, es)
		}
	}

	// A token of another query, and ones whose key lies outside this one.
	s.calls = nil
	for _, k := range []struct{ uri, more string }{
		{"gs://bkt/p", `,"key_before":"p/z"`}, {"gs://bkt/p/", ""}, {"gs://bkt/p/", `,"key_before":"p/y"`}, {"gs://bkt/p/", `,"key_before":"p/z","key_after":"p/0"`}, {"s3://bkt/p/", `,"key_before":"p/z"`},
	} {
		if e := refuse(t, c, "download_objects", downloadArgsOf(k.uri, t.TempDir(), k.more+fmt.Sprintf(`,"continuation_token":%q`, first)), toolerr.CodeInvalidArguments); e.Details["argument"] != "continuation_token" {
			t.Errorf("%+v: %+v", k, e)
		}
	}
	query := store.Fingerprint("download_objects", "gcs", "bkt", "p/", "p/b", "p/d")
	forge := func(key string) string {
		return downloadArgsOf("gs://bkt/p/", t.TempDir(), fmt.Sprintf(`,"key_after":"p/b","key_before":"p/d","continuation_token":%q`, store.Seal(query, key)))
	}
	for _, key := range []string{"q", "p/b", "p/a", "p/d", "p/e", "p/c" + strings.Repeat("x", 1022)} {
		refuse(t, c, "download_objects", forge(key), toolerr.CodeInvalidArguments)
	}
	unranged := store.Fingerprint("download_objects", "gcs", "bkt", "p/", "", "")
	for _, key := range []string{"q", "a"} { // outside the prefix
		refuse(t, c, "download_objects", downloadArgsOf("gs://bkt/p/", t.TempDir(), fmt.Sprintf(`,"continuation_token":%q`, store.Seal(unranged, key))), toolerr.CodeInvalidArguments)
	}
	broken := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"q":"` + base64.StdEncoding.EncodeToString(query) + `","t":"p/c` + "\xff" + `"}`))
	refuse(t, c, "download_objects", downloadArgsOf("gs://bkt/p/", t.TempDir(), fmt.Sprintf(`,"key_after":"p/b","key_before":"p/d","continuation_token":%q`, broken)), toolerr.CodeInvalidArguments)
	if len(s.calls) != 0 {
		t.Errorf("sent: %v", s.calls)
	}
	succeed[batchResult](t, c, "download_objects", forge("p/c\x00\r\n"+strings.Repeat("x", 1018)))
	if len(s.calls) != 1 {
		t.Errorf("%v", s.calls)
	}
}

// The call's and the config's limits are the ones that hold.
func TestDownloadObjectsHoldsItsLimits(t *testing.T) {
	s := shelve(nil, "p/a", "p/b", "p/c", "p/d")
	s.entries[1].Size = limits.DownloadMaxBytes + 1
	c := tooltest.Open(t, build(Stores{objuri.S3: s}))
	r := succeed[batchResult](t, c, "download_objects", downloadArgsOf("s3://bkt/p/", t.TempDir(), `,"max_objects":3`))
	if r.Stored != 2 || r.StoppedBy != "max_objects" || r.LastKey != "p/c" || r.Failed != 1 || r.Failures[0].Code != toolerr.CodeTooLarge || fmt.Sprint(r.Failures[0].Details["max"]) != fmt.Sprint(limits.DownloadMaxBytes) {
		t.Errorf("%+v", r)
	}
	s = shelve(nil)
	for i := range 5 {
		k := fmt.Sprintf("p/%d%s", i, strings.Repeat("x", 2900)) // three of these exceed 8192
		s.entries = append(s.entries, store.Entry{Key: k, Size: int64(len("content of " + k))})
	}
	c = tooltest.Open(t, build(Stores{objuri.S3: s}))
	if r := succeed[batchResult](t, c, "download_objects", downloadArgsOf("s3://bkt/p/", t.TempDir(), "")); r.Stored != 2 || r.StoppedBy != "max_bytes" {
		t.Errorf("%d stored, %s", r.Stored, r.StoppedBy)
	}
}

func TestDownloadObjectsRefusesBeforeItSends(t *testing.T) {
	s := shelve(nil, "p/a")
	c := tooltest.Open(t, build(Stores{objuri.S3: s}))
	dir := t.TempDir()
	for _, k := range []struct{ uri, more, argument string }{
		{"http://x", "", "uri"}, {"s3://bkt/p/", `,"key_after":"a"`, "key_after"}, {"s3://bkt/p/", `,"key_after":"p/b","key_before":"p/b"`, "key_before"},
		{"s3://bkt/p/", `,"max_objects":0`, "max_objects"}, {"s3://bkt/p/", `,"max_objects":51`, "max_objects"}, {"s3://bkt/p/", `,"continuation_token":"x"`, "continuation_token"},
		{"s3://bkt/p/", `,"delimiter":"/"`, "delimiter"},
	} {
		if e := refuse(t, c, "download_objects", downloadArgsOf(k.uri, dir, k.more), toolerr.CodeInvalidArguments); e.Details["argument"] != k.argument && !strings.Contains(e.Message, k.argument) {
			t.Errorf("%+v: %+v", k, e)
		}
	}
	refuse(t, c, "download_objects", downloadArgsOf("gs://bkt/p/", dir, ""), toolerr.CodeProviderNotConfigured)
	refuse(t, c, "download_objects", `{"uri":"s3://bkt/p/"}`, workdir.CodeRequired)
	refuse(t, c, "download_objects", downloadArgsOf("s3://bkt/p/", "relative", ""), workdir.CodeInvalid)
	if es, _ := os.ReadDir(dir); len(s.calls) != 0 || len(es) != 0 {
		t.Errorf("sent: %v, made: %v", s.calls, es)
	}
}

// What stops a call with nothing handled is the tool's error; with something
// handled it is in the answer, and the next call goes on.
func TestDownloadObjectsStopsOnWhatNoObjectIsToBlameFor(t *testing.T) {
	s := shelve(map[string]string{"p/a": toolerr.CodeAuthError}, "p/a", "p/b")
	c := tooltest.Open(t, build(Stores{objuri.S3: s}))
	dir := t.TempDir()
	refuse(t, c, "download_objects", downloadArgsOf("s3://bkt/p/", dir, ""), toolerr.CodeAuthError)
	if es, err := os.ReadDir(filepath.Join(dir, "bucket-mcp")); len(es) != 0 || err != nil {
		t.Errorf("left: %v, %v", es, err)
	}
	s.bad = map[string]string{"p/b": toolerr.CodeAuthError}
	r := succeed[batchResult](t, c, "download_objects", downloadArgsOf("s3://bkt/p/", dir, ""))
	if r.Stored != 1 || r.StoppedBy != "error" || r.Error == nil || r.Error.Code != toolerr.CodeAuthError || !r.Truncated || r.LastKey != "p/a" {
		t.Errorf("%+v", r)
	}
	s.bad = nil
	r = succeed[batchResult](t, c, "download_objects", downloadArgsOf("s3://bkt/p/", dir, fmt.Sprintf(`,"continuation_token":%q`, r.ContinuationToken)))
	if r.Stored != 1 || r.Truncated || r.FirstKey != "p/b" {
		t.Errorf("%+v", r)
	}
}
