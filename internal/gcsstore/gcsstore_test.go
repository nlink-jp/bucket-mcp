package gcsstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"
	"golang.org/x/oauth2"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// answer is one scripted response.
type answer struct {
	status int
	header map[string]string
	body   string
}

// fake is a GCS that records what it is asked and answers from a script; the
// last answer repeats.
type fake struct {
	mu       sync.Mutex
	script   []answer
	requests []*http.Request
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	a := f.script[min(len(f.requests), len(f.script)-1)]
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	for k, v := range a.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(a.status)
	_, _ = io.WriteString(w, a.body)
}

func newFake(t *testing.T, script ...answer) (*Store, *fake) {
	t.Helper()
	f := &fake{script: script}
	return connect(t, f), f
}

// connect makes a Store whose GCS is h.
func connect(t *testing.T, h http.Handler) *Store {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	s := New("proj", "")
	s.base, s.backoff, s.tokens.backoff = srv.URL+"/storage/v1", time.Millisecond, time.Millisecond
	minted := 0
	s.tokens.mint = func(context.Context) (*oauth2.Token, http.Header, error) {
		minted++
		return &oauth2.Token{AccessToken: fmt.Sprintf("tok%d", minted), Expiry: time.Now().Add(time.Hour)}, nil, nil
	}
	return s
}

func jsonError(status int, reason string) answer {
	return answer{
		status, map[string]string{"Content-Type": "application/json", "X-GUploader-UploadID": "REQ-1"},
		fmt.Sprintf(`{"error":{"code":%d,"message":"MARK quoted text","errors":[{"reason":%q,"message":"MARK"}]}}`, status, reason),
	}
}

func htmlError(status int) answer {
	return answer{status, map[string]string{"Content-Type": "text/html"}, "MARK not found"}
}

func code(err error) string {
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return fmt.Sprintf("%T", err)
	}
	return te.Code
}

var ctx = context.Background()

func TestList(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `{"kind":"storage#objects","nextPageToken":"NEXT","prefixes":["logs/2026/"],"items":[
		{"name":"logs/a b","size":"12","updated":"2026-01-02T03:04:05.678Z","etag":"CJ=","generation":"17","storageClass":"STANDARD","crc32c":"AAAAAA==","kmsKeyName":"a/key"},
		{"name":"logs/empty","size":"0","generation":"18"}]}`})
	p, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Prefix: "logs/", Delimiter: "/", Token: "TOK", Max: 7})
	if err != nil {
		t.Fatal(err)
	}
	want := store.Page{Prefixes: []string{"logs/2026/"}, Next: "NEXT", Entries: []store.Entry{
		{Key: "logs/a b", Size: 12, Updated: "2026-01-02T03:04:05Z", ETag: "CJ=", Generation: "17", StorageClass: "STANDARD", Pin: store.Pin{Version: "17", KMS: true}, CRC32C: "AAAAAA=="},
		{Key: "logs/empty", Generation: "18", Pin: store.Pin{Version: "18"}},
	}}
	if fmt.Sprint(p) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", p, want)
	}
	r := f.requests[0]
	q := r.URL.Query()
	if r.Method != "GET" || r.URL.Path != "/storage/v1/b/bkt/o" || q.Get("prefix") != "logs/" || q.Get("delimiter") != "/" || q.Get("pageToken") != "TOK" || q.Get("maxResults") != "7" {
		t.Errorf("asked %s %s", r.Method, r.URL)
	}
	if r.Header.Get("Authorization") != "Bearer tok1" {
		t.Errorf("authorization %q", r.Header.Get("Authorization"))
	}

	if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); err != nil {
		t.Fatal(err)
	}
	if q := f.requests[1].URL.Query(); q.Has("prefix") || q.Has("delimiter") || q.Has("pageToken") {
		t.Errorf("empty values were sent: %s", f.requests[1].URL)
	}
}

