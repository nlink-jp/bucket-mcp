// Package doctor checks a setup by using it (design §12): it gets the
// credentials and reads the addresses the operator names, with the requests the
// tools send. It has no permission and no way to read of its own.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// Provider is a store that can also be asked for its credentials alone.
type Provider interface {
	store.Store
	// Credentials gets credentials as a tool call would. It sends nothing to
	// the storage service.
	Credentials(ctx context.Context) error
}

// Report writes one line per check, as each ends.
type Report struct {
	w      io.Writer
	failed int
}

func NewReport(w io.Writer) *Report { return &Report{w: w} }

func (r *Report) line(kind, subject, text string) {
	_, _ = fmt.Fprintf(r.w, "%-6s %s: %s\n", "["+kind+"]", subject, text)
}

func (r *Report) OK(subject, text string)   { r.line("OK", subject, text) }
func (r *Report) Note(subject, text string) { r.line("NOTE", subject, text) }
func (r *Report) Skip(subject, text string) { r.line("SKIP", subject, text) }
func (r *Report) Fail(subject, text string) { r.failed++; r.line("FAIL", subject, text) }

// End writes the last line and returns whether nothing failed.
func (r *Report) End() bool {
	switch r.failed {
	case 0:
		_, _ = fmt.Fprintln(r.w, "doctor: no check failed")
	case 1:
		_, _ = fmt.Fprintln(r.w, "doctor: 1 check failed")
	default:
		_, _ = fmt.Fprintf(r.w, "doctor: %d checks failed\n", r.failed)
	}
	return r.failed == 0
}

type checks struct {
	*Report
	ctx       context.Context
	providers map[objuri.Provider]Provider
	dead      map[objuri.Provider]bool // without usable credentials
}

// Run checks the configured providers, and then each address.
func Run(ctx context.Context, r *Report, providers map[objuri.Provider]Provider, uris []objuri.URI) {
	c := &checks{Report: r, ctx: ctx, providers: providers, dead: map[objuri.Provider]bool{}}
	order := []objuri.Provider{objuri.S3, objuri.GCS}
	for _, name := range order {
		if p := providers[name]; p != nil {
			c.provider(name, p)
		}
	}
	read := map[objuri.Provider]bool{}
	for _, u := range uris {
		read[u.Provider] = read[u.Provider] || !isPrefix(u)
		c.address(u)
	}
	for _, name := range order {
		if providers[name] != nil && !read[name] && !c.dead[name] {
			c.Skip(string(name)+" objects", "reading was not checked; name an object: bucket-mcp doctor "+objuri.URI{Provider: name, Bucket: "bucket", Key: "key"}.String())
		}
	}
}

// isPrefix tells a place to list from an object to read. A key that ends in /
// is taken as a prefix: such objects are markers with nothing to read.
func isPrefix(u objuri.URI) bool { return u.Key == "" || strings.HasSuffix(u.Key, "/") }

func (c *checks) provider(name objuri.Provider, p Provider) {
	if err := p.Credentials(c.ctx); err != nil {
		c.fail(name, string(name)+" credentials", err)
	} else {
		c.OK(string(name)+" credentials", "obtained")
	}
	if c.dead[name] {
		return
	}
	subject := string(name) + " list_buckets"
	_, err := p.ListBuckets(c.ctx, "", 1)
	switch codeOf(err) {
	case "":
		c.OK(subject, "the list works")
	case toolerr.CodeAccessDenied:
		c.Note(subject, refused(err)+" Only list_buckets is affected")
	case toolerr.CodeProviderNotConfigured:
		c.Note(subject, "not checked: the config has no [gcp] project. Only list_buckets is affected")
	default:
		c.fail(name, subject, err)
	}
}

func (c *checks) address(u objuri.URI) {
	subject := printable(u.String())
	p := c.providers[u.Provider]
	if p == nil {
		c.Fail(subject, describe(objuri.NotConfigured(u.Provider)))
		return
	}
	if c.dead[u.Provider] {
		return // said once for the provider
	}
	if !c.list(p, u, subject) || c.dead[u.Provider] {
		return
	}
	var version string
	if !isPrefix(u) {
		version = c.object(p, u, subject)
		if c.dead[u.Provider] {
			return
		}
	}
	if u.Provider != objuri.S3 {
		return // on GCS, versions need the permissions checked already
	}
	_, err := p.ListVersions(c.ctx, store.ListQuery{Bucket: u.Bucket, Prefix: u.Key, Max: 1})
	c.optional(u.Provider, subject+" list_object_versions", err, "the list works", "Only list_object_versions is affected")
	if version != "" && !c.dead[u.Provider] {
		_, err := p.Stat(c.ctx, store.Ref{Bucket: u.Bucket, Key: u.Key, Version: version})
		c.optional(u.Provider, subject+" version argument", err, "a named version can be read", "Only the version argument is affected")
	}
}

