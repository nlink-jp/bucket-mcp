// Package gcsstore reads Google Cloud Storage through its JSON API (design §6).
//
// No request names a project to bill: X-Goog-User-Project and userProject
// would make that project pay, also for buckets that are not Requester Pays.
package gcsstore

import (
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

const (
	defaultBase     = "https://storage.googleapis.com/storage/v1"
	attempts        = 3
	maxRetryAfter   = 10 * time.Second
	maxMetadataBody = 64 << 20 // one page of 1,000 objects with full metadata
	maxErrorBody    = 64 << 10
)

// Store is GCS for one principal.
type Store struct {
	project string
	base    string
	hc      *http.Client
	tokens  *tokens
	backoff time.Duration // the first wait; doubles
	idle    time.Duration
}

// New returns the store. project is used only to list buckets and may be
// empty. Nothing is read or sent until the first call.
func New(project, serviceAccount string) *Store {
	hc := httpClient()
	return &Store{project: project, base: defaultBase, hc: hc, tokens: newTokens(hc, serviceAccount), backoff: 500 * time.Millisecond, idle: store.BodyIdle}
}

// Credentials gets an access token, as a call would.
func (s *Store) Credentials(ctx context.Context) error {
	_, err := s.tokens.get(ctx)
	return err
}

func httpClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   4,
			DisableCompression:    true,
		},
		// A redirect would carry the token to a host we did not choose.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (s *Store) ListBuckets(ctx context.Context, token string, max int) (store.BucketPage, error) {
	if s.project == "" {
		return store.BucketPage{}, mcptool.NewError(toolerr.CodeProviderNotConfigured,
			"listing GCS buckets needs [gcp] project in the config; list_objects works without it when you know the bucket").With("key", "gcp.project")
	}
	q := url.Values{
		"project": {s.project}, "maxResults": {strconv.Itoa(max)}, "returnPartialSuccess": {"true"},
		"fields": {"kind,nextPageToken,unreachable,items(name,timeCreated,location,storageClass)"},
	}
	if token != "" {
		q.Set("pageToken", token)
	}
	var out struct {
		Kind          string   `json:"kind"`
		NextPageToken string   `json:"nextPageToken"`
		Unreachable   []string `json:"unreachable"`
		Items         []struct {
			Name         string    `json:"name"`
			TimeCreated  time.Time `json:"timeCreated"`
			Location     string    `json:"location"`
			StorageClass string    `json:"storageClass"`
		} `json:"items"`
	}
	if err := s.getJSON(ctx, "/b", q, op{permission: "storage.buckets.list", what: "unknown", missing: "there is no such project; check [gcp] project in the config"}, &out); err != nil {
		return store.BucketPage{}, err
	}
	if out.Kind != "storage#buckets" {
		return store.BucketPage{}, unexpected("GCS answered with something that is not a list")
	}
	page := store.BucketPage{Next: out.NextPageToken}
	for _, b := range out.Items {
		page.Buckets = append(page.Buckets, store.Bucket{Name: b.Name, Created: store.Time(b.TimeCreated), Location: b.Location, StorageClass: b.StorageClass})
	}
	for _, name := range out.Unreachable { // projects/_/buckets/<name>
		page.Unreachable = append(page.Unreachable, name[strings.LastIndex(name, "/")+1:])
	}
	return page, nil
}

// object is the part of an objects resource this server uses.
type object struct {
	Name               string            `json:"name"`
	Size               string            `json:"size"`
	Updated            time.Time         `json:"updated"`
	TimeCreated        time.Time         `json:"timeCreated"`
	ContentType        string            `json:"contentType"`
	ContentEncoding    string            `json:"contentEncoding"`
	ETag               string            `json:"etag"`
	Generation         string            `json:"generation"`
	StorageClass       string            `json:"storageClass"`
	KMSKeyName         string            `json:"kmsKeyName"`
	CustomerEncryption *struct{}         `json:"customerEncryption"`
	Metadata           map[string]string `json:"metadata"`
	CRC32C             string            `json:"crc32c"`
	TimeDeleted        *time.Time        `json:"timeDeleted"` // set on a noncurrent version
}

func (o object) size() (int64, error) {
	n, err := strconv.ParseInt(o.Size, 10, 64)
	if err != nil || n < 0 {
		return 0, unexpected("GCS answered without an object's size")
	}
	return n, nil
}

// objectList is a page of the objects resource.
type objectList struct {
	Kind          string   `json:"kind"`
	NextPageToken string   `json:"nextPageToken"`
	Prefixes      []string `json:"prefixes"`
	Items         []object `json:"items"`
}

