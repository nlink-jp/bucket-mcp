package s3store

import (
	"context"
	"errors"
	"net/http"
	"strings"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// op says what a request was for, for its error.
type op struct {
	permission string
	version    bool // the caller named a version
	open       bool // a content request, which always follows a Stat
	kms        bool // and for content encrypted with a KMS key
}

// upstreamOf takes the machine-readable part out of an SDK error, and the
// answer's header, never nil.
func upstreamOf(err error) (store.Upstream, http.Header) {
	var up store.Upstream
	header := http.Header{}
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		up.Status, up.RequestID = re.HTTPStatusCode(), re.ServiceRequestID()
		if re.Response != nil && re.Response.Response != nil {
			header = re.Response.Header
		}
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		up.Code = ae.ErrorCode()
	}
	return up, header
}

var authCodes = map[string]string{
	"ExpiredToken":          toolerr.ReasonExpired,
	"InvalidToken":          toolerr.ReasonRejected,
	"InvalidAccessKeyId":    toolerr.ReasonRejected,
	"SignatureDoesNotMatch": toolerr.ReasonRejected,
	"RequestTimeTooSkewed":  toolerr.ReasonRejected,
}

var missingCodes = map[string]string{"NoSuchBucket": "bucket", "NoSuchKey": "object", "NoSuchVersion": "version"}

// mapError applies design §10.1 from the top.
func mapError(ctx context.Context, err error, o op) *mcptool.Error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	var ce *credentialError
	if errors.As(err, &ce) {
		return ce.te
	}
	var te *mcptool.Error
	if errors.As(err, &te) {
		return te
	}
	up, header := upstreamOf(err)
	details := up.Details()
	fail := func(code, msg string) *mcptool.Error { return mcptool.NewError(code, msg).WithDetails(details) }
	switch {
	case up.Code == "RequestTimeTooSkewed":
		return fail(toolerr.CodeAuthError, "S3 rejected the request because this machine's clock is wrong; the operator corrects it").With("reason", toolerr.ReasonRejected)
	case authCodes[up.Code] != "":
		return fail(toolerr.CodeAuthError, "S3 rejected the credentials; "+signIn).With("reason", authCodes[up.Code])
	case o.open && (up.Status == http.StatusNotFound || up.Status == http.StatusPreconditionFailed || up.Status == http.StatusRequestedRangeNotSatisfiable):
		return fail(toolerr.CodeObjectChanged, "the object changed or was removed while it was being read; start again").AsRetryable()
	case missingCodes[up.Code] != "" || up.Status == http.StatusNotFound || (o.version && up.Status == http.StatusMethodNotAllowed):
		return notFound(fail, up, header, o)
	case up.Code == "InvalidObjectState":
		return fail(toolerr.CodeArchived, "the object is archived and must be restored before it can be read; this server does not restore it")
	case o.version && up.Status == http.StatusBadRequest && up.Code == "InvalidArgument":
		return fail(toolerr.CodeInvalidArguments, "S3 does not accept this version").With("argument", "version")
	case o.kms && up.Status == http.StatusForbidden && up.Code == "AccessDenied":
		// The metadata needs the same permissions on the object and none on
		// the key, and it was given (measured).
		return fail(toolerr.CodeAccessDenied, "S3 gave the object's metadata but refused its content, which is encrypted with a KMS key. Most likely kms:Decrypt on that key is not allowed for this request; "+
			"the operator checks the key's policy, the principal's policy and the conditions in both. An AWS managed key cannot be used from another account").
			With("required_permission", "kms:Decrypt")
	case up.Status == http.StatusForbidden:
		return fail(toolerr.CodeAccessDenied, "S3 refused; the credentials need "+o.permission+". S3 answers the same for an object that does not exist when s3:ListBucket is missing, for a Requester Pays bucket, and for a missing KMS permission").
			With("required_permission", o.permission)
	case up.Code == "SlowDown" || up.Status == http.StatusTooManyRequests || up.Status == http.StatusServiceUnavailable:
		return fail(toolerr.CodeRateLimited, "S3 is limiting requests, also after retries; wait before trying again").AsRetryable()
	}
	return upstreamError(up, err)
}

func notFound(fail func(code, msg string) *mcptool.Error, up store.Upstream, header http.Header, o op) *mcptool.Error {
	what, marker := missingCodes[up.Code], header.Get("X-Amz-Delete-Marker") == "true"
	if up.Status == http.StatusMethodNotAllowed {
		what, marker = "version", true
	}
	var msg string
	switch {
	case marker && o.version:
		msg = "this version is a delete marker and has no content"
	case marker:
		msg = "the object was deleted; list_object_versions shows the versions that remain"
	case what == "":
		what, msg = "unknown", "there is no such object, version or bucket"
	default:
		msg = "there is no such " + what
	}
	e := fail(toolerr.CodeNotFound, msg).With("what", what)
	if marker {
		e = e.With("delete_marker", true)
	}
	return e
}

func noBucket(up store.Upstream) *mcptool.Error {
	return mcptool.NewError(toolerr.CodeNotFound, "there is no such bucket").WithDetails(up.Details()).With("what", "bucket")
}

// upstreamError is the last row: an answer nothing else matches, or none.
func upstreamError(up store.Upstream, err error) *mcptool.Error {
	if up.Status == 0 {
		if isTransport(err) {
			return mcptool.NewError(toolerr.CodeUpstreamError, "the connection to S3 failed").AsRetryable()
		}
		return unexpected("the exchange with S3 failed")
	}
	e := mcptool.NewError(toolerr.CodeUpstreamError, "S3 answered with an unexpected status").WithDetails(up.Details())
	if up.Status >= 500 || up.Status == http.StatusTooManyRequests {
		return e.AsRetryable()
	}
	return e
}

// bodyError maps a failure while the content arrives.
func bodyError(ctx context.Context, err error) *mcptool.Error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	// The SDK's type is not exported; a test holds it to this text.
	if strings.Contains(err.Error(), "checksum did not match") {
		return mcptool.NewError(toolerr.CodeIntegrityFailed, "the content does not match the checksum S3 has for it").AsRetryable()
	}
	if errors.Is(err, store.ErrIdle) {
		return mcptool.NewError(toolerr.CodeUpstreamError, "S3 stopped sending data").AsRetryable()
	}
	return mcptool.NewError(toolerr.CodeUpstreamError, "the connection to S3 failed").AsRetryable()
}

func unexpected(msg string) *mcptool.Error {
	return mcptool.NewError(toolerr.CodeUpstreamError, msg)
}
