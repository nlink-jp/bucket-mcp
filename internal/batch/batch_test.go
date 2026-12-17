package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/save"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// shelf is a provider holding entries in order. open says what happens to a
// fetch, and how long it takes by sleeping; like the real ones it answers
// cancelled when its ctx has ended.
type shelf struct {
	store.Store
	entries []store.Entry
	open    func(ctx context.Context, e store.Entry, p store.Pin, try int) error
	list    func(ctx context.Context, page int) error
	stat    func(e store.Entry) (store.Object, error)
	raw     bool // answer as entries stand, without the order a provider checks

	mu        sync.Mutex
	opens     map[string]int
	lastOpen  time.Time
	lists     int
	stats     []string
	now, most int
	nowBytes  int64
	overfull  bool // more than maxInFlight, with more than one object
}

func fail(code string) *mcptool.Error { return mcptool.NewError(code, "theirs") }

// wait sleeps, or reports that ctx ended first.
func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return store.Cancelled(ctx)
	}
}

func (s *shelf) List(ctx context.Context, q store.ListQuery) (store.Page, error) {
	s.mu.Lock()
	s.lists++
	n := s.lists
	s.mu.Unlock()
	if s.list != nil {
		if err := s.list(ctx, n); err != nil {
			return store.Page{}, err
		}
	}
	at, _ := strconv.Atoi(q.Token)
	if q.Token == "" && !s.raw {
		for at < len(s.entries) && s.entries[at].Key <= q.After {
			at++
		}
	}
	end := min(at+q.Max, len(s.entries))
	p := store.Page{Entries: slices.Clone(s.entries[at:end])}
	if end < len(s.entries) {
		p.Next = strconv.Itoa(end)
	}
	if s.raw {
		return p, nil
	}
	return q.Within(p)
}

func (s *shelf) Open(ctx context.Context, r store.Ref, p store.Pin, rng *store.Range) (io.ReadCloser, error) {
	i := slices.IndexFunc(s.entries, func(e store.Entry) bool { return e.Key == r.Key }) // they may be out of order
	if i < 0 || rng != nil || p == (store.Pin{}) {
		return nil, fail("bad_call")
	}
	e := s.entries[i]
	s.mu.Lock()
	if s.opens == nil {
		s.opens = map[string]int{}
	}
	s.opens[r.Key]++
	try := s.opens[r.Key]
	s.lastOpen = time.Now()
	s.now, s.nowBytes = s.now+1, s.nowBytes+e.Size
	s.most, s.overfull = max(s.most, s.now), s.overfull || s.now > 1 && s.nowBytes > maxInFlight
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		s.now, s.nowBytes = s.now-1, s.nowBytes-e.Size
		s.mu.Unlock()
	}
	if s.open != nil {
		if err := s.open(ctx, e, p, try); err != nil {
			release()
			return nil, err
		}
	}
	return body{strings.NewReader(r.Key), release}, nil
}

type body struct {
	io.Reader
	close func()
}

func (b body) Close() error { b.close(); return nil }

func (s *shelf) Stat(_ context.Context, r store.Ref) (store.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats = append(s.stats, r.Key)
	return s.stat(store.Entry{Key: r.Key})
}

// memory is a Sink that keeps what it gets.
type memory struct {
	mu        sync.Mutex
	given     []string // size and checksum of each Write
	files     map[string]string
	index     []byte
	discarded bool
	write     func(key string) error
	failIndex error
	failRm    error
}

func (m *memory) Write(ctx context.Context, n int, key string, body io.Reader, size int64, crc32c string) (string, string, error) {
	m.mu.Lock()
	m.given = append(m.given, fmt.Sprint(key, " ", size, " ", crc32c))
	m.mu.Unlock()
	b, err := io.ReadAll(body)
	if c := store.Cancelled(ctx); c != nil {
		return "", "", c
	}
	if err == nil && m.write != nil {
		err = m.write(key)
	}
	if err != nil {
		return "", "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = map[string]string{}
	}
	file := fmt.Sprintf("%06d", n)
	if _, there := m.files[file]; there || m.discarded {
		return "", "", fail("bad_write")
	}
	m.files[file] = string(b)
	return file, "sum of " + string(b), nil
}

func (m *memory) Index(ctx context.Context, lines []byte) error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	m.index = lines
	return m.failIndex
}