func TestListVersions(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `{"kind":"storage#objects","nextPageToken":"NEXT","prefixes":["d/"],"items":[
		{"name":"k","size":"3","updated":"2026-01-02T03:04:05Z","etag":"E","generation":"17","storageClass":"STANDARD","timeDeleted":"2026-01-03T00:00:00Z"},
		{"name":"k","size":"0","generation":"18"}]}`})
	p, err := s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Prefix: "k", Token: "TOK", Max: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Versions) != 2 || len(p.Entries) != 0 || p.Next != "NEXT" || len(p.Prefixes) != 1 {
		t.Fatalf("%+v", p)
	}
	old, now := p.Versions[0], p.Versions[1]
	if old.IsLatest || old.Version != "17" || old.Generation != "17" || *old.Size != 3 || old.ETag != "E" || old.StorageClass != "STANDARD" || old.Updated != "2026-01-02T03:04:05Z" {
		t.Errorf("%+v", old)
	}
	if !now.IsLatest || now.Version != "18" || *now.Size != 0 || now.DeleteMarker {
		t.Errorf("%+v", now)
	}
	q := f.requests[0].URL.Query()
	if q.Get("versions") != "true" || q.Get("pageToken") != "TOK" || q.Get("maxResults") != "7" || !strings.Contains(q.Get("fields"), "timeDeleted") {
		t.Errorf("asked %s", f.requests[0].URL)
	}
	if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); err != nil || f.requests[1].URL.Query().Has("versions") {
		t.Errorf("a plain list asks for versions: %s, %v", f.requests[1].URL, err)
	}
}

func TestListBuckets(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `{"kind":"storage#buckets","nextPageToken":"N","unreachable":["projects/_/buckets/far-away"],
		"items":[{"name":"bkt","timeCreated":"2026-01-02T03:04:05Z","location":"ASIA","storageClass":"NEARLINE"}]}`})
	p, err := s.ListBuckets(ctx, "", 5)
	if err != nil || p.Next != "N" || len(p.Unreachable) != 1 || p.Unreachable[0] != "far-away" ||
		len(p.Buckets) != 1 || p.Buckets[0] != (store.Bucket{Name: "bkt", Created: "2026-01-02T03:04:05Z", Location: "ASIA", StorageClass: "NEARLINE"}) {
		t.Errorf("%+v, %v", p, err)
	}
	if q := f.requests[0].URL.Query(); q.Get("project") != "proj" || q.Get("returnPartialSuccess") != "true" || q.Get("maxResults") != "5" {
		t.Errorf("asked %s", f.requests[0].URL)
	}

	s.project = ""
	_, err = s.ListBuckets(ctx, "", 5)
	if code(err) != toolerr.CodeProviderNotConfigured || len(f.requests) != 1 {
		t.Errorf("without a project: %v after %d requests", err, len(f.requests))
	}
}

// An answer without the list's kind is not an empty list.
func TestAnAnswerThatIsNotAListIsNotAnEmptyOne(t *testing.T) {
	s, _ := newFake(t, answer{status: 200, body: `{}`})
	if _, err := s.ListBuckets(ctx, "", 1); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("buckets: %v", err)
	}
	if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("objects: %v", err)
	}
}

func TestStat(t *testing.T) {
	s, f := newFake(t,
		answer{status: 200, body: `{"size":"5","updated":"2026-01-02T03:04:05Z","timeCreated":"2026-01-01T00:00:00Z","contentType":"text/plain",
			"contentEncoding":"gzip","etag":"E","generation":"99","storageClass":"ARCHIVE","crc32c":"4waSgw==","metadata":{"k":"v"}}`},
		answer{status: 200, body: `{"size":"5","generation":"99","kmsKeyName":"projects/p/SECRETKEYNAME"}`},
		answer{status: 200, body: `{"size":"5","generation":"99","customerEncryption":{"keySha256":"x"}}`},
		answer{status: 200, body: `{"generation":"99"}`},
		answer{status: 200, body: `{"size":"5"}`},
		answer{status: 200, body: `<html>`},
	)
	o, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "dir/a+b &?#%.txt", Version: "98"})
	if err != nil || o.Size != 5 || o.Created != "2026-01-01T00:00:00Z" || o.ContentEncoding != "gzip" || o.Version != "99" ||
		o.Pin.Version != "99" || o.Encryption != "google-managed" || o.UserMetadata["k"] != "v" || o.StorageClass != "ARCHIVE" || o.CRC32C != "4waSgw==" || !strings.Contains(f.requests[0].URL.Query().Get("fields"), "crc32c") {
		t.Errorf("%+v, %v", o, err)
	}
	if got, want := f.requests[0].URL.EscapedPath(), "/storage/v1/b/bkt/o/dir%2Fa%2Bb%20%26%3F%23%25.txt"; got != want {
		t.Errorf("path %s, want %s", got, want)
	}
	if f.requests[0].URL.Query().Get("generation") != "98" {
		t.Errorf("asked %s", f.requests[0].URL)
	}
	if o.Pin.KMS {
		t.Error("an object without a key of its own is pinned as one with it")
	}
	for _, want := range []string{"cmek", "csek"} {
		o, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"})
		if err != nil || o.Encryption != want || o.Pin.KMS != (want == "cmek") || strings.Contains(fmt.Sprintf("%+v", o), "SECRETKEYNAME") {
			t.Errorf("%+v, %v, want %s without the key's name", o, err, want)
		}
	}
	for _, missing := range []string{"size", "generation", "json"} {
		if _, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"}); code(err) != toolerr.CodeUpstreamError {
			t.Errorf("without %s: %v", missing, err)
		}
	}
}

