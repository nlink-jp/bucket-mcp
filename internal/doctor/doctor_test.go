package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/store"
)

const content = "MARK-content"

// cloud is a provider whose every operation answers from fails, by name. It is
// strict where the real ones are: a pin is the one Stat gave, and no range fits
// an empty object.
type cloud struct {
	fails   map[string]error
	keys    []string
	size    int64
	version string
	empty   int  // pages without an entry before the first one
	short   bool // the content stops before its first byte
	calls   []string
}

func (c *cloud) did(op, about string) error {
	c.calls = append(c.calls, strings.TrimSpace(op+" "+about))
	return c.fails[op]
}

func (c *cloud) Credentials(context.Context) error { return c.did("credentials", "") }

func (c *cloud) ListBuckets(_ context.Context, token string, max int) (store.BucketPage, error) {
	if token != "" || max != 1 {
		return store.BucketPage{}, errors.New("more than one bucket was asked for")
	}
	return store.BucketPage{Buckets: []store.Bucket{{Name: "MARK-bucket"}}, Next: "T"}, c.did("buckets", "")
}

func (c *cloud) List(_ context.Context, q store.ListQuery) (store.Page, error) {
	if q.Delimiter != "" || q.Max != 1 {
		return store.Page{}, errors.New("not one entry without levels")
	}
	if err := c.did("list", q.Bucket+"/"+q.Prefix); err != nil {
		return store.Page{}, err
	}
	if len(q.Token) < c.empty {
		return store.Page{Next: q.Token + "T"}, nil
	}
	for _, k := range c.keys {
		if strings.HasPrefix(k, q.Prefix) {
			return store.Page{Entries: []store.Entry{{Key: k}}, Next: q.Token + "T"}, nil
		}
	}
	return store.Page{}, nil
}

func (c *cloud) ListVersions(_ context.Context, q store.ListQuery) (store.Page, error) {
	if q.Delimiter != "" || q.Token != "" || q.Max != 1 {
		return store.Page{}, errors.New("not one entry of one page")
	}
	return store.Page{Versions: []store.VersionEntry{{Key: "MARK-key", Version: "MARK-version"}}}, c.did("versions", q.Bucket+"/"+q.Prefix)
}

func (c *cloud) Stat(_ context.Context, r store.Ref) (store.Object, error) {
	op := "stat"
	if r.Version != "" {
		op = "stat-version"
		if r.Version != c.version {
			return store.Object{}, errors.New("another version was asked for")
		}
	}
	return store.Object{
		Size: c.size, Encryption: "sse-s3", Version: c.version, ETag: "MARK-etag", ContentType: "MARK-type",
		UserMetadata: map[string]string{"note": "MARK-metadata"}, Pin: store.Pin{ETag: "the-pin"},
	}, c.did(op, r.Bucket+"/"+r.Key)
}

func (c *cloud) Open(_ context.Context, r store.Ref, p store.Pin, rng *store.Range) (io.ReadCloser, error) {
	if p != (store.Pin{ETag: "the-pin"}) {
		return nil, errors.New("not the pin Stat gave")
	}
	if (rng == nil) != (c.size == 0) || rng != nil && *rng != (store.Range{Length: 1}) {
		return nil, errors.New("not the first byte")
	}
	if err := c.did("open", r.Bucket+"/"+r.Key); err != nil {
		return nil, err
	}
	n := min(c.size, 1)
	if c.short {
		n = 0
	}
	return io.NopCloser(strings.NewReader(content[:n])), nil
}

func fails(op, code string, details ...string) map[string]error {
	return map[string]error{op: failure(code, details...)}
}

func failure(code string, details ...string) error {
	e := mcptool.NewError(code, "what "+code+" says")
	for i := 0; i < len(details); i += 2 {
		e = e.With(details[i], details[i+1])
	}
	return e
}

func good() *cloud {
	return &cloud{keys: []string{"a.txt", "a.txt.old", "logs/1"}, size: int64(len(content))}
}

func run(t *testing.T, s3, gcs *cloud, uris ...string) (string, bool) {
	t.Helper()
	providers := map[objuri.Provider]Provider{}
	if s3 != nil {
		providers[objuri.S3] = s3
	}
	if gcs != nil {
		providers[objuri.GCS] = gcs
	}
	var parsed []objuri.URI
	for _, u := range uris {
		p, err := objuri.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, p)
	}
	var out bytes.Buffer
	r := NewReport(&out)
	Run(context.Background(), r, providers, parsed)
	ok := r.End()
	if strings.Contains(out.String(), "MARK") {
		t.Errorf("the report holds what it must not:\n%s", out.String())
	}
	if ok == strings.Contains(out.String(), "[FAIL]") {
		t.Errorf("passed is %v for\n%s", ok, out.String())
	}
	return out.String(), ok
}

