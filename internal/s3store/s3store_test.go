package s3store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

var ctx = context.Background()

type answer struct {
	status int
	header map[string]string
	body   string
}

// fake is an S3 that records what it is asked. It answers the anonymous
// region question itself, with region, and the rest from a script; the last
// answer repeats.
type fake struct {
	mu       sync.Mutex
	region   answer
	script   []answer
	asked    int // region questions
	requests []*http.Request
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	var a answer
	if r.Method == http.MethodHead && strings.Count(r.URL.Path, "/") == 1 {
		a = f.region
		f.asked++
		if r.Header.Get("Authorization") != "" {
			a = answer{status: 500}
		}
	} else {
		a = f.script[min(len(f.requests), len(f.script)-1)]
		f.requests = append(f.requests, r)
	}
	f.mu.Unlock()
	for k, v := range a.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(a.status)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, a.body)
	}
}

func inRegion(status int, region string) answer {
	return answer{status: status, header: map[string]string{"X-Amz-Bucket-Region": region}}
}

func newFake(t *testing.T, script ...answer) (*Store, *fake) {
	t.Helper()
	f := &fake{script: script, region: inRegion(403, "ap-northeast-1")}
	return connect(t, f), f
}

// connect makes a Store whose S3 is h.
func connect(t *testing.T, h http.Handler) *Store {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	s := New("", "")
	s.load = func(context.Context) (aws.Config, error) {
		return aws.Config{
			Region: "eu-west-1", BaseEndpoint: aws.String(srv.URL),
			Credentials: credentials.NewStaticCredentialsProvider("AKIDTEST", "secret", ""),
			Retryer: func() aws.Retryer {
				return retry.NewStandard(func(o *retry.StandardOptions) {
					o.MaxAttempts, o.Backoff = 3, retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return time.Millisecond, nil })
				})
			},
		}, nil
	}
	return s
}