func TestOpenReadsTheStoredRangeOfThePinnedVersion(t *testing.T) {
	s, f := newFake(t, answer{206, map[string]string{"Content-Range": "bytes 10-14/100", "Content-Encoding": "gzip"}, "hello and more than was asked"})
	body, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{Version: "99"}, &store.Range{Offset: 10, Length: 5})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(body)
	if string(b) != "hello" || err != nil {
		t.Errorf("%q, %v", b, err)
	}
	_ = body.Close()
	r := f.requests[0]
	if r.URL.Query().Get("alt") != "media" || r.URL.Query().Get("generation") != "99" || r.Header.Get("Range") != "bytes=10-14" || r.Header.Get("Accept-Encoding") != "gzip" {
		t.Errorf("asked %s with %v", r.URL, r.Header)
	}
}

// An answer that ignored Range begins at byte 0; passing it on would present
// the wrong bytes as the ones at offset.
func TestOpenRefusesAnotherRange(t *testing.T) {
	for name, a := range map[string]answer{
		"200":           {200, nil, "the whole object"},
		"another start": {206, map[string]string{"Content-Range": "bytes 0-4/100"}, "hello"},
		"no header":     {206, nil, "hello"},
	} {
		s, _ := newFake(t, a)
		if _, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{Version: "1"}, &store.Range{Offset: 10, Length: 5}); code(err) != toolerr.CodeUpstreamError {
			t.Errorf("%s: %v", name, err)
		}
	}
	s, _ := newFake(t, answer{200, nil, "the whole object"})
	body, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{Version: "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(body); string(b) != "the whole object" {
		t.Errorf("%q", b)
	}
}