func (m *memory) Remove(file string) error { delete(m.files, file); return m.failRm }

func (m *memory) Discard() error { m.files, m.discarded = nil, true; return nil }

func entry(key string, size int64) store.Entry {
	return store.Entry{Key: key, Size: size, ETag: "e", Pin: store.Pin{ETag: `"e"`}}
}

func numbered(n int) []store.Entry {
	out := make([]store.Entry, n)
	for i := range out {
		out[i] = entry(fmt.Sprintf("p/%05d", i), 10)
	}
	return out
}

var wide = Limits{Objects: 10000, Bytes: 1 << 30, Object: MaxObject}

// check holds one call's result against what the shelf holds: an unbroken run
// after resume, each object saved, failed or a folder, and the sink with
// exactly the files and the index the result tells of.
func check(t *testing.T, s *shelf, m *memory, q Query, r Result) {
	t.Helper()
	var want, got, wantIndex, lines []string
	folders := 0
	for _, e := range s.entries {
		switch {
		case r.Last == "" || e.Key <= max(q.After, q.Resume) || e.Key > r.Last || q.Before != "" && e.Key >= q.Before:
		case e.Size == 0 && strings.HasSuffix(e.Key, "/"):
			folders++
		default:
			want = append(want, e.Key)
		}
	}
	files := map[string]string{}
	for _, it := range r.Items {
		got = append(got, it.Key)
		code := ""
		if it.Err != nil {
			code = it.Err.Code
			if it.File != "" {
				t.Errorf("%q failed and has a file", it.Key)
			}
		} else {
			files[it.File] = it.Key
		}
		wantIndex = append(wantIndex, it.Key+"|"+it.File+"|"+code+"|"+it.SHA256)
	}
	if !slices.Equal(got, want) || r.Folders != folders {
		t.Errorf("handled %d and %d folders, want %d and %d", len(got), r.Folders, len(want), folders)
	}
	if !maps.Equal(m.files, files) {
		t.Errorf("the folder has %d files, want %d", len(m.files), len(files))
	}
	dec := json.NewDecoder(bytes.NewReader(m.index))
	for dec.More() {
		var l line
		if err := dec.Decode(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l.Key+"|"+l.File+"|"+l.Code+"|"+l.SHA256)
	}
	if !slices.Equal(lines, wantIndex) {
		t.Errorf("the index has %d lines, want %d", len(lines), len(wantIndex))
	}
	if (r.Err != nil) != (r.Stopped == StoppedError) {
		t.Errorf("stopped by %q with %v", r.Stopped, r.Err)
	}
}

// through goes on to the end, and returns why each call stopped.
func through(t *testing.T, s *shelf, q Query, l Limits) []string {
	t.Helper()
	var stops []string
	for {
		m := &memory{}
		r, err := Run(context.Background(), s, m, q, l)
		if err != nil {
			t.Fatal(err)
		}
		check(t, s, m, q, r)
		if t.Failed() {
			return stops
		}
		var bytes int64
		for _, it := range r.Items {
			if it.Err == nil {
				bytes += it.Size
			}
		}
		if bytes > l.Bytes && len(m.files) > 1 {
			t.Fatalf("%d bytes of at most %d", bytes, l.Bytes)
		}
		if r.Stopped == "" {
			return stops
		}
		if stops = append(stops, r.Stopped); r.Last <= q.Resume || len(stops) > 10000 {
			t.Fatalf("no further: %v", stops)
		}
		q.Resume = r.Last
	}
}