func xmlError(status int, code string) answer {
	return answer{
		status, map[string]string{"Content-Type": "application/xml", "X-Amz-Request-Id": "REQ1"},
		fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>MARK text</Message><RequestId>REQ1</RequestId><HostId>MARK</HostId></Error>`, code),
	}
}

func code(err error) string {
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return fmt.Sprintf("%T", err)
	}
	return te.Code
}

// The keys' url encoding and their names come from what botocore's decoding
// gives (unquote_plus), not from this code.
func TestListDecodesKeys(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>bkt</Name><IsTruncated>true</IsTruncated><NextContinuationToken>NEXT/+=</NextContinuationToken><EncodingType>url</EncodingType>
<Contents><Key>a+b</Key><LastModified>2026-01-02T03:04:05.000Z</LastModified><ETag>&quot;e1&quot;</ETag><Size>12</Size><StorageClass>STANDARD</StorageClass></Contents>
<Contents><Key>a%2Bb</Key><Size>0</Size></Contents>
<Contents><Key>100%25</Key><Size>1</Size></Contents>
<Contents><Key>%E6%97%A5%E6%9C%AC/%01%0A</Key><Size>1</Size></Contents>
<CommonPrefixes><Prefix>logs+x/</Prefix></CommonPrefixes></ListBucketResult>`})
	p, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Prefix: "p/", Delimiter: "/", Token: "TOK", Max: 7})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range p.Entries {
		keys = append(keys, e.Key)
	}
	if fmt.Sprintf("%q", keys) != fmt.Sprintf("%q", []string{"a b", "a+b", "100%", "日本/\x01\n"}) || p.Next != "NEXT/+=" || len(p.Prefixes) != 1 || p.Prefixes[0] != "logs x/" {
		t.Errorf("%q, %+v", keys, p)
	}
	if e := p.Entries[0]; e.Size != 12 || e.Updated != "2026-01-02T03:04:05Z" || e.ETag != "e1" || e.StorageClass != "STANDARD" {
		t.Errorf("%+v", e)
	}
	q := f.requests[0].URL.Query()
	if q.Get("encoding-type") != "url" || q.Get("prefix") != "p/" || q.Get("delimiter") != "/" || q.Get("continuation-token") != "TOK" || q.Get("max-keys") != "7" || q.Get("list-type") != "2" {
		t.Errorf("asked %s", f.requests[0].URL)
	}

	for name, body := range map[string]string{
		"a key that cannot be decoded": `<ListBucketResult><Name>bkt</Name><Contents><Key>a%zz</Key><Size>1</Size></Contents></ListBucketResult>`,
		"no size":                      `<ListBucketResult><Name>bkt</Name><Contents><Key>a</Key></Contents></ListBucketResult>`,
		"fewer keys than it says":      `<ListBucketResult><Name>bkt</Name><KeyCount>2</KeyCount><Contents><Key>a</Key><Size>1</Size></Contents></ListBucketResult>`,
		"cut without a token":          `<ListBucketResult><Name>bkt</Name><IsTruncated>true</IsTruncated></ListBucketResult>`,
		"not XML":                      `MARK {`,
	} {
		s, _ := newFake(t, answer{status: 200, body: body})
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		if code(err) != toolerr.CodeUpstreamError || strings.Contains(fmt.Sprint(err), "MARK") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The order is the document's, with delete markers where they stand.
func TestListVersionsKeepsTheOrder(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `<?xml version="1.0" encoding="UTF-8"?>
<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>bkt</Name><IsTruncated>true</IsTruncated><EncodingType>url</EncodingType>
<NextKeyMarker>a%2Bb+c</NextKeyMarker><NextVersionIdMarker>V9</NextVersionIdMarker>
<DeleteMarker><Key>a+b</Key><VersionId>D1</VersionId><IsLatest>true</IsLatest><LastModified>2026-01-02T03:04:05.000Z</LastModified></DeleteMarker>
<Version><Key>a+b</Key><VersionId>V2</VersionId><IsLatest>false</IsLatest><LastModified>2026-01-02T03:04:05.000Z</LastModified><ETag>&quot;e2&quot;</ETag><Size>12</Size><StorageClass>STANDARD</StorageClass></Version>
<DeleteMarker><Key>a+b</Key><VersionId>D3</VersionId><IsLatest>false</IsLatest><LastModified>2026-01-02T03:04:05.000Z</LastModified></DeleteMarker>
<Version><Key>z</Key><VersionId>null</VersionId><IsLatest>true</IsLatest><Size>0</Size></Version>
<CommonPrefixes><Prefix>logs+x/</Prefix></CommonPrefixes></ListVersionsResult>`})
	q := store.ListQuery{Bucket: "bkt", Prefix: "p/", Delimiter: "/", Max: 7}
	p, err := s.ListVersions(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range p.Versions {
		got = append(got, fmt.Sprint(v.Key, "|", v.Version, "|", v.IsLatest, "|", v.DeleteMarker, "|", v.Size != nil))
	}
	want := []string{"a b|D1|true|true|false", "a b|V2|false|false|true", "a b|D3|false|true|false", "z|null|true|false|true"}
	if fmt.Sprint(got) != fmt.Sprint(want) || len(p.Prefixes) != 1 || p.Prefixes[0] != "logs x/" {
		t.Errorf("got  %v\nwant %v\n%+v", got, want, p.Prefixes)
	}
	if v := p.Versions[1]; *v.Size != 12 || v.ETag != "e2" || v.StorageClass != "STANDARD" || v.Updated != "2026-01-02T03:04:05Z" {
		t.Errorf("%+v", v)
	}
	if u := f.requests[0].URL.Query(); !u.Has("versions") || u.Get("encoding-type") != "url" || u.Get("prefix") != "p/" || u.Get("delimiter") != "/" || u.Get("max-keys") != "7" || u.Has("key-marker") {
		t.Errorf("asked %s", f.requests[0].URL)
	}

	// Both markers go back, the key decoded.
	q.Token = p.Next
	if _, err := s.ListVersions(ctx, q); err != nil {
		t.Fatal(err)
	}
	if u := f.requests[1].URL.Query(); u.Get("key-marker") != "a+b c" || u.Get("version-id-marker") != "V9" {
		t.Errorf("asked %s", f.requests[1].URL)
	}
	q.Token = "not ours"
	if _, err := s.ListVersions(ctx, q); code(err) != toolerr.CodeInvalidArguments || len(f.requests) != 2 {
		t.Errorf("%v after %d requests", err, len(f.requests))
	}
}