// Every row of design §10.2, and nothing of upstream's text in any of them.
func TestErrorMapping(t *testing.T) {
	list := func(s *Store) error {
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		return err
	}
	stat := func(s *Store) error {
		_, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"})
		return err
	}
	open := func(s *Store) error {
		_, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{Version: "1"}, nil)
		return err
	}
	for _, c := range []struct {
		name      string
		do        func(*Store) error
		a         answer
		code      string
		retryable bool
		requests  int
		details   map[string]any
	}{
		{"requester pays, as measured", list, jsonError(400, "required"), toolerr.CodeRequesterPays, false, 1, map[string]any{"upstream_code": "required", "http_status": 400}},
		{"requester pays, as documented", stat, jsonError(400, "userProjectMissing"), toolerr.CodeRequesterPays, false, 1, nil},
		{"requester pays, in capitals", stat, jsonError(400, "UserProjectMissing"), toolerr.CodeRequesterPays, false, 1, nil},
		{"another 400", stat, jsonError(400, "invalid"), toolerr.CodeUpstreamError, false, 1, nil},
		{"403 list", list, jsonError(403, "forbidden"), toolerr.CodeAccessDenied, false, 1, map[string]any{"required_permission": "storage.objects.list", "request_id": "REQ-1"}},
		{"403 stat", stat, jsonError(403, "forbidden"), toolerr.CodeAccessDenied, false, 1, map[string]any{"required_permission": "storage.objects.get"}},
		{"404 list buckets", func(s *Store) error { _, err := s.ListBuckets(ctx, "", 1); return err }, jsonError(404, "notFound"), toolerr.CodeNotFound, false, 1, map[string]any{"what": "unknown"}},
		{"404 list", list, jsonError(404, "notFound"), toolerr.CodeNotFound, false, 1, map[string]any{"what": "bucket"}},
		{"404 stat", stat, jsonError(404, "notFound"), toolerr.CodeNotFound, false, 1, map[string]any{"what": "unknown"}},
		{"404 that is not JSON", stat, htmlError(404), toolerr.CodeUpstreamError, false, 1, nil},
		{"404 while reading", open, htmlError(404), toolerr.CodeObjectChanged, true, 1, nil},
		{"412 while reading", open, htmlError(412), toolerr.CodeObjectChanged, true, 1, nil},
		{"416 while reading", open, htmlError(416), toolerr.CodeObjectChanged, true, 1, nil},
		{"403 while reading", open, htmlError(403), toolerr.CodeAccessDenied, false, 1, nil},
		{"429", list, jsonError(429, "rateLimitExceeded"), toolerr.CodeRateLimited, true, 3, nil},
		{"503", list, jsonError(503, "backendError"), toolerr.CodeUpstreamError, true, 3, nil},
		{"408", list, htmlError(408), toolerr.CodeUpstreamError, true, 3, nil},
		{"a redirect", list, answer{302, map[string]string{"Location": "https://elsewhere.invalid/"}, ""}, toolerr.CodeUpstreamError, false, 1, map[string]any{"http_status": 302}},
		{"401 twice", list, jsonError(401, "authError"), toolerr.CodeAuthError, false, 2, map[string]any{"reason": "rejected"}},
	} {
		s, f := newFake(t, c.a)
		err := c.do(s)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != c.code || te.Retryable != c.retryable || len(f.requests) != c.requests {
			t.Errorf("%s: %v (retryable %v) after %d requests, want %s, %v, %d", c.name, err, te != nil && te.Retryable, len(f.requests), c.code, c.retryable, c.requests)
			continue
		}
		for k, v := range c.details {
			if te.Details[k] != v {
				t.Errorf("%s: details.%s = %v, want %v", c.name, k, te.Details[k], v)
			}
		}
		if strings.Contains(fmt.Sprintf("%+v", *te), "MARK") {
			t.Errorf("%s passes on upstream's text: %+v", c.name, *te)
		}
	}
}

// Content refused after its metadata was given: with a customer-managed key the
// key is the likely cause, and no permission of the reader's is named.
func TestARefusedKeyIsNamed(t *testing.T) {
	for _, c := range []struct {
		kms    bool
		status int
		named  bool
	}{{true, 403, true}, {false, 403, false}, {true, 404, false}, {true, 429, false}, {true, 503, false}} {
		s, _ := newFake(t, htmlError(c.status))
		_, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{Version: "1", KMS: c.kms}, nil)
		var te *mcptool.Error
		if !errors.As(err, &te) {
			t.Fatal(err)
		}
		_, permission := te.Details["required_permission"]
		if strings.Contains(te.Message, "service agent") != c.named || permission != (c.status == 403 && !c.named) {
			t.Errorf("%+v: %+v", c, *te)
		}
	}
}

func TestRecovery(t *testing.T) {
	ok := answer{status: 200, body: `{"kind":"storage#objects"}`}
	const replaced = "a rejected token is replaced once"
	for _, c := range []struct {
		name     string
		script   []answer
		requests int
		fails    bool
	}{
		{"after one 503", []answer{jsonError(503, ""), ok}, 2, false},
		{"after two", []answer{jsonError(503, ""), jsonError(429, ""), ok}, 3, false},
		{"not after three", []answer{jsonError(503, ""), jsonError(503, ""), jsonError(503, ""), ok}, 3, true},
		{"a long Retry-After is not waited for", []answer{{503, map[string]string{"Retry-After": "11"}, ""}, ok}, 1, true},
		{replaced, []answer{jsonError(401, ""), ok}, 2, false},
	} {
		s, f := newFake(t, c.script...)
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		if (err != nil) != c.fails || len(f.requests) != c.requests {
			t.Errorf("%s: %v after %d requests", c.name, err, len(f.requests))
			continue
		}
		if c.name == replaced && f.requests[1].Header.Get("Authorization") != "Bearer tok2" {
			t.Errorf("the second request carried %s", f.requests[1].Header.Get("Authorization"))
		}
	}
}