func TestEveryObjectIsHandledOnce(t *testing.T) {
	entries := numbered(2500)
	for i := range entries {
		switch i % 50 {
		case 7:
			entries[i].Key += "/" // a folder
			entries[i].Size = 0
		case 8:
			entries[i].Size = MaxObject + 1
		case 9:
			entries[i].Key += "/" // not one: it has content
		case 10:
			entries[i].Key += "\x00\r\n"
		}
	}
	scrambled := func(longest time.Duration) func(context.Context, store.Entry, store.Pin, int) error {
		return func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			return wait(ctx, time.Duration(rand.Int64N(int64(longest))))
		}
	}
	for _, c := range []struct {
		name  string
		l     Limits
		q     Query
		open  func(context.Context, store.Entry, store.Pin, int) error
		stops string // "" for none
	}{
		{"in one call", wide, Query{}, scrambled(100 * time.Millisecond), ""},
		{"by count", Limits{333, 1 << 30, MaxObject}, Query{}, scrambled(time.Second), StoppedObjects},
		{"by count, one more than there are", Limits{2501, 1 << 30, MaxObject}, Query{}, nil, ""},
		{"by count, exactly", Limits{2500, 1 << 30, MaxObject}, Query{}, nil, ""},
		{"by bytes", Limits{10000, 1234, MaxObject}, Query{}, scrambled(time.Second), StoppedBytes},
		{"by bytes below one object", Limits{10000, 1, MaxObject}, Query{After: "p/00100", Before: "p/00200"}, nil, StoppedBytes},
		{"by time", wide, Query{}, scrambled(4 * time.Second), StoppedTime},
		{"by slow objects", wide, Query{Before: "p/00400"}, scrambled(25 * time.Second), StoppedTime},
		{"by failures", wide, Query{}, func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if e.Key[len("p/0000")]%3 == 0 {
				return fail(toolerr.CodeNotFound)
			}
			return nil
		}, StoppedFailures},
		{"one by one", Limits{1, 1 << 30, MaxObject}, Query{After: "p/00990", Before: "p/01020"}, nil, StoppedObjects},
		{"a range", Limits{100, 1 << 30, MaxObject}, Query{After: "p/0030", Before: "p/02222"}, nil, StoppedObjects},
		{"nothing", wide, Query{After: "q"}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c.q.Bucket, c.q.Prefix = "bkt", "p/"
				stops := through(t, &shelf{entries: entries, open: c.open}, c.q, c.l)
				if (c.stops == "") != (len(stops) == 0) || slices.ContainsFunc(stops, func(s string) bool { return s != c.stops }) {
					t.Errorf("stopped by %v, want %q", stops, c.stops)
				}
			})
		})
	}
}

func code(err error) string {
	var e *mcptool.Error
	if !errors.As(err, &e) {
		return fmt.Sprint(err)
	}
	return e.Code
}

// failAt makes the fetches of some objects fail, by their index.
func failAt(errs map[int]*mcptool.Error) func(context.Context, store.Entry, store.Pin, int) error {
	return func(_ context.Context, e store.Entry, _ store.Pin, _ int) error {
		n, _ := strconv.Atoi(strings.TrimPrefix(e.Key, "p/"))
		if err := errs[n]; err != nil {
			return err
		}
		return nil
	}
}

func TestOneFailureLeavesTheOthers(t *testing.T) {
	for _, c := range []struct {
		err   *mcptool.Error
		opens int
	}{
		{fail(toolerr.CodeArchived), 1}, {fail(toolerr.CodeObjectChanged).AsRetryable(), 1}, {fail(toolerr.CodeNotFound), 1},
		{fail(toolerr.CodeRequesterPays), 1}, {fail(toolerr.CodeUpstreamError), 1},
		{fail(toolerr.CodeUpstreamError).AsRetryable(), 2}, {fail(toolerr.CodeRateLimited), 2}, {fail(toolerr.CodeIntegrityFailed).AsRetryable(), 2},
	} {
		s, m := &shelf{entries: numbered(50), open: failAt(map[int]*mcptool.Error{20: c.err})}, &memory{}
		r, err := Run(context.Background(), s, m, Query{}, wide)
		if err != nil || r.Stopped != "" || len(r.Items) != 50 || r.Items[20].Err != c.err || s.opens["p/00020"] != c.opens || len(m.files) != 49 {
			t.Errorf("%v: %v, %+v, %d tries", c.err, err, r.Items[20], s.opens["p/00020"])
		}
		check(t, s, m, Query{}, r)
	}

	// The second try can succeed.
	s, m := &shelf{entries: numbered(3)}, &memory{}
	s.open = func(_ context.Context, _ store.Entry, _ store.Pin, try int) error {
		if try == 1 {
			return fail(toolerr.CodeRateLimited)
		}
		return nil
	}
	if r, err := Run(context.Background(), s, m, Query{}, wide); err != nil || len(m.files) != 3 || r.Items[0].Err != nil {
		t.Errorf("%+v, %v", r, err)
	}

	// When all fail there is an index and no folder.
	s, m = &shelf{entries: numbered(3), open: func(context.Context, store.Entry, store.Pin, int) error { return fail(toolerr.CodeNotFound) }}, &memory{}
	r, err := Run(context.Background(), s, m, Query{}, wide)
	if err != nil || !m.discarded || bytes.Count(m.index, []byte("\n")) != 3 || r.Stopped != "" {
		t.Errorf("%+v, %v, %s", r, err, m.index)
	}

	// Too large is a failure without a request.
	s, m = &shelf{entries: []store.Entry{entry("a", 11), entry("b", 10)}}, &memory{}
	r, err = Run(context.Background(), s, m, Query{}, Limits{10, 1, 10})
	if err != nil || s.opens["a"] != 0 || s.opens["b"] != 1 || r.Items[0].Err.Code != toolerr.CodeTooLarge || fmt.Sprint(r.Items[0].Err.Details) != "map[max:10 size:11]" {
		t.Errorf("%+v, %v", r, err)
	}
}