func TestListVersionsRefusesWhatIsNotAList(t *testing.T) {
	for name, body := range map[string]string{
		"another document":             `<ListBucketResult><Name>bkt</Name></ListBucketResult>`,
		"another bucket":               `<ListVersionsResult><Name>bkx</Name></ListVersionsResult>`,
		"no key":                       `<ListVersionsResult><Name>bkt</Name><DeleteMarker></DeleteMarker></ListVersionsResult>`,
		"no size":                      `<ListVersionsResult><Name>bkt</Name><Version><Key>a</Key></Version></ListVersionsResult>`,
		"a key that cannot be decoded": `<ListVersionsResult><Name>bkt</Name><DeleteMarker><Key>a%zz</Key></DeleteMarker></ListVersionsResult>`,
		"cut without a marker":         `<ListVersionsResult><Name>bkt</Name><IsTruncated>true</IsTruncated></ListVersionsResult>`,
		"not XML":                      `MARK {`,
	} {
		s, _ := newFake(t, answer{status: 200, body: body})
		if _, err := s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeUpstreamError || strings.Contains(fmt.Sprint(err), "MARK") {
			t.Errorf("%s: %v", name, err)
		}
	}
	s, _ := newFake(t, answer{status: 200, body: `<ListVersionsResult><Name>bkt</Name></ListVersionsResult>`})
	if p, err := s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); err != nil || len(p.Versions) != 0 || p.Next != "" {
		t.Errorf("an empty list: %+v, %v", p, err)
	}
	s, _ = newFake(t, xmlError(403, "AccessDenied"))
	_, err := s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeAccessDenied || te.Details["required_permission"] != "s3:ListBucketVersions" {
		t.Errorf("%v", err)
	}
}

func TestListBuckets(t *testing.T) {
	s, f := newFake(t, answer{status: 200, body: `<ListAllMyBucketsResult><Buckets><Bucket><Name>bkt</Name><CreationDate>2026-01-02T03:04:05.000Z</CreationDate><BucketRegion>us-west-2</BucketRegion></Bucket></Buckets><ContinuationToken>N</ContinuationToken></ListAllMyBucketsResult>`})
	p, err := s.ListBuckets(ctx, "T", 5)
	if err != nil || p.Next != "N" || len(p.Buckets) != 1 || p.Buckets[0] != (store.Bucket{Name: "bkt", Created: "2026-01-02T03:04:05Z", Location: "us-west-2"}) {
		t.Errorf("%+v, %v", p, err)
	}
	r := f.requests[0]
	if r.URL.Query().Get("max-buckets") != "5" || r.URL.Query().Get("continuation-token") != "T" || f.asked != 0 || !strings.Contains(r.Header.Get("Authorization"), "/eu-west-1/") {
		t.Errorf("asked %s with %s", r.URL, r.Header.Get("Authorization"))
	}
}

// A proxy's page is not an empty account or an empty bucket.
func TestAnAnswerThatIsNotAListIsNotAnEmptyOne(t *testing.T) {
	s, _ := newFake(t, answer{status: 200, body: `<html><body>Sign in</body></html>`})
	if _, err := s.ListBuckets(ctx, "", 1); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("buckets: %v", err)
	}
	if _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("objects: %v", err)
	}
	s, _ = newFake(t, answer{status: 200, body: `<ListAllMyBucketsResult><Owner><ID>x</ID></Owner><Buckets/></ListAllMyBucketsResult>`})
	if p, err := s.ListBuckets(ctx, "", 1); err != nil || len(p.Buckets) != 0 {
		t.Errorf("an empty account: %+v, %v", p, err)
	}
}