func (s *Store) objects(ctx context.Context, lq store.ListQuery, versions bool) (objectList, error) {
	fields := "name,size,updated,etag,generation,storageClass"
	if versions {
		fields += ",timeDeleted"
	} else {
		fields += ",crc32c,kmsKeyName" // for Entry's Pin
	}
	q := url.Values{"maxResults": {strconv.Itoa(lq.Max)}, "fields": {"kind,nextPageToken,prefixes,items(" + fields + ")"}}
	if versions {
		q.Set("versions", "true")
	}
	for k, v := range map[string]string{"prefix": lq.Prefix, "delimiter": lq.Delimiter, "pageToken": lq.Token, "startOffset": lq.After, "endOffset": lq.Before} {
		if v != "" {
			q.Set(k, v)
		}
	}
	var out objectList
	if err := s.getJSON(ctx, "/b/"+url.PathEscape(lq.Bucket)+"/o", q, op{permission: "storage.objects.list", what: "bucket"}, &out); err != nil {
		return objectList{}, err
	}
	if out.Kind != "storage#objects" {
		return objectList{}, unexpected("GCS answered with something that is not a list")
	}
	return out, nil
}

func (s *Store) ListVersions(ctx context.Context, lq store.ListQuery) (store.Page, error) {
	if lq.Ranged() {
		return store.Page{}, store.NoRange()
	}
	out, err := s.objects(ctx, lq, true)
	if err != nil {
		return store.Page{}, err
	}
	page := store.Page{Prefixes: out.Prefixes, Next: out.NextPageToken}
	for _, o := range out.Items {
		size, err := o.size()
		if err != nil {
			return store.Page{}, err
		}
		page.Versions = append(page.Versions, store.VersionEntry{
			Key: o.Name, Version: o.Generation, IsLatest: o.TimeDeleted == nil, Size: &size, Updated: store.Time(o.Updated),
			ETag: o.ETag, Generation: o.Generation, StorageClass: o.StorageClass,
		})
	}
	return page, nil
}

func (s *Store) List(ctx context.Context, lq store.ListQuery) (store.Page, error) {
	out, err := s.objects(ctx, lq, false)
	if err != nil {
		return store.Page{}, err
	}
	page := store.Page{Prefixes: out.Prefixes, Next: out.NextPageToken}
	for _, o := range out.Items {
		size, err := o.size()
		if err != nil {
			return store.Page{}, err
		}
		page.Entries = append(page.Entries, store.Entry{
			Key: o.Name, Size: size, Updated: store.Time(o.Updated), ETag: o.ETag, Generation: o.Generation, StorageClass: o.StorageClass,
			Pin: store.Pin{Version: o.Generation, KMS: o.KMSKeyName != ""}, CRC32C: o.CRC32C,
		})
	}
	return lq.Within(page) // startOffset includes the key itself
}

func objectPath(r store.Ref) string {
	return "/b/" + url.PathEscape(r.Bucket) + "/o/" + escapeName(r.Key)
}

// escapeName encodes an object name as one path segment. GCS wants every
// reserved character encoded there, which PathEscape does not do.
func escapeName(name string) string {
	return strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
}

func (s *Store) Stat(ctx context.Context, r store.Ref) (store.Object, error) {
	q := url.Values{"fields": {"size,updated,timeCreated,contentType,contentEncoding,etag,generation,storageClass,kmsKeyName,customerEncryption,metadata,crc32c"}}
	if r.Version != "" {
		q.Set("generation", r.Version)
	}
	var o object
	if err := s.getJSON(ctx, objectPath(r), q, op{permission: "storage.objects.get", what: "unknown"}, &o); err != nil {
		return store.Object{}, err
	}
	size, err := o.size()
	if err != nil {
		return store.Object{}, err
	}
	if o.Generation == "" {
		return store.Object{}, unexpected("GCS answered without the object's generation")
	}
	out := store.Object{
		Size: size, Updated: store.Time(o.Updated), Created: store.Time(o.TimeCreated), ContentType: o.ContentType,
		ContentEncoding: o.ContentEncoding, ETag: o.ETag, Version: o.Generation, StorageClass: o.StorageClass,
		Encryption: "google-managed", UserMetadata: o.Metadata, Pin: store.Pin{Version: o.Generation}, CRC32C: o.CRC32C,
	}
	switch {
	case o.CustomerEncryption != nil:
		out.Encryption = "csek"
	case o.KMSKeyName != "":
		out.Encryption, out.Pin.KMS = "cmek", true
	}
	return out, nil
}