// What no object is to blame for stops the call; what was handled before it
// stays, what came after it goes.
func TestWhatStopsACall(t *testing.T) {
	credentials := fail(toolerr.CodeUpstreamError).With("stage", "credentials").AsRetryable()
	for _, stop := range []*mcptool.Error{fail(toolerr.CodeAuthError), credentials, fail(toolerr.CodeWriteFailed), fail(toolerr.CodeFileExists), fail("work_dir_denied"), fail(toolerr.CodeInternalError)} {
		// 45 comes when the list is used up; 20 is seen before 30 in key order
		// though it happens later.
		for _, at := range [][]int{{30}, {45}, {49}, {20, 30}} {
			for _, l := range []Limits{wide, {50, 1 << 30, MaxObject}, {40, 1 << 30, MaxObject}} {
				synctest.Test(t, func(t *testing.T) {
					s := &shelf{entries: numbered(50)}
					s.open = func(ctx context.Context, e store.Entry, p store.Pin, try int) error {
						if e.Key == "p/00020" {
							_ = wait(ctx, time.Second)
						}
						errs := map[int]*mcptool.Error{}
						for _, n := range at {
							errs[n] = stop.With("object", n)
						}
						return failAt(errs)(ctx, e, p, try)
					}
					m := &memory{}
					r, err := Run(context.Background(), s, m, Query{}, l)
					if err != nil {
						t.Fatal(err)
					}
					check(t, s, m, Query{}, r)
					if at[0] >= l.Objects { // never reached
						if r.Stopped != StoppedObjects {
							t.Errorf("%v at %v of %d: %s", stop, at, l.Objects, r.Stopped)
						}
						return
					}
					if r.Stopped != StoppedError || r.Err.Code != stop.Code || r.Err.Details["object"] != at[0] || r.Last != fmt.Sprintf("p/%05d", at[0]-1) || s.opens[fmt.Sprintf("p/%05d", at[0])] != 1 {
						t.Errorf("%v at %v: %s %v, last %s, %d tries", stop, at, r.Stopped, r.Err, r.Last, s.opens[fmt.Sprintf("p/%05d", at[0])])
					}
					// Put right, the next call has the rest.
					s.open = nil
					if stops := through(t, s, Query{Resume: r.Last}, wide); len(stops) != 0 {
						t.Errorf("then %v", stops)
					}
				})
			}
		}
		// Nothing handled: the error itself, and nothing left.
		s, m := &shelf{entries: numbered(50), open: failAt(map[int]*mcptool.Error{0: stop})}, &memory{}
		if _, err := Run(context.Background(), s, m, Query{}, wide); err != stop || !m.discarded || m.index != nil {
			t.Errorf("%v: %v", stop, err)
		}
	}

	// After it nothing more is begun: there is room for 16, and 10 stops it.
	synctest.Test(t, func(t *testing.T) {
		s := &shelf{entries: numbered(200), open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if e.Key == "p/00010" {
				return fail(toolerr.CodeAuthError)
			}
			return wait(ctx, time.Second)
		}}
		if _, err := Run(context.Background(), s, &memory{}, Query{}, wide); err != nil || len(s.opens) > 2*parallel {
			t.Errorf("%v, %d begun", err, len(s.opens))
		}
	})

	// The same from the Sink.
	s, m := &shelf{entries: numbered(50)}, &memory{write: func(key string) error {
		if key == "p/00010" {
			return fail(toolerr.CodeWriteFailed)
		}
		return nil
	}}
	r, err := Run(context.Background(), s, m, Query{}, wide)
	if err != nil || r.Stopped != StoppedError || r.Last != "p/00009" {
		t.Errorf("%+v, %v", r, err)
	}
	check(t, s, m, Query{}, r)

	// A folder object after the one that stops is undone as well.
	s, m = &shelf{entries: []store.Entry{entry("a", 1), entry("b", 1), entry("c/", 0)}, open: func(_ context.Context, e store.Entry, _ store.Pin, _ int) error {
		if e.Key == "b" {
			return fail(toolerr.CodeAuthError)
		}
		return nil
	}}, &memory{}
	if r, err = Run(context.Background(), s, m, Query{}, wide); err != nil || r.Folders != 0 || r.Last != "a" {
		t.Errorf("%+v, %v", r, err)
	}
}