func TestTheRegionIsFoundOnceAndForgottenWhenWrong(t *testing.T) {
	empty := answer{status: 200, body: `<ListBucketResult><Name>bkt</Name></ListBucketResult>`}
	list := func(s *Store) error {
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		return err
	}
	for _, status := range []int{200, 301, 400, 403} {
		s, f := newFake(t, empty)
		f.region = inRegion(status, "ap-northeast-1")
		for range 2 {
			if err := list(s); err != nil {
				t.Fatalf("%d: %v", status, err)
			}
		}
		if f.asked != 1 || !strings.Contains(f.requests[0].Header.Get("Authorization"), "/ap-northeast-1/s3/") {
			t.Errorf("%d: asked %d times, signed %s", status, f.asked, f.requests[0].Header.Get("Authorization"))
		}
	}
	for _, c := range []struct {
		region answer
		code   string
		retry  bool
	}{
		{answer{status: 404}, toolerr.CodeNotFound, false},
		{answer{status: 403}, toolerr.CodeUpstreamError, false},
		{inRegion(200, "evil.example/"), toolerr.CodeUpstreamError, false},
		{answer{status: 503}, toolerr.CodeUpstreamError, true},
	} {
		s, f := newFake(t, empty)
		f.region = c.region
		err := list(s)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != c.code || te.Retryable != c.retry || len(f.requests) != 0 {
			t.Errorf("%+v: %v, %d requests", c.region, err, len(f.requests))
		}
	}
	for _, wrong := range []answer{xmlError(301, "PermanentRedirect"), xmlError(400, "AuthorizationHeaderMalformed"), {status: 301}} {
		s, f := newFake(t, wrong, empty)
		if err := list(s); err != nil || f.asked != 2 || len(f.requests) != 2 {
			t.Errorf("%v: %v, asked %d, %d requests", wrong, err, f.asked, len(f.requests))
		}
		s, f = newFake(t, wrong)
		if err := list(s); code(err) != toolerr.CodeUpstreamError || f.asked != 2 || len(f.requests) != 2 {
			t.Errorf("always %v: %v, asked %d, %d requests", wrong, err, f.asked, len(f.requests))
		}
	}
}

func head(h map[string]string) answer {
	out := map[string]string{"Content-Length": "5", "Etag": `"e1"`}
	for k, v := range h {
		out[k] = v
	}
	return answer{status: 200, header: out}
}

func TestStat(t *testing.T) {
	s, f := newFake(t, head(map[string]string{
		"Last-Modified": "Fri, 02 Jan 2026 03:04:05 GMT", "Content-Type": "text/plain", "Content-Encoding": "gzip", "X-Amz-Version-Id": "V1",
		"X-Amz-Storage-Class": "GLACIER", "X-Amz-Restore": `ongoing-request="true"`, "X-Amz-Server-Side-Encryption": "aws:kms",
		"X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id": "SECRETKEYNAME", "X-Amz-Meta-Owner": "me",
	}))
	o, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "dir/../a+b &?#%.txt", Version: "V1"})
	if err != nil || o.Size != 5 || o.Updated != "2026-01-02T03:04:05Z" || o.ContentType != "text/plain" || o.ContentEncoding != "gzip" || o.ETag != "e1" ||
		o.Version != "V1" || o.StorageClass != "GLACIER" || o.Restore != `ongoing-request="true"` || o.Encryption != "sse-kms" || o.UserMetadata["owner"] != "me" ||
		o.Pin != (store.Pin{Version: "V1", ETag: `"e1"`, KMS: true}) || strings.Contains(fmt.Sprintf("%+v", o), "SECRETKEYNAME") {
		t.Errorf("%+v, %v", o, err)
	}
	if got, want := f.requests[0].URL.EscapedPath(), "/bkt/dir/../a%2Bb%20%26%3F%23%25.txt"; got != want {
		t.Errorf("path %s, want %s", got, want)
	}
	if f.requests[0].URL.Query().Get("versionId") != "V1" {
		t.Errorf("asked %s", f.requests[0].URL)
	}
	for h, want := range map[[2]string]string{
		{"X-Amz-Server-Side-Encryption", "AES256"}:                    "sse-s3",
		{"X-Amz-Server-Side-Encryption", "aws:kms:dsse"}:              "dsse-kms",
		{"X-Amz-Server-Side-Encryption", "aws:fsx"}:                   "aws:fsx",
		{"X-Amz-Server-Side-Encryption-Customer-Algorithm", "AES256"}: "sse-c",
		{"X-Other", ""}: "",
	} {
		s, _ := newFake(t, head(map[string]string{h[0]: h[1]}))
		o, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"})
		if err != nil || o.Encryption != want || o.StorageClass != "STANDARD" || o.Version != "" || o.Pin.KMS != (want == "dsse-kms") {
			t.Errorf("%v: %+v, %v", h, o, err)
		}
	}
}

