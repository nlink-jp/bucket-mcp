package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"time"
)

// BodyIdle is how long a body may go without a byte (design §6.3).
const BodyIdle = 60 * time.Second

// ErrIdle is a body that stopped arriving.
var ErrIdle = errors.New("no data arrived in time")

// ErrRange is an answer that is not the range asked for.
var ErrRange = errors.New("the answer is not the requested range")

// IdleContext returns a context for one request whose body Guard will read;
// cancel it when the request fails.
func IdleContext(ctx context.Context) (context.Context, context.CancelCauseFunc) {
	return context.WithCancelCause(ctx)
}

type guarded struct {
	r      io.Reader
	c      io.Closer
	cancel context.CancelCauseFunc
	idle   time.Duration
	failed func(error) error
	timed  bool
}

// Guard reads body, which belongs to a request made with IdleContext: at most
// limit bytes (all of them when limit is negative), failing with ErrIdle when
// nothing arrives for idle. failed maps a read error; io.EOF passes.
func Guard(body io.ReadCloser, cancel context.CancelCauseFunc, limit int64, idle time.Duration, failed func(error) error) io.ReadCloser {
	var r io.Reader = body
	if limit >= 0 {
		r = io.LimitReader(body, limit)
	}
	return &guarded{r: r, c: body, cancel: cancel, idle: idle, failed: failed}
}

func (g *guarded) Read(p []byte) (int, error) {
	t := time.AfterFunc(g.idle, func() { g.cancel(ErrIdle) })
	n, err := g.r.Read(p)
	if !t.Stop() {
		g.timed = true
	}
	if err != nil && err != io.EOF {
		if g.timed {
			err = ErrIdle
		}
		err = g.failed(err)
	}
	return n, err
}

func (g *guarded) Close() error {
	// The connection is given up rather than drained: what remains may be large.
	g.cancel(nil)
	return g.c.Close()
}

var contentRange = regexp.MustCompile(`^bytes ([0-9]{1,19})-[0-9]{1,19}/(?:[0-9]{1,19}|\*)$`)

// CheckRange reports whether header, a Content-Range, starts at offset. A
// server that ignored Range sends none, and its body begins at byte 0.
func CheckRange(header string, offset int64) error {
	m := contentRange.FindStringSubmatch(header)
	if m == nil {
		return ErrRange
	}
	if start, err := strconv.ParseInt(m[1], 10, 64); err != nil || start != offset {
		return ErrRange
	}
	return nil
}

// Header writes r as a Range header.
func (r Range) Header() string {
	return fmt.Sprintf("bytes=%d-%d", r.Offset, r.Offset+r.Length-1)
}