func TestAListsFailure(t *testing.T) {
	theirs := fail(toolerr.CodeUpstreamError).AsRetryable()
	s, m := &shelf{entries: numbered(2500), list: func(_ context.Context, page int) error {
		if page == 2 {
			return theirs
		}
		return nil
	}}, &memory{}
	r, err := Run(context.Background(), s, m, Query{}, wide)
	if err != nil || r.Stopped != StoppedError || r.Err != theirs || r.Last != "p/00999" {
		t.Fatalf("%s %v %s, %v", r.Stopped, r.Err, r.Last, err)
	}
	check(t, s, m, Query{}, r)

	// An object left to the next call comes before the list's failure: the time
	// is what stopped the call, and there is no error to tell.
	synctest.Test(t, func(t *testing.T) {
		s := &shelf{entries: numbered(1500), list: func(ctx context.Context, page int) error {
			if page == 2 {
				_ = wait(ctx, 20*time.Second)
				return theirs
			}
			return nil
		}, open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			switch {
			case e.Key == "p/00990":
				return wait(ctx, time.Hour)
			case e.Key < "p/00990":
				return wait(ctx, 400*time.Millisecond) // 990 of them take 25 seconds
			}
			return nil
		}}
		m := &memory{}
		r, err := Run(context.Background(), s, m, Query{}, wide)
		if err != nil || r.Stopped != StoppedTime || r.Err != nil || r.Last != "p/00989" {
			t.Errorf("%v: %s %v, last %s", err, r.Stopped, r.Err, r.Last)
		}
		check(t, s, m, Query{}, r)
	})

	s = &shelf{entries: numbered(5), list: func(context.Context, int) error { return theirs }}
	if _, err := Run(context.Background(), s, &memory{}, Query{}, wide); err != theirs {
		t.Errorf("%v", err)
	}
}

// A list out of order leaves nothing and no way to go on, wherever it shows.
func TestAListOutOfOrder(t *testing.T) {
	for _, at := range []int{1, 500, 1000} { // in a page, and where two meet
		for _, same := range []bool{false, true} {
			entries := numbered(1500)
			entries[at].Key = entries[at-1].Key
			if !same {
				entries[at].Key = "p/"
			}
			m := &memory{}
			_, err := Run(context.Background(), &shelf{entries: entries, raw: true}, m, Query{}, wide)
			if !store.IsOutOfOrder(err) || !m.discarded || m.index != nil {
				t.Errorf("%d: %v", at, err)
			}
		}
	}
	// One before the key the call goes on from, at the head of the second page.
	entries := numbered(1500)
	entries[1002].Key = "p/000005"
	if _, err := Run(context.Background(), &shelf{entries: entries}, &memory{}, Query{Resume: "p/00001"}, wide); !store.IsOutOfOrder(err) {
		t.Errorf("%v", err)
	}
	// Before the start, and as the provider's own check tells it.
	if _, err := Run(context.Background(), &shelf{entries: numbered(3), raw: true}, &memory{}, Query{Resume: "p/00001"}, wide); !store.IsOutOfOrder(err) {
		t.Errorf("%v", err)
	}
	entries = numbered(1500)
	entries[1400].Key = "p/"
	m := &memory{}
	if _, err := Run(context.Background(), &shelf{entries: entries}, m, Query{Before: "q"}, wide); !store.IsOutOfOrder(err) || !m.discarded {
		t.Errorf("%v", err)
	}
}