// A principal with only s3:GetObject can read the current version of a
// versioned object, as long as the request does not name it.
func TestAVersionIsSentOnlyWhenItWasNamed(t *testing.T) {
	for _, named := range []string{"", "V1"} {
		s, f := newFake(t, head(map[string]string{"X-Amz-Version-Id": "V1"}), xmlError(403, "AccessDenied"))
		ref := store.Ref{Bucket: "bkt", Key: "k", Version: named}
		o, err := s.Stat(ctx, ref)
		if err != nil || o.Version != "V1" {
			t.Fatalf("%+v, %v", o, err)
		}
		_, err = s.Open(ctx, ref, o.Pin, &store.Range{Length: 1})
		get := f.requests[1]
		if get.URL.Query().Get("versionId") != named || get.Header.Get("If-Match") != `"e1"` {
			t.Errorf("named %q: asked %s with If-Match %s", named, get.URL, get.Header.Get("If-Match"))
		}
		want := map[string]string{"": "s3:GetObject", "V1": "s3:GetObjectVersion"}[named]
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Details["required_permission"] != want {
			t.Errorf("named %q: %v, want %s", named, err, want)
		}
	}
}

func TestOpenReadsTheRangeOfThePinnedVersion(t *testing.T) {
	ref := store.Ref{Bucket: "bkt", Key: "k"}
	s, f := newFake(t, answer{206, map[string]string{"Content-Range": "bytes 10-14/100"}, "hello and more than was asked"})
	body, err := s.Open(ctx, ref, store.Pin{Version: "V1", ETag: `"e1"`}, &store.Range{Offset: 10, Length: 5})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(body); string(b) != "hello" || err != nil {
		t.Errorf("%q, %v", b, err)
	}
	_ = body.Close()
	r := f.requests[0]
	if r.Header.Get("Range") != "bytes=10-14" || r.Header.Get("If-Match") != `"e1"` || r.URL.Query().Get("versionId") != "V1" {
		t.Errorf("asked %s with %v", r.URL, r.Header)
	}
	for name, a := range map[string]answer{
		"200":           {200, nil, "the whole object"},
		"another start": {206, map[string]string{"Content-Range": "bytes 0-4/100"}, "hello"},
	} {
		s, _ := newFake(t, a)
		if _, err := s.Open(ctx, ref, store.Pin{ETag: "e"}, &store.Range{Offset: 10, Length: 5}); code(err) != toolerr.CodeUpstreamError {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The SDK's checksum error has no exported type; this holds it to its text.
func TestAWrongChecksumIsIntegrityFailed(t *testing.T) {
	sum := func(s string) map[string]string {
		h := sha256.Sum256([]byte(s))
		return map[string]string{"X-Amz-Checksum-Sha256": base64.StdEncoding.EncodeToString(h[:])}
	}
	for want, a := range map[string]answer{
		"":                          {200, sum("content"), "content"},
		toolerr.CodeIntegrityFailed: {200, sum("other"), "content"},
	} {
		s, _ := newFake(t, a)
		body, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(body)
		if (want == "" && err != nil) || (want != "" && code(err) != want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

// Every row of design §10.1 that needs no credentials, and nothing of
// upstream's text in any of them.
// Content refused after its metadata was given names kms:Decrypt when a KMS key
// encrypts it, and only for S3's own refusal. The metadata is asked for without
// its checksum, which S3 leaves out without a word when kms:Decrypt is missing.
func TestAMissingKMSPermissionIsNamed(t *testing.T) {
	denied := xmlError(403, "AccessDenied")
	for _, c := range []struct {
		name, encryption, want string
		get                    answer
	}{
		{"KMS", "aws:kms", "kms:Decrypt", denied},
		{"two layers of KMS", "aws:kms:dsse", "kms:Decrypt", denied},
		{"S3's own key", "AES256", "s3:GetObject", denied},
		{"nothing said of encryption", "", "s3:GetObject", denied},
		{"another refusal", "aws:kms", "s3:GetObject", xmlError(403, "AccountProblem")},
		{"a proxy's refusal", "aws:kms", "s3:GetObject", answer{status: 403, body: "<html>no</html>"}},
	} {
		h := map[string]string{}
		if c.encryption != "" {
			h["X-Amz-Server-Side-Encryption"] = c.encryption
		}
		s, f := newFake(t, head(h), c.get)
		ref := store.Ref{Bucket: "bkt", Key: "k"}
		o, err := s.Stat(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Open(ctx, ref, o.Pin, nil)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeAccessDenied || te.Details["required_permission"] != c.want || strings.Contains(te.Message, "gave the object's metadata") != (c.want == "kms:Decrypt") {
			t.Errorf("%s: %+v", c.name, err)
		}
		if v := f.requests[0].Header.Values("X-Amz-Checksum-Mode"); len(v) != 0 {
			t.Errorf("%s: the metadata was asked for with its checksum: %v", c.name, v)
		}
	}
	// Refused metadata says nothing of the key.
	s, _ := newFake(t, answer{status: 403, header: map[string]string{"X-Amz-Server-Side-Encryption": "aws:kms"}}, denied)
	_, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Details["required_permission"] != "s3:GetObject" {
		t.Errorf("without metadata: %+v", err)
	}
}

func TestErrorMapping(t *testing.T) {
	list := func(s *Store) error {
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		return err
	}
	statV := func(v string) func(s *Store) error {
		return func(s *Store) error {
			_, err := s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k", Version: v})
			return err
		}
	}
	stat := statV("")
	open := func(s *Store) error {
		_, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, nil)
		return err
	}
	marker := xmlError(404, "NoSuchKey")
	marker.header["X-Amz-Delete-Marker"] = "true"
	for _, c := range []struct {
		name      string
		do        func(*Store) error
		script    []answer
		code      string
		retryable bool
		requests  int
		details   map[string]any
	}{
		{"expired token", list, []answer{xmlError(400, "ExpiredToken")}, toolerr.CodeAuthError, false, 3, map[string]any{"reason": "expired", "upstream_code": "ExpiredToken"}},
		{"invalid token", list, []answer{xmlError(400, "InvalidToken")}, toolerr.CodeAuthError, false, 3, map[string]any{"reason": "rejected"}},
		{"a wrong clock", list, []answer{xmlError(403, "RequestTimeTooSkewed")}, toolerr.CodeAuthError, false, -1, map[string]any{"reason": "rejected"}},
		{"unknown key id", list, []answer{xmlError(403, "InvalidAccessKeyId")}, toolerr.CodeAuthError, false, 1, map[string]any{"reason": "rejected"}},
		{"bad signature", list, []answer{xmlError(403, "SignatureDoesNotMatch")}, toolerr.CodeAuthError, false, 1, nil},
		{"404 while reading", open, []answer{xmlError(404, "NoSuchKey")}, toolerr.CodeObjectChanged, true, 1, nil},
		{"412 while reading", open, []answer{xmlError(412, "PreconditionFailed")}, toolerr.CodeObjectChanged, true, 1, nil},
		{"416 while reading", open, []answer{xmlError(416, "InvalidRange")}, toolerr.CodeObjectChanged, true, 1, nil},
		{"403 while reading", open, []answer{xmlError(403, "AccessDenied")}, toolerr.CodeAccessDenied, false, 1, map[string]any{"required_permission": "s3:GetObject"}},
		{"archived", open, []answer{xmlError(403, "InvalidObjectState")}, toolerr.CodeArchived, false, 1, nil},
		{"no bucket", list, []answer{xmlError(404, "NoSuchBucket")}, toolerr.CodeNotFound, false, 1, map[string]any{"what": "bucket", "request_id": "REQ1"}},
		{"no object", stat, []answer{{status: 404}, xmlError(404, "NoSuchKey")}, toolerr.CodeNotFound, false, 2, map[string]any{"what": "object"}},
		{"deleted object", stat, []answer{{status: 404}, marker}, toolerr.CodeNotFound, false, 2, map[string]any{"what": "object", "delete_marker": true}},
		{"no version", statV("V"), []answer{{status: 404}, xmlError(404, "NoSuchVersion")}, toolerr.CodeNotFound, false, 2, map[string]any{"what": "version"}},
		{"a delete marker's version", statV("V"), []answer{{status: 405}}, toolerr.CodeNotFound, false, 1, map[string]any{"what": "version", "delete_marker": true}},
		{"a malformed version", statV("V"), []answer{{status: 400}, xmlError(400, "InvalidArgument")}, toolerr.CodeInvalidArguments, false, 2, map[string]any{"argument": "version"}},
		{"400 without a version", stat, []answer{{status: 400}, xmlError(400, "InvalidArgument")}, toolerr.CodeUpstreamError, false, 2, nil},
		{"an expired token behind a HEAD", stat, []answer{{status: 400}, xmlError(400, "ExpiredToken")}, toolerr.CodeAuthError, false, 2, map[string]any{"reason": "expired"}},
		{"403 stat", stat, []answer{{status: 403}, xmlError(403, "AccessDenied")}, toolerr.CodeAccessDenied, false, 2, map[string]any{"required_permission": "s3:GetObject"}},
		{"403 stat of a version", statV("V"), []answer{{status: 403}, xmlError(403, "AccessDenied")}, toolerr.CodeAccessDenied, false, 2, map[string]any{"required_permission": "s3:GetObjectVersion"}},
		{"403, and the byte is readable", stat, []answer{{status: 403}, {206, nil, "x"}}, toolerr.CodeAccessDenied, false, 2, nil},
		{"404, and the GET fails elsewhere", stat, []answer{{status: 404}, xmlError(503, "SlowDown")}, toolerr.CodeNotFound, false, 2, map[string]any{"what": "unknown"}},
		{"403 list", list, []answer{xmlError(403, "AccessDenied")}, toolerr.CodeAccessDenied, false, 1, map[string]any{"required_permission": "s3:ListBucket"}},
		{"slow down", list, []answer{xmlError(503, "SlowDown")}, toolerr.CodeRateLimited, true, 3, nil},
		{"429", list, []answer{xmlError(429, "TooManyRequests")}, toolerr.CodeRateLimited, true, -1, nil},
		{"500", list, []answer{xmlError(500, "InternalError")}, toolerr.CodeUpstreamError, true, 3, map[string]any{"http_status": 500}},
		{"another 400", list, []answer{xmlError(400, "InvalidRequest")}, toolerr.CodeUpstreamError, false, 1, nil},
	} {
		s, f := newFake(t, c.script...)
		err := c.do(s)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != c.code || te.Retryable != c.retryable || (c.requests >= 0 && len(f.requests) != c.requests) {
			t.Errorf("%s: %v after %d requests, want %s, %v, %d", c.name, err, len(f.requests), c.code, c.retryable, c.requests)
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
		if s.cur == nil != (te.Code == toolerr.CodeAuthError) {
			t.Errorf("%s: the session was dropped: %v", c.name, s.cur == nil)
		}
	}
}

func TestACancelledCallIsCancelled(t *testing.T) {
	s, _ := newFake(t, answer{status: 200, body: `<ListBucketResult><Name>bkt</Name></ListBucketResult>`})
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.List(cctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeCancelled {
		t.Error(err)
	}
	if _, err := s.Open(cctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, nil); code(err) != toolerr.CodeCancelled {
		t.Error(err)
	}
}

// A list whose body is cut or stalls is a failure that can be retried, not a
// short list and not a call that never ends. It is not retried here.
func TestAListThatStopsPartWay(t *testing.T) {
	stall := make(chan struct{})
	gets := 0
	for _, stalls := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
			if r.Method == http.MethodHead {
				return
			}
			gets++
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, "<ListVersionsResult><Name>bkt</Name>")
			w.(http.Flusher).Flush()
			if stalls {
				<-stall
			}
		}))
		defer srv.Close()
		s, _ := newFake(t, answer{status: 200})
		s.idle = 50 * time.Millisecond
		load := s.load
		s.load = func(ctx context.Context) (aws.Config, error) {
			cfg, err := load(ctx)
			cfg.BaseEndpoint = &srv.URL
			return cfg, err
		}
		q := store.ListQuery{Bucket: "bkt", Max: 1}
		for name, list := range map[string]func() error{
			"buckets":  func() error { _, err := s.ListBuckets(ctx, "", 1); return err },
			"objects":  func() error { _, err := s.List(ctx, q); return err },
			"versions": func() error { _, err := s.ListVersions(ctx, q); return err },
		} {
			gets = 0
			err := list()
			var te *mcptool.Error
			if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable || gets != 1 {
				t.Errorf("stalls %v, %s: %+v after %d requests", stalls, name, te, gets)
			}
		}
	}
	close(stall)
}

func TestTransportFailures(t *testing.T) {
	s, f := newFake(t, answer{status: 200})
	load := s.load
	s.load = func(ctx context.Context) (aws.Config, error) {
		cfg, err := load(ctx)
		cfg.BaseEndpoint = aws.String("http://127.0.0.1:1")
		return cfg, err
	}
	_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable || strings.Contains(te.Message, "127.0.0.1") || len(f.requests) != 0 {
		t.Errorf("no server: %v", err)
	}

	stall := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
			return
		}
		_, _ = io.WriteString(w, "part")
		w.(http.Flusher).Flush()
		<-stall
	}))
	defer srv.Close()
	defer close(stall)
	s, _ = newFake(t, answer{status: 200})
	load = s.load
	s.load = func(ctx context.Context) (aws.Config, error) {
		cfg, err := load(ctx)
		cfg.BaseEndpoint = &srv.URL
		return cfg, err
	}
	s.idle = 50 * time.Millisecond
	body, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(body)
	if string(b) != "part" || !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable {
		t.Errorf("a stalled body: %q, %v", b, err)
	}
}