// list reports false when there is no such bucket, so that nothing else about
// the address is worth asking.
func (c *checks) list(p Provider, u objuri.URI, subject string) bool {
	line := subject + " list_objects"
	// The key sorts before every other key it begins, so one entry settles
	// whether it is there.
	var first *store.Entry
	rest, err := store.Collect(c.ctx, store.NewBudget(1, store.PageSize), "", func(ctx context.Context, token string, max int) (int, int, string, error) {
		page, err := p.List(ctx, store.ListQuery{Bucket: u.Bucket, Prefix: u.Key, Token: token, Max: max})
		if len(page.Entries) > 0 {
			first = &page.Entries[0]
		}
		return len(page.Entries), 0, page.Next, err
	})
	object := !isPrefix(u)
	switch code := codeOf(err); {
	case code == "" && object && first != nil && first.Key == u.Key:
		c.OK(line, "the object is listed")
	case code == "" && first == nil && rest != "":
		c.OK(line, "the list works, but its first pages are empty")
	case code == "" && object:
		c.OK(line, "the list works, but does not hold this object")
	case code == "" && first == nil:
		c.OK(line, "the list works, but nothing is there")
	case code == "":
		c.OK(line, "the list works")
	case code == toolerr.CodeAccessDenied && object:
		lost := "list_objects"
		if u.Provider == objuri.GCS { // where one permission serves both lists
			lost = "list_objects and list_object_versions"
		}
		c.Note(line, refused(err)+" "+lost+" cannot be used there")
	default:
		c.fail(u.Provider, line, err)
		if code == toolerr.CodeNotFound {
			c.Skip(subject, "nothing else was checked, because of the failure above")
			return false
		}
	}
	return true
}

// object checks the metadata and the first byte, and returns the version S3
// gave the object.
func (c *checks) object(p Provider, u objuri.URI, subject string) (version string) {
	ref := store.Ref{Bucket: u.Bucket, Key: u.Key}
	o, err := p.Stat(c.ctx, ref)
	if err != nil {
		c.fail(u.Provider, subject+" stat_object", err)
		if !c.dead[u.Provider] {
			c.Skip(subject+" read_object", "not checked, because of the failure above")
		}
		return ""
	}
	c.OK(subject+" stat_object", fmt.Sprintf("%d bytes, %s", o.Size, printable(o.Encryption)))
	if err := firstByte(c.ctx, p, ref, o); err != nil {
		c.fail(u.Provider, subject+" read_object", err)
	} else {
		c.OK(subject+" read_object", "the content can be read")
	}
	return o.Version
}

// firstByte reads one byte and forgets it. No range fits an empty object, which
// is asked for whole.
func firstByte(ctx context.Context, p Provider, ref store.Ref, o store.Object) error {
	var rng *store.Range
	if o.Size > 0 {
		rng = &store.Range{Length: 1}
	}
	body, err := p.Open(ctx, ref, o.Pin, rng)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	n, err := io.Copy(io.Discard, body)
	if err == nil && n != min(o.Size, 1) {
		return mcptool.NewError(toolerr.CodeIntegrityFailed, "the content did not arrive whole")
	}
	return err
}

// optional reports a check whose refusal costs one tool or argument only.
func (c *checks) optional(name objuri.Provider, line string, err error, ok, affected string) {
	switch codeOf(err) {
	case "":
		c.OK(line, ok)
	case toolerr.CodeAccessDenied:
		c.Note(line, refused(err)+" "+affected)
	default:
		c.fail(name, line, err)
	}
}

// fail reports err. Without credentials nothing else of the provider can be
// checked, which is said once.
func (c *checks) fail(name objuri.Provider, line string, err error) {
	c.Fail(line, describe(err))
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return
	}
	if te.Code == toolerr.CodeAuthError || (te.Code == toolerr.CodeUpstreamError && te.Details["stage"] == "credentials") {
		c.dead[name] = true
		c.Skip(string(name), "nothing else was checked, because there are no usable credentials")
	}
}

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	var te *mcptool.Error
	if errors.As(err, &te) {
		return te.Code
	}
	return toolerr.CodeInternalError
}

// refused names the permission a refusal carries.
func refused(err error) string {
	var te *mcptool.Error
	if errors.As(err, &te) {
		if p, ok := te.Details["required_permission"].(string); ok {
			return "refused; needs " + p + "."
		}
	}
	return "refused."
}

// describe is a tool error as one line. Any other error is not quoted: only
// tool errors are known to hold our own words.
func describe(err error) string {
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return "it failed in a way nothing classified (" + toolerr.CodeInternalError + ")"
	}
	parts := []string{te.Code}
	if v, ok := te.Details["http_status"]; ok {
		parts = append(parts, fmt.Sprintf("HTTP %v", v))
	}
	if v, ok := te.Details["upstream_code"]; ok {
		parts = append(parts, fmt.Sprint(v))
	}
	if v, ok := te.Details["request_id"]; ok {
		parts = append(parts, fmt.Sprintf("request %v", v))
	}
	return te.Message + " (" + strings.Join(parts, ", ") + ")"
}

// printable keeps what a key may hold, an escape sequence for example, from
// acting on the terminal.
func printable(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(s)
	}
	return s
}