// The first access_denied is looked into, and only that one.
func TestAccessDenied(t *testing.T) {
	denied, named := fail(toolerr.CodeAccessDenied), fail(toolerr.CodeAccessDenied).With("required_permission", "kms:Decrypt")
	open := func(_ context.Context, _ store.Entry, p store.Pin, _ int) error {
		if p.KMS {
			return named
		}
		return denied
	}
	s := &shelf{entries: numbered(30), open: open, stat: func(store.Entry) (store.Object, error) {
		return store.Object{ETag: "e", Version: "v", Pin: store.Pin{ETag: `"e"`, KMS: true}}, nil
	}}
	r, err := Run(context.Background(), s, &memory{}, Query{}, wide)
	if err != nil || len(s.stats) != 1 {
		t.Fatalf("%v, %v", err, s.stats)
	}
	for _, it := range r.Items {
		want, tries := denied, 1
		if it.Key == s.stats[0] {
			want, tries = named, 2
		}
		if it.Err != want || s.opens[it.Key] != tries {
			t.Errorf("%s: %v, %d tries", it.Key, it.Err, s.opens[it.Key])
		}
	}

	// What the list says of an object is what its content is held against, also
	// when it was looked into.
	e := store.Entry{Key: "a", Size: 1, ETag: "e", CRC32C: "AAAAAA==", Pin: store.Pin{ETag: "old"}}
	m := &memory{}
	s = &shelf{entries: []store.Entry{e}, stat: func(store.Entry) (store.Object, error) {
		return store.Object{Size: 2, ETag: "e", CRC32C: "other", Pin: store.Pin{ETag: "new"}}, nil
	}, open: func(_ context.Context, _ store.Entry, p store.Pin, _ int) error {
		if p.ETag == "old" {
			return denied
		}
		return nil
	}}
	if _, err := Run(context.Background(), s, m, Query{}, wide); err != nil || fmt.Sprint(m.given) != "[a 1 AAAAAA==]" {
		t.Errorf("%v, %v", err, m.given)
	}

	for name, c := range map[string]struct {
		entry store.Entry
		stat  func(store.Entry) (store.Object, error)
		want  string // "" saved
	}{
		"allowed after all": {entry("a", 1), func(store.Entry) (store.Object, error) {
			return store.Object{ETag: "e", Pin: store.Pin{ETag: "ok"}}, nil
		}, ""},
		"another ETag": {entry("a", 1), func(store.Entry) (store.Object, error) { return store.Object{ETag: "f"}, nil }, toolerr.CodeObjectChanged},
		"another generation": {store.Entry{Key: "a", Size: 1, ETag: "e", Generation: "1", Pin: store.Pin{Version: "1"}}, func(store.Entry) (store.Object, error) {
			return store.Object{ETag: "e", Version: "2"}, nil
		}, toolerr.CodeObjectChanged},
		"gone": {entry("a", 1), func(store.Entry) (store.Object, error) { return store.Object{}, fail(toolerr.CodeNotFound) }, toolerr.CodeNotFound},
	} {
		s := &shelf{entries: []store.Entry{c.entry}, stat: c.stat, open: func(_ context.Context, _ store.Entry, p store.Pin, _ int) error {
			if p.ETag == "ok" {
				return nil
			}
			return denied
		}}
		r, err := Run(context.Background(), s, &memory{}, Query{}, wide)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Items[0].Err; c.want == "" && got != nil || c.want != "" && (got == nil || got.Code != c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestTheTime(t *testing.T) {
	ctx := context.Background()
	// One object never answers: at the end it is a failure, the others are
	// saved, and nothing is left out.
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s := &shelf{entries: numbered(60), open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if e.Key == "p/00003" {
				return wait(ctx, time.Hour)
			}
			return nil
		}}
		m := &memory{}
		r, err := Run(ctx, s, m, Query{}, wide)
		if err != nil || time.Since(start) != endAfter || r.Stopped != "" || len(m.files) != 59 || r.Items[3].Err.Code != toolerr.CodeTimedOut || !r.Items[3].Err.Retryable {
			t.Errorf("%v after %v: %+v", err, time.Since(start), r.Items[3])
		}
		check(t, s, m, Query{}, r)
	})
	// Nothing begins after 40 seconds, though there is room.
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s := &shelf{entries: numbered(3000), open: func(ctx context.Context, _ store.Entry, _ store.Pin, _ int) error {
			return wait(ctx, 500*time.Millisecond)
		}}
		m := &memory{}
		r, err := Run(ctx, s, m, Query{}, wide)
		if err != nil || r.Stopped != StoppedTime || len(m.files) != 16*2*40 || s.lastOpen.Sub(start) >= startFor || time.Since(start) != startFor {
			t.Errorf("%v: %s, %d files, last begun after %v, over after %v", err, r.Stopped, len(m.files), s.lastOpen.Sub(start), time.Since(start))
		}
	})
	// What began at 39 and does not end is left to the next call, which gets it.
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s := &shelf{entries: numbered(2000), open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if d := time.Since(start); d >= 39*time.Second && d < endAfter {
				return wait(ctx, time.Hour)
			}
			return wait(ctx, 500*time.Millisecond)
		}}
		m := &memory{}
		r, err := Run(ctx, s, m, Query{}, wide)
		// 16 at a time, two rounds a second, for 39 seconds.
		if err != nil || r.Stopped != StoppedTime || len(m.files) != 16*2*39 || s.lastOpen.Sub(start) >= startFor || time.Since(start) != endAfter {
			t.Errorf("%v: %s, %d files, last begun after %v, over after %v", err, r.Stopped, len(m.files), s.lastOpen.Sub(start), time.Since(start))
		}
		check(t, s, m, Query{}, r)
		for _, it := range r.Items {
			if it.Err != nil {
				t.Errorf("%s: %v", it.Key, it.Err)
			}
		}
		if stops := through(t, s, Query{Resume: r.Last}, wide); len(stops) != 0 {
			t.Errorf("then %v", stops)
		}
	})
	// On either side of 30 seconds.
	for _, c := range []struct {
		began time.Duration
		want  string
	}{{20 * time.Second, ""}, {20*time.Second + 1, StoppedTime}} {
		synctest.Test(t, func(t *testing.T) {
			s := &shelf{entries: numbered(1001), list: func(ctx context.Context, page int) error {
				if page == 2 {
					return wait(ctx, c.began)
				}
				return nil
			}, open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
				if e.Key == "p/01000" {
					return wait(ctx, time.Hour)
				}
				return nil
			}}
			m := &memory{}
			r, err := Run(ctx, s, m, Query{}, wide)
			if err != nil || r.Stopped != c.want || (c.want == "") != (len(r.Items) == 1001) {
				t.Errorf("%v: %v, %q, %d", c.began, err, r.Stopped, len(r.Items))
			}
			check(t, s, m, Query{}, r)
		})
	}
	// An error before the end in key order counts, not the time.
	synctest.Test(t, func(t *testing.T) {
		s := &shelf{entries: numbered(10), open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if e.Key == "p/00005" {
				_ = wait(ctx, 45*time.Second)
				return fail(toolerr.CodeAuthError)
			}
			return nil
		}}
		r, err := Run(ctx, s, &memory{}, Query{}, wide)
		if err != nil || r.Stopped != StoppedError || r.Last != "p/00004" {
			t.Errorf("%v, %+v", err, r)
		}
	})
	// A list that stalls: what was handled is kept, and nothing is an error.
	for _, stalls := range []int{1, 2} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			s := &shelf{entries: numbered(1500), list: func(ctx context.Context, page int) error {
				if page == stalls {
					return wait(ctx, time.Hour)
				}
				return nil
			}}
			m := &memory{}
			r, err := Run(ctx, s, m, Query{}, wide)
			if time.Since(start) != endAfter {
				t.Errorf("over after %v", time.Since(start))
			}
			if stalls == 1 {
				if e := new(mcptool.Error); !errors.As(err, &e) || e.Code != toolerr.CodeUpstreamError || !e.Retryable || !m.discarded {
					t.Errorf("%v", err)
				}
				return
			}
			if err != nil || r.Stopped != StoppedTime || r.Last != "p/00999" {
				t.Errorf("%v, %s %s", err, r.Stopped, r.Last)
			}
		})
	}
}

func TestHowManyAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := func(ctx context.Context, _ store.Entry, _ store.Pin, _ int) error {
			return wait(ctx, time.Duration(1+rand.IntN(1000))*time.Millisecond)
		}
		s := &shelf{entries: numbered(200), open: slow}
		if stops := through(t, s, Query{}, wide); len(stops) != 0 || s.most != parallel {
			t.Errorf("%v, %d at a time", stops, s.most)
		}
		entries := numbered(100)
		for i := range entries {
			entries[i].Size = 5 << 20
		}
		entries[40].Size = 40 << 20 // more than may be under way, alone
		s = &shelf{entries: entries, open: slow}
		if stops := through(t, s, Query{}, wide); len(stops) != 0 || s.overfull || s.most != 3 {
			t.Errorf("%v, overfull %v, %d at a time", stops, s.overfull, s.most)
		}
	})
}

// Cancelled, a call leaves nothing: no file, no index, and no fetch running.
func TestACancelledCall(t *testing.T) {
	for _, after := range []time.Duration{0, 1500 * time.Millisecond, 39 * time.Second, 45 * time.Second} {
		synctest.Test(t, func(t *testing.T) { // which fails if a goroutine is left
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(after, cancel)
			if after == 0 {
				cancel()
			}
			s := &shelf{entries: numbered(5000)}
			s.entries[600].Size = 0
			s.open = func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
				if e.Size == 0 {
					return wait(ctx, time.Hour)
				}
				return wait(ctx, time.Second)
			}
			m := &memory{}
			start := time.Now()
			_, err := Run(ctx, s, m, Query{}, wide)
			if code(err) != toolerr.CodeCancelled || !m.discarded || m.index != nil || s.now != 0 || time.Since(start) != after {
				t.Errorf("%v: %v after %v, %d running", after, err, time.Since(start), s.now)
			}
		})
	}
}