// No request may accept charges, whatever is asked for.
func TestNoRequestAcceptsCharges(t *testing.T) {
	s, f := newFake(t, answer{status: 404})
	_, _ = s.ListBuckets(ctx, "", 1)
	_, _ = s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	_, _ = s.ListVersions(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	_, _ = s.Stat(ctx, store.Ref{Bucket: "bkt", Key: "k"})
	_, _ = s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, &store.Range{Length: 1})
	if len(f.requests) != 6 { // Stat asks twice
		t.Fatalf("%d requests, want 6", len(f.requests))
	}
	for _, r := range f.requests {
		if r.Header.Get("X-Amz-Request-Payer") != "" {
			t.Errorf("%s %s accepts charges", r.Method, r.URL)
		}
	}
}

// A refusal whose body never ends does not hold the call: after a HEAD the
// status is known, and a content request can be tried again.
func TestARefusalThatStalls(t *testing.T) {
	stall := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
		if r.Method == http.MethodHead && strings.Count(r.URL.Path, "/") == 1 {
			return
		}
		w.WriteHeader(403)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.WriteString(w, "<Error>")
		w.(http.Flusher).Flush()
		<-stall
	}))
	defer srv.Close()
	defer close(stall)
	s, _ := newFake(t, answer{status: 200})
	load := s.load
	s.load = func(ctx context.Context) (aws.Config, error) {
		cfg, err := load(ctx)
		cfg.BaseEndpoint = &srv.URL
		return cfg, err
	}
	s.idle = 50 * time.Millisecond
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.Stat(cctx, store.Ref{Bucket: "bkt", Key: "k"}); code(err) != toolerr.CodeAccessDenied {
		t.Errorf("Stat: %v", err)
	}
	_, err := s.Open(cctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, nil)
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable {
		t.Errorf("Open: %v", err)
	}
}

