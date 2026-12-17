// Package batch saves the objects of a key range in one call (design §13).
//
// What a call handles is always an unbroken run from the start of the list, so
// one key says where the next call goes on: everything up to it was saved,
// failed or is a folder object, and nothing after it was touched.
package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

const (
	parallel = 16
	// maxInFlight bounds what is being fetched at a time; one object alone may
	// exceed it.
	maxInFlight = 16 << 20
	// MaxObject is the largest object a call takes, so that it can end in time.
	MaxObject = 64 << 20

	// A client may give a call up after 60 seconds, and stop the server.
	startFor = 40 * time.Second // no new object after this
	endAfter = 50 * time.Second
	// An object that ran this long and was not done at the end is a failure; a
	// younger one is left to the next call.
	giveUpAfter = 30 * time.Second

	maxFailures = 100
)

// Why a call stopped before the end of the list.
const (
	StoppedObjects  = "max_objects"
	StoppedBytes    = "max_bytes"
	StoppedTime     = "time"
	StoppedFailures = "failures"
	StoppedError    = "error"
)

// Query is what to save: the keys under Prefix between After and Before,
// neither included. Resume is the Last of the call this one goes on from.
type Query struct {
	Bucket, Prefix, After, Before string
	Resume                        string
}

// Limits bounds one call. Object is the largest object it takes.
type Limits struct {
	Objects int
	Bytes   int64
	Object  int64
}

// Sink is where the objects go; save.Batch is it. Write may be called from
// several goroutines at a time, the others not.
type Sink interface {
	// Write stores the n-th object and returns its file's name and SHA-256.
	Write(ctx context.Context, n int, key string, body io.Reader, size int64, crc32c string) (file, sha256 string, err error)
	// Index writes the index, one line per object saved or failed.
	Index(ctx context.Context, lines []byte) error
	// Remove deletes one file Write made.
	Remove(file string) error
	// Discard deletes everything the call made; no Write follows.
	Discard() error
}

// Item is one object that was saved, or failed with Err.
type Item struct {
	store.Entry
	File   string
	SHA256 string
	Err    *mcptool.Error
}

// Result is what a call did. Items are in the order of the keys. Stopped is ""
// when the list came to its end; otherwise the next call resumes from Last.
type Result struct {
	Items       []Item
	Folders     int // folder objects, which are not saved
	First, Last string
	Stopped     string
	Err         *mcptool.Error // what stopped it, with StoppedError
}

// item is one object being handled.
type item struct {
	Item
	folder  bool
	started time.Time
	// After it ended: undone says that it counts as not handled, for this
	// reason, and everything after it too.
	undone   string
	panicked any
}

type run struct {
	ctx   context.Context // the caller's
	ends  context.Context // ends with the call's time
	start time.Time
	s     store.Store
	dst   Sink
	q     Query
	l     Limits

	done     chan *item
	items    []*item
	inFlight int   // objects being fetched
	bytes    int64 // and their size
	begun    int   // objects ever fetched
	begunSum int64
	failures int
	halted   bool // an object met what stops the call
	panicked any  // what a fetch panicked with
	// explained is whether an access_denied was looked into already.
	explained atomic.Bool
}

// Run saves the objects of q. An error means that nothing is left of the call.
func Run(ctx context.Context, s store.Store, dst Sink, q Query, l Limits) (Result, error) {
	r := &run{ctx: ctx, start: time.Now(), s: s, dst: dst, q: q, l: l, done: make(chan *item, parallel)}
	ends, cancel := context.WithDeadline(ctx, r.start.Add(endAfter))
	defer cancel()
	r.ends = ends

	stopped, listErr := r.handle()
	if store.IsOutOfOrder(listErr) {
		cancel() // nothing will be kept
	}
	for r.inFlight > 0 {
		r.settle(<-r.done)
	}
	if r.panicked != nil {
		// Here it is within reach of the server's guard, which logs it and keeps
		// it to this call; in the fetch's own goroutine it would end the server.
		_ = dst.Discard()
		panic(r.panicked)
	}
	if c := store.Cancelled(ctx); c != nil {
		return Result{}, r.discard(c)
	}
	if store.IsOutOfOrder(listErr) {
		return Result{}, r.discard(listErr)
	}
	return r.finish(stopped, listErr)
}

