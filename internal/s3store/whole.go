package s3store

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/nlink-jp/bucket-mcp/internal/store"
)

// maxListBody is far above a page of 1,000 entries with the longest keys.
const maxListBody = 64 << 20

// maxRefusalBody is far above an error document.
const maxRefusalBody = 1 << 20

// whole makes a list call read its whole answer under the idle limit (design
// §6.3) before the SDK parses it: the SDK waits without end for a body that
// stalls, and reports one that is cut as an unexpected answer. The call is made
// with the returned context, and done is called after it. A 200 body is also
// copied to keep, when that is not nil.
func (s *Store) whole(ctx context.Context, keep *[]byte) (rctx context.Context, done func(), opt func(*s3.Options)) {
	rctx, cancel := store.IdleContext(ctx)
	return rctx, func() { cancel(nil) }, s.readBody(ctx, cancel, maxListBody, func(int) bool { return true }, keep)
}

// refusals reads the body of an answer that is not a success in the same way,
// for a call whose content is read by the caller. cancel ends the call's
// context.
func (s *Store) refusals(ctx context.Context, cancel context.CancelCauseFunc) func(*s3.Options) {
	return s.readBody(ctx, cancel, maxRefusalBody, func(status int) bool { return status/100 != 2 }, nil)
}

func (s *Store) readBody(ctx context.Context, cancel context.CancelCauseFunc, limit int64, when func(status int) bool, keep *[]byte) func(*s3.Options) {
	read := middleware.DeserializeMiddlewareFunc("BucketMCPWholeBody", func(c context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
		out, md, err := next.HandleDeserialize(c, in)
		resp, ok := out.RawResponse.(*smithyhttp.Response)
		if err != nil || !ok || !when(resp.StatusCode) {
			return out, md, err
		}
		b, err := io.ReadAll(store.Guard(resp.Body, cancel, limit, s.idle, func(err error) error { return bodyError(ctx, err) }))
		_ = resp.Body.Close()
		if err != nil {
			return out, md, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(b))
		if keep != nil && resp.StatusCode == http.StatusOK {
			*keep = b
		}
		return out, md, nil
	})
	return func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, func(s *middleware.Stack) error {
			return s.Deserialize.Add(read, middleware.After) // next to the transport
		})
	}
}