func TestACancelledCallIsCancelled(t *testing.T) {
	s, f := newFake(t, jsonError(503, ""))
	s.backoff = time.Hour
	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := s.List(cctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeCancelled {
		t.Errorf("while waiting to retry: %v", err)
	}
	if _, err := s.List(cctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeCancelled || len(f.requests) != 1 {
		t.Errorf("already cancelled: %v after %d requests", err, len(f.requests))
	}
}

func TestTransportFailures(t *testing.T) {
	s, _ := newFake(t, answer{status: 200})
	s.base = "http://127.0.0.1:1"
	_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable || strings.Contains(te.Message, "127.0.0.1") {
		t.Errorf("no server: %v", err)
	}

	// A body that stops part-way: not retried, and reported as retryable.
	stall := make(chan struct{})
	requests := make(chan struct{}, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		_, _ = io.WriteString(w, `{"items":[`)
		w.(http.Flusher).Flush()
		<-stall
	}))
	defer srv.Close()
	defer close(stall)
	s.base, s.idle = srv.URL, 50*time.Millisecond
	_, err = s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable || len(requests) != 1 {
		t.Errorf("a stalled body: %v after %d requests", err, len(requests))
	}
}

// No request may accept charges, whatever is asked for.
func TestNoRequestNamesAProjectToBill(t *testing.T) {
	s, f := newFake(t, answer{206, map[string]string{"Content-Range": "bytes 0-0/1"}, `{"size":"1","generation":"1"}`})
	_, _ = s.ListBuckets(ctx, "t", 1)
	_, _ = s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	_, _ = s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	_, _ = s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"})
	_, _ = s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{Version: "1"}, &store.Range{Length: 1})
	if len(f.requests) != 5 {
		t.Fatalf("%d requests, want 5", len(f.requests))
	}
	for _, r := range f.requests {
		if r.Header.Get("X-Goog-User-Project") != "" || r.URL.Query().Has("userProject") {
			t.Errorf("%s names a project to bill", r.URL)
		}
	}
}

// A refusal whose body never ends is still a refusal, and still retried.
func TestARefusalThatStalls(t *testing.T) {
	stall := make(chan struct{})
	status, requests := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":`)
		w.(http.Flusher).Flush()
		<-stall
	}))
	defer srv.Close()
	defer close(stall)
	for _, c := range []struct {
		status, requests int
		code             string
	}{{401, 2, toolerr.CodeAuthError}, {403, 1, toolerr.CodeAccessDenied}, {503, 3, toolerr.CodeUpstreamError}} {
		s, _ := newFake(t, answer{status: 200})
		s.base, s.idle = srv.URL, 50*time.Millisecond
		status, requests = c.status, 0
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := s.List(cctx, store.ListQuery{Bucket: "bkt", Max: 1})
		cancel()
		if code(err) != c.code || requests != c.requests {
			t.Errorf("%d: %v after %d requests, want %s after %d", c.status, err, requests, c.code, c.requests)
		}
	}
}

func TestTheWaitBetweenTries(t *testing.T) {
	after := func(v string) http.Header { return http.Header{"Retry-After": {v}} }
	if d, ok := pause(time.Millisecond, 1, after("7")); !ok || d != 7*time.Second {
		t.Errorf("Retry-After 7: %v, %v", d, ok)
	}
	if _, ok := pause(time.Millisecond, 1, after("11")); ok {
		t.Error("Retry-After 11 is waited for")
	}
	if d, ok := pause(time.Second, 2, nil); !ok || d < time.Second || d > 3*time.Second {
		t.Errorf("the second wait: %v, %v", d, ok)
	}
}
