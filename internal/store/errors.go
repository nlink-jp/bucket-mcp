package store

import (
	"context"
	"regexp"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// Upstream is the machine-readable part of a provider's refusal: all of it
// that may leave this server.
type Upstream struct {
	Status    int
	Code      string
	RequestID string
}

// What a provider's codes and request ids look like. Anything else is free
// text and is left out.
var (
	codePattern      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.=+/-]{1,128}$`)
)

// Details is u as an error's details; unknown parts are left out.
func (u Upstream) Details() map[string]any {
	d := map[string]any{}
	if u.Status > 0 {
		d["http_status"] = u.Status
	}
	if codePattern.MatchString(u.Code) {
		d["upstream_code"] = u.Code
	}
	if requestIDPattern.MatchString(u.RequestID) {
		d["request_id"] = u.RequestID
	}
	return d
}

// Cancelled is the answer when the caller's own ctx ended, and nil otherwise.
// Only ctx decides: an SDK reports our own time limits as cancellations too.
func Cancelled(ctx context.Context) *mcptool.Error {
	if ctx.Err() == nil {
		return nil
	}
	return mcptool.NewError(toolerr.CodeCancelled, "the call was cancelled")
}
