package gcsstore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// refusal maps an answer other than 200 and 206, whose body was read as far as
// it came (design §10.2).
func refusal(ctx context.Context, resp *http.Response, body []byte, o op) *mcptool.Error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	// Content requests fail in HTML, with no reason to read.
	var parsed struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	reason := ""
	if json.Unmarshal(body, &parsed) == nil && len(parsed.Error.Errors) > 0 {
		reason = parsed.Error.Errors[0].Reason
	}
	status := resp.StatusCode
	details := store.Upstream{Status: status, Code: reason, RequestID: resp.Header.Get("X-Guploader-Uploadid")}.Details()
	fail := func(code, msg string) *mcptool.Error { return mcptool.NewError(code, msg).WithDetails(details) }
	switch {
	case status == http.StatusUnauthorized:
		return fail(toolerr.CodeAuthError, "GCS rejected the credentials twice; the operator runs: gcloud auth application-default login").With("reason", toolerr.ReasonRejected)
	case o.open && (status == http.StatusNotFound || status == http.StatusPreconditionFailed || status == http.StatusRequestedRangeNotSatisfiable):
		return fail(toolerr.CodeObjectChanged, "the object changed or was removed while it was being read; start again").AsRetryable()
	case status == http.StatusBadRequest && (reason == "required" || reason == "userProjectMissing" || reason == "UserProjectMissing"):
		// Every argument the API requires is always sent, so "required" can
		// only be the missing project to bill.
		return fail(toolerr.CodeRequesterPays, "the bucket is a Requester Pays bucket: reading it bills the reader, which this server never accepts")
	case status == http.StatusForbidden && o.kms:
		// The same permission gave the metadata, and it is the service agent,
		// not the reader, that uses the key: no permission of the reader's is
		// named.
		return fail(toolerr.CodeAccessDenied, "GCS gave the object's metadata but refused its content, which is encrypted with a customer-managed key. "+
			"Most likely the Cloud Storage service agent of the bucket's project may not use that key; the operator checks the key's state and who may use it")
	case status == http.StatusForbidden:
		return fail(toolerr.CodeAccessDenied, "the credentials may not do this; they need "+o.permission).With("required_permission", o.permission)
	case status == http.StatusNotFound && reason == "notFound":
		return fail(toolerr.CodeNotFound, o.notFound()).With("what", o.what)
	case status == http.StatusTooManyRequests:
		return fail(toolerr.CodeRateLimited, "GCS is limiting requests, also after retries; wait before trying again").AsRetryable()
	}
	e := fail(toolerr.CodeUpstreamError, "GCS answered with an unexpected status")
	if retryable(status) {
		return e.AsRetryable()
	}
	return e
}

func (o op) notFound() string {
	switch {
	case o.missing != "":
		return o.missing
	case o.what == "bucket":
		return "there is no such bucket"
	}
	return "there is no such object, version or bucket; GCS does not say which"
}

// transport maps a request or body that failed without an answer. stage names
// what was being fetched when it was not the object, for details.stage.
func transport(ctx context.Context, err error, stage string) *mcptool.Error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	msg := "the connection to GCS failed"
	if stage != "" {
		msg = "the connection to the Google authentication service failed"
	}
	if errors.Is(err, store.ErrIdle) {
		msg = "GCS stopped sending data"
	}
	e := mcptool.NewError(toolerr.CodeUpstreamError, msg).AsRetryable()
	if stage != "" {
		e = e.With("stage", stage)
	}
	return e
}

func unexpected(msg string) *mcptool.Error {
	return mcptool.NewError(toolerr.CodeUpstreamError, msg)
}