// A folder that would not match its index is not returned as a success.
func TestWhenTheSinkFails(t *testing.T) {
	theirs := fail(toolerr.CodeWriteFailed)
	m := &memory{failIndex: theirs}
	if _, err := Run(context.Background(), &shelf{entries: numbered(5)}, m, Query{}, wide); err != theirs || !m.discarded {
		t.Errorf("%v", err)
	}
	m = &memory{failRm: theirs}
	synctest.Test(t, func(t *testing.T) {
		s := &shelf{entries: numbered(5), open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if e.Key == "p/00002" {
				_ = wait(ctx, time.Second)
				return fail(toolerr.CodeAuthError)
			}
			return nil
		}}
		if _, err := Run(context.Background(), s, m, Query{}, wide); err != theirs || !m.discarded {
			t.Errorf("%v", err)
		}
	})
}

// A panic in a fetch comes out of Run, where the server keeps it to the call,
// after everything was deleted.
func TestAPanicStaysInTheCall(t *testing.T) {
	s := &shelf{entries: numbered(50), open: func(_ context.Context, e store.Entry, _ store.Pin, _ int) error {
		if e.Key == "p/00002" {
			panic("ours")
		}
		return nil
	}}
	m := &memory{}
	defer func() {
		if v := recover(); v != "ours" || !m.discarded || m.index != nil || s.now > 1 { // the one that panicked did not release
			t.Errorf("%v, discarded %v, %d running", v, m.discarded, s.now)
		}
	}()
	_, _ = Run(context.Background(), s, m, Query{}, wide)
	t.Error("Run returned")
}

// anywhere is a work directory that nothing speaks against.
type anywhere struct{}

func (anywhere) Validate(dir string) (string, error)       { return dir, nil }
func (anywhere) CheckBeneath(string) error                 { return nil }
func (anywhere) LocalPath(string, string) (string, string) { return "", "" }

// With the real Sink: cancelled at any moment, the directory is as it was.
func TestACancelledCallLeavesNoFile(t *testing.T) {
	for i := range 60 {
		dir := t.TempDir()
		dst, err := save.OpenBatch(anywhere{}, dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		entries := numbered(400)
		for i := range entries {
			entries[i].Size = int64(len(entries[i].Key)) // what the shelf gives
		}
		s := &shelf{entries: entries, open: func(ctx context.Context, e store.Entry, _ store.Pin, _ int) error {
			if e.Key == fmt.Sprintf("p/%05d", i*6) {
				cancel()
			}
			return nil
		}}
		_, err = Run(ctx, s, dst, Query{}, wide)
		es, _ := os.ReadDir(filepath.Join(dir, save.Subdir))
		if code(err) != toolerr.CodeCancelled || len(es) != 0 || s.now != 0 {
			t.Errorf("at %d: %v, left %v, %d running", i*6, err, es, s.now)
		}
		cancel()
		_ = dst.Close()
	}
}