// A key that is not UTF-8 would name another object once it is JSON.
func TestAKeyThatIsNotUTF8FailsThePage(t *testing.T) {
	s, _ := newFake(t, answer{status: 200, body: `<ListBucketResult><Name>bkt</Name><Contents><Key>a%FFb</Key><Size>1</Size></Contents></ListBucketResult>`})
	if p, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); code(err) != toolerr.CodeUpstreamError {
		t.Errorf("%+v, %v", p.Entries, err)
	}
}

// A redirect whose body never ends cannot be followed, but the call can be
// made again, and then asks for the region again.
func TestARedirectThatStalls(t *testing.T) {
	stall := make(chan struct{})
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			asked++
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
			return
		}
		w.WriteHeader(301)
		_, _ = io.WriteString(w, "<Error>")
		w.(http.Flusher).Flush()
		<-stall
	}))
	defer srv.Close()
	defer close(stall)
	s, _ := newFake(t, answer{status: 200})
	load := s.load
	s.load = func(ctx context.Context) (aws.Config, error) {
		cfg, err := load(ctx)
		cfg.BaseEndpoint = &srv.URL
		return cfg, err
	}
	s.idle = 50 * time.Millisecond
	for name, do := range map[string]func() error{
		"List": func() error { _, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}); return err },
		"Open": func() error {
			_, err := s.Open(ctx, store.Ref{Bucket: "bkt", Key: "k"}, store.Pin{ETag: "e"}, nil)
			return err
		},
	} {
		asked = 0
		for i := 1; i <= 2; i++ {
			err := do()
			var te *mcptool.Error
			if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable || asked != i {
				t.Errorf("%s: %+v after %d region questions, want %d", name, te, asked, i)
			}
		}
	}
}