// handle goes through the list and starts the fetches. It returns why it
// stopped, "" at the end of the list, and with StoppedError the list's error.
func (r *run) handle() (string, error) {
	last := r.q.After
	if r.q.Resume != "" {
		last = r.q.Resume
	}
	lq := store.ListQuery{Bucket: r.q.Bucket, Prefix: r.q.Prefix, Max: store.PageSize, After: last, Before: r.q.Before}
	for {
		page, err := r.s.List(r.ends, lq)
		switch {
		case err != nil && (r.ends.Err() == nil || store.IsOutOfOrder(err)):
			return StoppedError, err
		case err != nil:
			return StoppedTime, nil
		}
		for _, e := range page.Entries {
			if e.Key <= last {
				return StoppedError, store.OutOfOrder()
			}
			last = e.Key
			if why := r.take(e); why != "" {
				return why, nil
			}
		}
		if page.Next == "" {
			return "", nil
		}
		lq.Token = page.Next
	}
}

// stop says whether no further object may be taken, and why.
func (r *run) stop() string {
	for {
		select {
		case it := <-r.done:
			r.settle(it)
			continue
		default:
		}
		break
	}
	switch {
	case r.halted:
		return StoppedError
	case len(r.items) >= r.l.Objects:
		return StoppedObjects
	case r.ctx.Err() != nil || time.Since(r.start) >= startFor:
		return StoppedTime
	case r.failures >= maxFailures:
		return StoppedFailures
	}
	return ""
}

// take handles one object, or returns why it did not.
func (r *run) take(e store.Entry) string {
	if why := r.stop(); why != "" {
		return why
	}
	it := &item{Item: Item{Entry: e}}
	switch {
	case e.Size == 0 && strings.HasSuffix(e.Key, "/"):
		it.folder = true
		r.items = append(r.items, it)
		return ""
	case e.Size > r.l.Object:
		it.Err = mcptool.NewError(toolerr.CodeTooLarge, "the object is larger than download_objects takes; use download_object").With("size", e.Size).With("max", r.l.Object)
		r.items = append(r.items, it)
		r.failures++
		return ""
	// The first one always goes, or the next call would be no further.
	case r.begun > 0 && r.begunSum+e.Size > r.l.Bytes:
		return StoppedBytes
	}
	for r.inFlight >= parallel || r.inFlight > 0 && r.bytes+e.Size > maxInFlight {
		r.settle(<-r.done) // comes: every fetch ends with the call's time
		if why := r.stop(); why != "" {
			return why
		}
	}
	r.items = append(r.items, it)
	n := len(r.items)
	it.started = time.Now()
	r.begun, r.begunSum = r.begun+1, r.begunSum+e.Size
	r.inFlight, r.bytes = r.inFlight+1, r.bytes+e.Size
	go func() {
		defer func() {
			it.panicked = recover()
			r.done <- it
		}()
		it.File, it.SHA256, it.Err = r.fetch(n, e)
	}()
	return ""
}

// settle books an object whose fetch ended.
func (r *run) settle(it *item) {
	r.inFlight, r.bytes = r.inFlight-1, r.bytes-it.Size
	if it.panicked != nil {
		r.panicked, r.halted = it.panicked, true
		return
	}
	if it.Err == nil {
		return
	}
	switch {
	case it.Err.Code == toolerr.CodeCancelled && r.ends.Err() != nil:
		// The caller's own cancelling undoes the whole call anyway.
		if r.start.Add(endAfter).Sub(it.started) < giveUpAfter {
			it.undone = StoppedTime
			return
		}
		it.Err = mcptool.NewError(toolerr.CodeTimedOut, "the object was still arriving when the call's time was over; use download_object").AsRetryable()
	case !ofTheObject(it.Err):
		it.undone = StoppedError
		r.halted = true
		return
	}
	r.failures++
}

// ofTheObject reports whether an error concerns one object and leaves the
// others their chance. What is not listed stops the call.
func ofTheObject(err *mcptool.Error) bool {
	switch err.Code {
	case toolerr.CodeUpstreamError:
		return err.Details["stage"] != "credentials"
	case toolerr.CodeRateLimited, toolerr.CodeIntegrityFailed, toolerr.CodeAccessDenied, toolerr.CodeArchived,
		toolerr.CodeObjectChanged, toolerr.CodeNotFound, toolerr.CodeRequesterPays:
		return true
	}
	return false
}

