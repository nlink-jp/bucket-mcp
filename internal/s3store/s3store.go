// Package s3store reads Amazon S3 (design §5).
//
// No request carries RequestPayer: this server never accepts charges.
package s3store

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

const (
	fallbackRegion = "us-east-1"
	maxRegions     = 1000
)

// Store is S3 for one profile.
type Store struct {
	load func(ctx context.Context) (aws.Config, error)
	idle time.Duration

	mu      sync.Mutex
	cur     *session
	regions map[string]string // bucket to region
}

// session is a loaded profile and its clients. It is thrown away when its
// credentials fail, so that a new sign-in is read.
type session struct {
	cfg   aws.Config
	start string // the region used when no bucket's is known

	// anonymous asks where a bucket is. The SDK honours anonymous credentials
	// only when a client is made, not as an option of one call.
	anonymous *s3.Client

	mu      sync.Mutex
	clients map[string]*s3.Client
}

// New returns the store for a profile; region overrides the profile's when
// not empty. Nothing is read or sent until the first call.
func New(profile, region string) *Store {
	return &Store{load: loader(profile, region), idle: store.BodyIdle, regions: map[string]string{}}
}

func (s *Store) session(ctx context.Context) (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil {
		if m, ok := s.cur.cfg.Credentials.(*marked); !ok || m.usable() {
			return s.cur, nil
		}
		s.cur = nil
	}
	cfg, err := s.load(ctx)
	if err != nil {
		if c := store.Cancelled(ctx); c != nil {
			return nil, c
		}
		// The SDK's text can quote the config; the operator can see it with
		// the aws CLI.
		return nil, profileInvalid()
	}
	if cfg.Credentials != nil {
		cfg.Credentials = &marked{src: cfg.Credentials, limit: credentialLimit}
	}
	start := cfg.Region
	if start == "" {
		start = fallbackRegion
	}
	s.cur = &session{cfg: cfg, start: start, clients: map[string]*s3.Client{}, anonymous: s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.Region = start
		o.Credentials = aws.AnonymousCredentials{}
		o.UsePathStyle = true
	})}
	return s.cur, nil
}

// Credentials gets the profile's credentials, as a call would. An access key is
// only read: whether AWS accepts it, the first call tells.
func (s *Store) Credentials(ctx context.Context) error {
	se, err := s.session(ctx)
	if err != nil {
		return err
	}
	if se.cfg.Credentials == nil {
		return auth(toolerr.ReasonNoCredentials, "the AWS profile has no credentials; "+signIn)
	}
	if _, err := se.cfg.Credentials.Retrieve(ctx); err != nil {
		return s.fail(ctx, se, err, op{})
	}
	return nil
}

func (s *Store) drop(se *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == se {
		s.cur = nil
	}
}

func (se *session) client(region string) *s3.Client {
	se.mu.Lock()
	defer se.mu.Unlock()
	c := se.clients[region]
	if c == nil {
		// One client per region: each has its own connections.
		c = s3.NewFromConfig(se.cfg, func(o *s3.Options) {
			o.Region = region
			o.DisableLogOutputChecksumValidationSkipped = true
		})
		se.clients[region] = c
	}
	return c
}

// fail maps err and drops a session whose credentials failed.
func (s *Store) fail(ctx context.Context, se *session, err error, o op) error {
	te := mapError(ctx, err, o)
	var ce *credentialError
	if te.Code == toolerr.CodeAuthError || (te.Code != toolerr.CodeCancelled && errors.As(err, &ce) && ce.cut) {
		s.drop(se)
	}
	return te
}

var (
	regionPattern  = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	errWrongRegion = map[string]bool{"PermanentRedirect": true, "AuthorizationHeaderMalformed": true}
)

// region finds where a bucket is, asking anonymously: the header comes back
// whatever the permissions are.
func (s *Store) region(ctx context.Context, se *session, bucket string) (string, error) {
	s.mu.Lock()
	r, ok := s.regions[bucket]
	s.mu.Unlock()
	if ok {
		return r, nil
	}
	out, err := se.anonymous.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucket})
	if err == nil {
		r = aws.ToString(out.BucketRegion)
	} else {
		if c := store.Cancelled(ctx); c != nil {
			return "", c
		}
		up, header := upstreamOf(err)
		switch up.Status {
		case http.StatusMovedPermanently, http.StatusBadRequest, http.StatusForbidden:
			r = header.Get("X-Amz-Bucket-Region")
		case http.StatusNotFound:
			return "", noBucket(up)
		default:
			return "", upstreamError(up, err)
		}
	}
	if !regionPattern.MatchString(r) {
		return "", unexpected("S3 did not say which region the bucket is in")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.regions) >= maxRegions {
		s.regions = map[string]string{}
	}
	s.regions[bucket] = r
	return r, nil
}