func (s *Store) Open(ctx context.Context, r store.Ref, p store.Pin, rng *store.Range) (io.ReadCloser, error) {
	q := url.Values{"alt": {"media"}, "generation": {p.Version}}
	// Accepting gzip is what makes GCS send the stored bytes: without it, an
	// object stored with Content-Encoding gzip is decompressed on the way and
	// Range is ignored.
	h := http.Header{"Accept-Encoding": {"gzip"}}
	limit := int64(-1)
	if rng != nil {
		h.Set("Range", rng.Header())
		limit = rng.Length
	}
	o := op{permission: "storage.objects.get", open: true, kms: p.KMS}
	rctx, cancel := store.IdleContext(ctx)
	resp, err := s.do(ctx, rctx, objectPath(r), q, h, o)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	if rng != nil && (resp.StatusCode != http.StatusPartialContent || store.CheckRange(resp.Header.Get("Content-Range"), rng.Offset) != nil) {
		_ = resp.Body.Close()
		cancel(nil)
		return nil, unexpected("GCS did not answer with the requested range")
	}
	return store.Guard(resp.Body, cancel, limit, s.idle, func(err error) error { return transport(ctx, err, "") }), nil
}

// op says what a request was for, for its error.
type op struct {
	permission string
	what       string // details.what when GCS answers notFound
	missing    string // the message then, when what does not say it
	open       bool   // a content request, which always follows a Stat
	kms        bool   // and for content encrypted with a customer-managed key
}

func (s *Store) getJSON(ctx context.Context, path string, q url.Values, o op, out any) error {
	rctx, cancel := store.IdleContext(ctx)
	resp, err := s.do(ctx, rctx, path, q, nil, o)
	if err != nil {
		cancel(nil)
		return err
	}
	body := store.Guard(resp.Body, cancel, maxMetadataBody, s.idle, func(err error) error { return transport(ctx, err, "") })
	defer func() { _ = body.Close() }()
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if json.Unmarshal(b, out) != nil {
		return unexpected("GCS answered with something that is not the expected JSON")
	}
	return nil
}

// do sends one GET until it succeeds, is refused, or has failed attempts
// times. ctx is the caller's and decides cancellation; rctx carries the
// request and its body.
func (s *Store) do(ctx, rctx context.Context, path string, q url.Values, h http.Header, o op) (*http.Response, error) {
	u := s.base + path + "?" + q.Encode()
	reminted := false
	var last *mcptool.Error
	for try := 0; try < attempts; try++ {
		token, err := s.tokens.get(ctx)
		if err != nil {
			return nil, err
		}
		// Each try can be given up alone. One that succeeds ends with rctx.
		actx, giveUp := store.IdleContext(rctx)
		req, err := http.NewRequestWithContext(actx, http.MethodGet, u, nil)
		if err != nil {
			giveUp(nil)
			return nil, unexpected("the request could not be built")
		}
		for k, v := range h {
			req.Header[k] = v
		}
		req.Header.Set("Authorization", "Bearer "+token)
		var header http.Header
		resp, err := s.hc.Do(req)
		switch {
		case err != nil:
			giveUp(nil)
			te := transport(ctx, err, "")
			if te.Code == toolerr.CodeCancelled {
				return nil, te
			}
			last = te
		case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent:
			return resp, nil
		case resp.StatusCode == http.StatusUnauthorized && !reminted:
			// The token was revoked or expired early: one new one.
			s.refusalBody(resp, giveUp)
			reminted = true
			s.tokens.drop(token)
			try--
			continue
		default:
			last = refusal(ctx, resp, s.refusalBody(resp, giveUp), o)
			if resp.StatusCode == http.StatusUnauthorized {
				s.tokens.drop(token)
			}
			if !retryable(resp.StatusCode) || last.Code == toolerr.CodeCancelled {
				return nil, last
			}
			header = resp.Header
		}
		if try+1 < attempts {
			wait, ok := pause(s.backoff, try+1, header)
			if !ok {
				return nil, last
			}
			if err := sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
	}
	return nil, last
}

// pause is the wait after failed attempt n: doubling from first, with ±50% of
// jitter, and no shorter than the answer's Retry-After. It reports false when
// that is longer than this server waits.
func pause(first time.Duration, n int, h http.Header) (time.Duration, bool) {
	d := first << (n - 1)
	d = d/2 + time.Duration(rand.Int64N(int64(d)+1))
	if after, ok := retryAfter(h); ok {
		if after > maxRetryAfter {
			return 0, false
		}
		d = max(d, after)
	}
	return d, true
}

func retryable(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func retryAfter(h http.Header) (time.Duration, bool) {
	v := h.Get("Retry-After")
	if n, err := strconv.ParseUint(v, 10, 31); err == nil {
		return time.Duration(n) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0), true
	}
	return 0, false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return store.Cancelled(ctx)
	}
}

// refusalBody reads and closes the body of a failed answer. One that stalls or
// breaks is used as far as it came: the status is known.
func (s *Store) refusalBody(resp *http.Response, giveUp context.CancelCauseFunc) []byte {
	body := store.Guard(resp.Body, giveUp, maxErrorBody, s.idle, func(err error) error { return err })
	defer func() { _ = body.Close() }()
	b, _ := io.ReadAll(body)
	return b
}