// fetch gets one object. A failure that may pass is tried once more, and the
// call's first access_denied is looked into.
func (r *run) fetch(n int, e store.Entry) (file, sha256 string, _ *mcptool.Error) {
	attempt := func(p store.Pin) *mcptool.Error {
		body, err := r.s.Open(r.ends, store.Ref{Bucket: r.q.Bucket, Key: e.Key}, p, nil)
		if err != nil {
			return toolError(err)
		}
		defer func() { _ = body.Close() }()
		file, sha256, err = r.dst.Write(r.ends, n, e.Key, body, e.Size, e.CRC32C)
		return toolError(err)
	}
	err := attempt(e.Pin)
	if err != nil && ofTheObject(err) && (err.Retryable && err.Code == toolerr.CodeUpstreamError ||
		err.Code == toolerr.CodeRateLimited || err.Code == toolerr.CodeIntegrityFailed) {
		err = attempt(e.Pin)
	}
	if err != nil && err.Code == toolerr.CodeAccessDenied && r.explained.CompareAndSwap(false, true) {
		err = r.explain(e, attempt)
	}
	return file, sha256, err
}

// explain starts an object again from Stat, whose Pin knows about the KMS key
// that a list does not show: the refusal then names the permission.
func (r *run) explain(e store.Entry, attempt func(store.Pin) *mcptool.Error) *mcptool.Error {
	o, err := r.s.Stat(r.ends, store.Ref{Bucket: r.q.Bucket, Key: e.Key})
	if err != nil {
		return toolError(err)
	}
	if e.Generation != "" && o.Version != e.Generation || e.Generation == "" && o.ETag != e.ETag {
		return mcptool.NewError(toolerr.CodeObjectChanged, "the object changed after it was listed").AsRetryable()
	}
	return attempt(o.Pin)
}

func toolError(err error) *mcptool.Error {
	if err == nil {
		return nil
	}
	var e *mcptool.Error
	if errors.As(err, &e) {
		return e
	}
	return mcptool.NewError(toolerr.CodeInternalError, "an object could not be saved, for a reason nothing classified")
}

// finish decides what the call came to, once every fetch has ended.
func (r *run) finish(stopped string, listErr error) (Result, error) {
	out := Result{Stopped: stopped, Err: toolError(listErr)}
	for i, it := range r.items {
		if it.undone == "" {
			continue
		}
		out.Stopped, out.Err = it.undone, nil
		if it.undone == StoppedError {
			out.Err = it.Err
		}
		for _, later := range r.items[i:] {
			if later.File == "" {
				continue
			}
			if err := r.dst.Remove(later.File); err != nil {
				return Result{}, r.discard(err)
			}
		}
		r.items = r.items[:i]
		break
	}
	if len(r.items) == 0 {
		switch out.Stopped {
		case "":
			return out, nil
		case StoppedError:
			return Result{}, r.discard(out.Err)
		}
		return Result{}, r.discard(mcptool.NewError(toolerr.CodeUpstreamError, "the call's time was over before one object was saved; the provider or the network is slow").AsRetryable())
	}
	out.First, out.Last = r.items[0].Key, r.items[len(r.items)-1].Key
	saved := false
	for _, it := range r.items {
		if it.folder {
			out.Folders++
			continue
		}
		out.Items = append(out.Items, it.Item)
		saved = saved || it.Err == nil
	}
	if !saved { // there may be an empty folder
		if err := r.dst.Discard(); err != nil {
			return Result{}, err
		}
	}
	if len(out.Items) > 0 {
		if err := r.dst.Index(r.ctx, index(out.Items)); err != nil {
			return Result{}, r.discard(err)
		}
	}
	return out, nil
}

// discard deletes what the call made and returns why; a failure to delete is
// the more important news.
func (r *run) discard(why error) error {
	if err := r.dst.Discard(); err != nil {
		return err
	}
	return why
}

// line is one object in the index.
type line struct {
	File       string `json:"file,omitempty"`
	Key        string `json:"key"`
	Size       int64  `json:"size"`
	Updated    string `json:"updated,omitempty"`
	ETag       string `json:"etag,omitempty"`
	Generation string `json:"generation,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

func index(items []Item) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, it := range items {
		l := line{File: it.File, Key: it.Key, Size: it.Size, Updated: it.Updated, ETag: it.ETag, Generation: it.Generation, SHA256: it.SHA256}
		if it.Err != nil {
			l.File, l.SHA256, l.Code, l.Message = "", "", it.Err.Code, it.Err.Message
		}
		_ = enc.Encode(l) // cannot fail: strings and a number, into memory
	}
	return b.Bytes()
}