// inBucket runs do against the bucket's region, and once more when S3 says
// the region was wrong: a bucket can be deleted and made again elsewhere.
func (s *Store) inBucket(ctx context.Context, bucket string, o op, do func(c *s3.Client) error) error {
	for again := false; ; again = true {
		se, err := s.session(ctx)
		if err != nil {
			return err
		}
		region, err := s.region(ctx, se, bucket)
		if err != nil {
			return err
		}
		if err = do(se.client(region)); err == nil {
			return nil
		}
		up, _ := upstreamOf(err)
		if !again && ctx.Err() == nil && (up.Status == http.StatusMovedPermanently || errWrongRegion[up.Code]) {
			s.mu.Lock()
			delete(s.regions, bucket)
			s.mu.Unlock()
			var broken *mcptool.Error
			if !errors.As(err, &broken) { // a body that stalled took the call's context with it
				continue
			}
		}
		return s.fail(ctx, se, err, o)
	}
}

func (s *Store) ListBuckets(ctx context.Context, token string, max int) (store.BucketPage, error) {
	se, err := s.session(ctx)
	if err != nil {
		return store.BucketPage{}, err
	}
	in := &s3.ListBucketsInput{MaxBuckets: aws.Int32(int32(max))}
	if token != "" {
		in.ContinuationToken = &token
	}
	rctx, done, whole := s.whole(ctx, nil)
	defer done()
	out, err := se.client(se.start).ListBuckets(rctx, in, whole)
	if err != nil {
		return store.BucketPage{}, s.fail(ctx, se, err, op{permission: "s3:ListAllMyBuckets"})
	}
	// The SDK reads any 200 as a list, one without entries if it is not XML.
	if out.Owner == nil && out.Buckets == nil {
		return store.BucketPage{}, unexpected("S3 answered with something that is not a list")
	}
	page := store.BucketPage{Next: aws.ToString(out.ContinuationToken)}
	for _, b := range out.Buckets {
		page.Buckets = append(page.Buckets, store.Bucket{Name: aws.ToString(b.Name), Created: store.Time(aws.ToTime(b.CreationDate)), Location: aws.ToString(b.BucketRegion)})
	}
	return page, nil
}

func (s *Store) List(ctx context.Context, q store.ListQuery) (store.Page, error) {
	in := &s3.ListObjectsV2Input{
		Bucket: &q.Bucket, MaxKeys: aws.Int32(int32(q.Max)),
		// Without it a key with a control character is not valid XML.
		EncodingType: types.EncodingTypeUrl,
	}
	if q.Prefix != "" {
		in.Prefix = &q.Prefix
	}
	if q.Delimiter != "" {
		in.Delimiter = &q.Delimiter
	}
	// With both, S3 goes by the token (measured), but does not document it.
	if q.Token != "" {
		in.ContinuationToken = &q.Token
	} else if q.After != "" {
		in.StartAfter = &q.After
	}
	var out *s3.ListObjectsV2Output
	rctx, done, whole := s.whole(ctx, nil)
	defer done()
	if err := s.inBucket(ctx, q.Bucket, op{permission: "s3:ListBucket"}, func(c *s3.Client) (err error) {
		out, err = c.ListObjectsV2(rctx, in, whole)
		return err
	}); err != nil {
		return store.Page{}, err
	}
	if aws.ToString(out.Name) != q.Bucket {
		return store.Page{}, unexpected("S3 answered with something that is not this bucket's list")
	}
	// The SDK drops entries when those of one kind are not next to each other
	// (see versions.go); S3 says how many it sent.
	if out.KeyCount != nil && int(*out.KeyCount) != len(out.Contents)+len(out.CommonPrefixes) {
		return store.Page{}, unexpected("S3's list does not hold as many entries as it says")
	}
	page := store.Page{Next: aws.ToString(out.NextContinuationToken)}
	if aws.ToBool(out.IsTruncated) && page.Next == "" {
		return store.Page{}, unexpected("S3 cut the list without saying how to continue")
	}
	for _, p := range out.CommonPrefixes {
		name, err := decode(p.Prefix)
		if err != nil {
			return store.Page{}, err
		}
		page.Prefixes = append(page.Prefixes, name)
	}
	for _, o := range out.Contents {
		key, err := decode(o.Key)
		if err != nil {
			return store.Page{}, err
		}
		if o.Size == nil {
			return store.Page{}, unexpected("S3 answered without an object's size")
		}
		page.Entries = append(page.Entries, store.Entry{
			Key: key, Size: *o.Size, Updated: store.Time(aws.ToTime(o.LastModified)), ETag: etag(o.ETag), StorageClass: string(o.StorageClass),
			Pin: store.Pin{ETag: aws.ToString(o.ETag)}, // If-Match wants the quotes
		})
	}
	return q.Within(page)
}

// decode undoes EncodingType=url, where a space is "+". A key that cannot be
// decoded fails the page: a wrong key would name another object.
func decode(s *string) (string, error) {
	out, err := url.QueryUnescape(aws.ToString(s))
	if err != nil || !utf8.ValidString(out) {
		return "", unexpected("S3 answered with a key that cannot be decoded")
	}
	return out, nil
}