// The rows of design §12.3 and §12.4. want is the whole report, with the parts
// every case shares cut off: the two provider lines and the last line.
func TestAddresses(t *testing.T) {
	const obj = "s3://bkt/a.txt"
	for name, c := range map[string]struct {
		change func(*cloud)
		uri    string
		want   string
	}{
		"an object": {uri: obj, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"an object with a version": {uri: obj, change: func(c *cloud) { c.version = "MARK-v1" }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[OK]   s3://bkt/a.txt list_object_versions: the list works
[OK]   s3://bkt/a.txt version argument: a named version can be read`},
		"an empty object": {uri: obj, change: func(c *cloud) { c.size = 0 }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 0 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"content that stops": {uri: obj, change: func(c *cloud) { c.short = true }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[FAIL] s3://bkt/a.txt read_object: the content did not arrive whole (integrity_failed)
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"only a longer key is listed": {uri: "s3://bkt/a.tx", want: `
[OK]   s3://bkt/a.tx list_objects: the list works, but does not hold this object
[OK]   s3://bkt/a.tx stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.tx read_object: the content can be read
[OK]   s3://bkt/a.tx list_object_versions: the list works`},
		"after empty pages": {uri: obj, change: func(c *cloud) { c.empty = 2 }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"a prefix": {uri: "s3://bkt/logs/", want: `
[OK]   s3://bkt/logs/ list_objects: the list works
[OK]   s3://bkt/logs/ list_object_versions: the list works
[SKIP] s3 objects: reading was not checked; name an object: bucket-mcp doctor s3://bucket/key`},
		"a prefix with nothing": {uri: "s3://bkt/none/", want: `
[OK]   s3://bkt/none/ list_objects: the list works, but nothing is there
[OK]   s3://bkt/none/ list_object_versions: the list works
[SKIP] s3 objects: reading was not checked; name an object: bucket-mcp doctor s3://bucket/key`},
		"a prefix with only empty pages": {uri: "s3://bkt", change: func(c *cloud) { c.empty = 1000 }, want: `
[OK]   s3://bkt/ list_objects: the list works, but its first pages are empty
[OK]   s3://bkt/ list_object_versions: the list works
[SKIP] s3 objects: reading was not checked; name an object: bucket-mcp doctor s3://bucket/key`},
		"a prefix that cannot be listed": {uri: "s3://bkt/", change: func(c *cloud) {
			c.fails = fails("list", "access_denied", "required_permission", "s3:ListBucket")
		}, want: `
[FAIL] s3://bkt/ list_objects: what access_denied says (access_denied)
[OK]   s3://bkt/ list_object_versions: the list works
[SKIP] s3 objects: reading was not checked; name an object: bucket-mcp doctor s3://bucket/key`},
		"an object that cannot be listed": {uri: obj, change: func(c *cloud) {
			c.fails = fails("list", "access_denied", "required_permission", "s3:ListBucket")
		}, want: `
[NOTE] s3://bkt/a.txt list_objects: refused; needs s3:ListBucket. list_objects cannot be used there
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"the sign-in ends at the list": {uri: obj, change: func(c *cloud) { c.fails = fails("list", "auth_error") }, want: `
[FAIL] s3://bkt/a.txt list_objects: what auth_error says (auth_error)
[SKIP] s3: nothing else was checked, because there are no usable credentials`},
		"a list that fails otherwise": {uri: obj, change: func(c *cloud) { c.fails = fails("list", "rate_limited") }, want: `
[FAIL] s3://bkt/a.txt list_objects: what rate_limited says (rate_limited)
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"no such bucket": {uri: obj, change: func(c *cloud) { c.fails = fails("list", "not_found") }, want: `
[FAIL] s3://bkt/a.txt list_objects: what not_found says (not_found)
[SKIP] s3://bkt/a.txt: nothing else was checked, because of the failure above`},
		"no metadata": {uri: obj, change: func(c *cloud) {
			c.version = "MARK-v1"
			c.fails = fails("stat", "access_denied", "required_permission", "s3:GetObject", "http_status", "403", "upstream_code", "AccessDenied", "request_id", "R1")
		}, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[FAIL] s3://bkt/a.txt stat_object: what access_denied says (access_denied, HTTP 403, AccessDenied, request R1)
[SKIP] s3://bkt/a.txt read_object: not checked, because of the failure above
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"no content": {uri: obj, change: func(c *cloud) { c.fails = fails("open", "access_denied", "required_permission", "kms:Decrypt") }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[FAIL] s3://bkt/a.txt read_object: what access_denied says (access_denied)
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"no versions": {uri: obj, change: func(c *cloud) {
			c.version = "MARK-v1"
			c.fails = map[string]error{
				"versions":     failure("access_denied", "required_permission", "s3:ListBucketVersions"),
				"stat-version": failure("access_denied", "required_permission", "s3:GetObjectVersion"),
			}
		}, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[NOTE] s3://bkt/a.txt list_object_versions: refused; needs s3:ListBucketVersions. Only list_object_versions is affected
[NOTE] s3://bkt/a.txt version argument: refused; needs s3:GetObjectVersion. Only the version argument is affected`},
		"versions that fail otherwise": {uri: obj, change: func(c *cloud) {
			c.version = "MARK-v1"
			c.fails = map[string]error{"versions": failure("upstream_error"), "stat-version": failure("not_found")}
		}, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[FAIL] s3://bkt/a.txt list_object_versions: what upstream_error says (upstream_error)
[FAIL] s3://bkt/a.txt version argument: what not_found says (not_found)`},
		"the sign-in ends part way": {uri: obj, change: func(c *cloud) { c.fails = fails("stat", "auth_error") }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[FAIL] s3://bkt/a.txt stat_object: what auth_error says (auth_error)
[SKIP] s3: nothing else was checked, because there are no usable credentials`},
		"an error that is not ours": {uri: obj, change: func(c *cloud) { c.fails = map[string]error{"open": errors.New("MARK")} }, want: `
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 12 bytes, sse-s3
[FAIL] s3://bkt/a.txt read_object: it failed in a way nothing classified (internal_error)
[OK]   s3://bkt/a.txt list_object_versions: the list works`},
		"a key that would act on the terminal": {uri: "s3://bkt/\x1b[2Ja/", want: `
[OK]   "s3://bkt/\x1b[2Ja/" list_objects: the list works, but nothing is there
[OK]   "s3://bkt/\x1b[2Ja/" list_object_versions: the list works
[SKIP] s3 objects: reading was not checked; name an object: bucket-mcp doctor s3://bucket/key`},
		"a provider without a section": {uri: "gs://bkt/a.txt", want: `
[FAIL] gs://bkt/a.txt: gcs is not configured: the config has no [gcp] section (provider_not_configured)
[SKIP] s3 objects: reading was not checked; name an object: bucket-mcp doctor s3://bucket/key`},
	} {
		s3 := good()
		if c.change != nil {
			c.change(s3)
		}
		got, _ := run(t, s3, nil, c.uri)
		n := strings.Count(c.want, "[FAIL]")
		last := map[int]string{0: "no check failed", 1: "1 check failed"}[n]
		if n > 1 {
			last = fmt.Sprintf("%d checks failed", n)
		}
		want := "[OK]   s3 credentials: obtained\n[OK]   s3 list_buckets: the list works" + c.want + "\ndoctor: " + last + "\n"
		if got != want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, want)
		}
	}
}

func TestProviders(t *testing.T) {
	const skipped = "\n[SKIP] gcs: nothing else was checked, because there are no usable credentials\n"
	const unread = "\n[SKIP] gcs objects: reading was not checked; name an object: bucket-mcp doctor gs://bucket/key\n"
	for name, c := range map[string]struct {
		fails map[string]error
		want  string
		ok    bool
	}{
		"all works": {nil, "[OK]   gcs credentials: obtained\n[OK]   gcs list_buckets: the list works" + unread, true},
		"no sign-in": {fails("credentials", "auth_error"),
			"[FAIL] gcs credentials: what auth_error says (auth_error)" + skipped, false},
		"the sign-in service fails": {fails("credentials", "upstream_error", "stage", "credentials"),
			"[FAIL] gcs credentials: what upstream_error says (upstream_error)" + skipped, false},
		"the credentials are not accepted": {fails("buckets", "auth_error"),
			"[OK]   gcs credentials: obtained\n[FAIL] gcs list_buckets: what auth_error says (auth_error)" + skipped, false},
		"no list": {fails("buckets", "access_denied", "required_permission", "storage.buckets.list"),
			"[OK]   gcs credentials: obtained\n[NOTE] gcs list_buckets: refused; needs storage.buckets.list. Only list_buckets is affected" + unread, true},
		"no project": {fails("buckets", "provider_not_configured"),
			"[OK]   gcs credentials: obtained\n[NOTE] gcs list_buckets: not checked: the config has no [gcp] project. Only list_buckets is affected" + unread, true},
		"the list fails": {fails("buckets", "upstream_error"),
			"[OK]   gcs credentials: obtained\n[FAIL] gcs list_buckets: what upstream_error says (upstream_error)" + unread, false},
	} {
		gcs := good()
		gcs.fails = c.fails
		got, ok := run(t, nil, gcs)
		if !strings.HasPrefix(got, c.want+"doctor: ") || ok != c.ok {
			t.Errorf("%s: %v\n%s\nwant\n%s", name, ok, got, c.want)
		}
	}
}

// One provider's failure, or one address's, does not stop the others.
func TestTheRestIsStillChecked(t *testing.T) {
	s3, gcs := good(), good()
	s3.fails = fails("credentials", "auth_error")
	got, _ := run(t, s3, gcs, "s3://bkt/a.txt", "gs://none/a.txt", "gs://bkt/a.txt")
	if want := []string{"credentials"}; !slices.Equal(s3.calls, want) {
		t.Errorf("after the credentials failed, S3 was asked %v", s3.calls)
	}
	if want := []string{"credentials", "buckets", "list none/a.txt", "stat none/a.txt", "open none/a.txt", "list bkt/a.txt", "stat bkt/a.txt", "open bkt/a.txt"}; !slices.Equal(gcs.calls, want) {
		t.Errorf("GCS was asked %v, want %v", gcs.calls, want)
	}
	if strings.Contains(got, "s3://") || strings.Contains(got, "objects: reading") {
		t.Errorf("more is said of S3 than that its credentials failed:\n%s", got)
	}

	// Each provider in turn, S3 first; then the addresses in their order. An
	// object among them is enough to have checked reading.
	s3, gcs = good(), good()
	got, _ = run(t, s3, gcs, "gs://bkt/a.txt", "s3://bkt/a.txt", "gs://bkt/logs/", "s3://bkt/logs/")
	var subjects []string
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		_, rest, _ := strings.Cut(line, " ")
		subject, _, _ := strings.Cut(strings.TrimSpace(rest), ": ")
		subjects = append(subjects, subject)
	}
	if want := []string{
		"s3 credentials", "s3 list_buckets", "gcs credentials", "gcs list_buckets",
		"gs://bkt/a.txt list_objects", "gs://bkt/a.txt stat_object", "gs://bkt/a.txt read_object",
		"s3://bkt/a.txt list_objects", "s3://bkt/a.txt stat_object", "s3://bkt/a.txt read_object", "s3://bkt/a.txt list_object_versions",
		"gs://bkt/logs/ list_objects", "s3://bkt/logs/ list_objects", "s3://bkt/logs/ list_object_versions",
	}; !slices.Equal(subjects[:len(subjects)-1], want) {
		t.Errorf("reported %q, want %q", subjects, want)
	}
	if want := []string{"credentials", "buckets", "list bkt/a.txt", "stat bkt/a.txt", "open bkt/a.txt", "versions bkt/a.txt", "list bkt/logs/", "versions bkt/logs/"}; !slices.Equal(s3.calls, want) {
		t.Errorf("S3 was asked %v, want %v", s3.calls, want)
	}

	// One permission serves both of GCS's lists.
	unlisted := good()
	unlisted.fails = fails("list", "access_denied", "required_permission", "storage.objects.list")
	got, _ = run(t, nil, unlisted, "gs://bkt/a.txt")
	if want := "[NOTE] gs://bkt/a.txt list_objects: refused; needs storage.objects.list. list_objects and list_object_versions cannot be used there\n"; !strings.Contains(got, want) {
		t.Errorf("%q is not in\n%s", want, got)
	}

	gone := good()
	gone.fails = fails("stat", "not_found")
	run(t, gone, nil, "s3://bkt/a.txt", "s3://two/a.txt")
	if !slices.Contains(gone.calls, "stat two/a.txt") {
		t.Errorf("the second address was not checked: %v", gone.calls)
	}
}