// etag drops the quotes, which belong to the HTTP header.
func etag(s *string) string { return strings.Trim(aws.ToString(s), `"`) }

func version(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func readPermission(v string) string {
	if v == "" {
		return "s3:GetObject"
	}
	return "s3:GetObjectVersion"
}

func (s *Store) Stat(ctx context.Context, r store.Ref) (store.Object, error) {
	var out *s3.HeadObjectOutput
	if err := s.inBucket(ctx, r.Bucket, op{permission: readPermission(r.Version), version: r.Version != ""}, func(c *s3.Client) (err error) {
		out, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: version(r.Version)})
		if err != nil {
			return s.explain(ctx, c, r, err)
		}
		return nil
	}); err != nil {
		return store.Object{}, err
	}
	if out.ContentLength == nil || out.ETag == nil {
		return store.Object{}, unexpected("S3 answered without the object's size or ETag")
	}
	o := store.Object{
		Size: *out.ContentLength, Updated: store.Time(aws.ToTime(out.LastModified)), ContentType: aws.ToString(out.ContentType),
		ContentEncoding: aws.ToString(out.ContentEncoding), ETag: etag(out.ETag), Version: aws.ToString(out.VersionId),
		StorageClass: string(out.StorageClass), ArchiveStatus: string(out.ArchiveStatus), Restore: aws.ToString(out.Restore),
		Encryption: encryption(out), UserMetadata: out.Metadata,
		// Not out.VersionId: naming a version needs s3:GetObjectVersion, even
		// for the current one. The ETag is enough to notice a change.
		Pin: store.Pin{Version: r.Version, ETag: *out.ETag},
	}
	if o.StorageClass == "" {
		o.StorageClass = string(types.StorageClassStandard) // the header is left out for it
	}
	o.Pin.KMS = o.Encryption == "sse-kms" || o.Encryption == "dsse-kms"
	return o, nil
}

// explain finds the code behind a HEAD that failed, which has no body, by
// asking for the first byte once. Its answer is used only when it is the same
// kind of refusal.
func (s *Store) explain(ctx context.Context, c *s3.Client, r store.Ref, head error) error {
	up, _ := upstreamOf(head)
	switch up.Status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound:
	default:
		return head
	}
	rctx, cancel := store.IdleContext(ctx)
	defer cancel(nil)
	out, err := c.GetObject(rctx, &s3.GetObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: version(r.Version), Range: aws.String("bytes=0-0")},
		func(o *s3.Options) { o.RetryMaxAttempts = 1 }, s.refusals(ctx, cancel))
	if err == nil {
		_ = out.Body.Close()
		return head
	}
	var broken *mcptool.Error
	if errors.As(err, &broken) { // the answer began, and its body did not arrive
		return head
	}
	switch up, _ := upstreamOf(err); up.Status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
		return err
	}
	return head
}

func encryption(out *s3.HeadObjectOutput) string {
	if out.SSECustomerAlgorithm != nil {
		return "sse-c"
	}
	switch e := out.ServerSideEncryption; e {
	case types.ServerSideEncryptionAes256:
		return "sse-s3"
	case types.ServerSideEncryptionAwsKms:
		return "sse-kms"
	case types.ServerSideEncryptionAwsKmsDsse:
		return "dsse-kms"
	default:
		return string(e)
	}
}

func (s *Store) Open(ctx context.Context, r store.Ref, p store.Pin, rng *store.Range) (io.ReadCloser, error) {
	in := &s3.GetObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: version(p.Version), IfMatch: version(p.ETag)}
	limit, validation := int64(-1), aws.ResponseChecksumValidationWhenSupported
	if rng != nil {
		in.Range = aws.String(rng.Header())
		limit, validation = rng.Length, aws.ResponseChecksumValidationWhenRequired
	}
	rctx, cancel := store.IdleContext(ctx)
	var out *s3.GetObjectOutput
	o := op{permission: readPermission(p.Version), version: r.Version != "", open: true, kms: p.KMS}
	if err := s.inBucket(ctx, r.Bucket, o, func(c *s3.Client) (err error) {
		out, err = c.GetObject(rctx, in, func(o *s3.Options) { o.ResponseChecksumValidation = validation }, s.refusals(ctx, cancel))
		return err
	}); err != nil {
		cancel(nil)
		return nil, err
	}
	// The SDK does not say 206; only a range answer has Content-Range.
	if rng != nil && store.CheckRange(aws.ToString(out.ContentRange), rng.Offset) != nil {
		_ = out.Body.Close()
		cancel(nil)
		return nil, unexpected("S3 did not answer with the requested range")
	}
	return store.Guard(out.Body, cancel, limit, s.idle, func(err error) error { return bodyError(ctx, err) }), nil
}
