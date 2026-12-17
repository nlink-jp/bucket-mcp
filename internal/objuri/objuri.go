// Package objuri reads s3:// and gs:// object addresses (design §3).
//
// Everything after the bucket is the key or prefix, byte for byte: nothing is
// percent-decoded and '?' and '#' mean nothing, because both are ordinary
// characters in an object key.
package objuri

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// Provider names a storage service, as the provider argument spells it.
type Provider string

const (
	S3  Provider = "s3"
	GCS Provider = "gcs"
)

const maxKeyBytes = 1024

// URI is one address. Key is a prefix for the list tools and may be empty.
type URI struct {
	Provider Provider
	Bucket   string
	Key      string
}

// String writes the address back; Parse(u.String()) is u.
func (u URI) String() string {
	scheme := "s3://"
	if u.Provider == GCS {
		scheme = "gs://"
	}
	return scheme + u.Bucket + "/" + u.Key
}

// bucketName keeps out characters that could change the request's host or
// path. The providers' full naming rules are left to them.
var bucketName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,221}$`)

// Suffixes for which the S3 SDK sends the request somewhere else.
var s3OtherKinds = []string{"--x-s3", "--xa-s3", "--op-s3"}

// Parse reads an address whose key part may be empty or a prefix.
func Parse(s string) (URI, error) {
	var u URI
	var rest string
	switch {
	case strings.HasPrefix(s, "s3://"):
		u.Provider, rest = S3, s[len("s3://"):]
	case strings.HasPrefix(s, "gs://"):
		u.Provider, rest = GCS, s[len("gs://"):]
	default:
		return URI{}, bad("uri must start with s3:// or gs:// (lower case)")
	}
	u.Bucket, u.Key, _ = strings.Cut(rest, "/")
	if u.Provider == S3 && strings.HasPrefix(rest, "arn:") {
		return URI{}, bad("S3 ARNs (access points) are not supported; use s3://<bucket>/<key>")
	}
	if !bucketName.MatchString(u.Bucket) {
		return URI{}, bad("uri does not name a bucket: 3-222 letters, digits, '.', '_' or '-', starting with a letter or digit")
	}
	if u.Provider == S3 {
		for _, suffix := range s3OtherKinds {
			if strings.HasSuffix(u.Bucket, suffix) {
				return URI{}, bad("S3 bucket names ending in " + suffix + " (directory buckets and access points) are not supported")
			}
		}
	}
	if why := unusable(u.Key); why != "" {
		return URI{}, bad("the key in uri " + why)
	}
	if u.Provider == GCS && (u.Key == "." || u.Key == "..") {
		return URI{}, bad("GCS objects cannot be named . or ..")
	}
	return u, nil
}

// unusable says what is wrong with a key, "" when nothing is.
func unusable(key string) string {
	switch {
	case len(key) > maxKeyBytes:
		return "is longer than 1024 bytes"
	case !utf8.ValidString(key):
		return "is not valid UTF-8"
	case strings.ContainsAny(key, "\x00\r\n"):
		return "contains NUL, CR or LF"
	}
	return ""
}

// CheckRange checks the two ends of a key range under prefix; "" is no end. An
// end has to be a whole key: one that only continues the prefix would sort
// before or after everything under it, and the range would silently be nothing
// or everything.
func CheckRange(prefix, after, before string) error {
	for _, end := range []struct{ argument, key string }{{"key_after", after}, {"key_before", before}} {
		if end.key == "" {
			continue
		}
		refuse := func(why string) error {
			return mcptool.NewError(toolerr.CodeInvalidArguments, end.argument+" "+why).With("argument", end.argument)
		}
		if why := unusable(end.key); why != "" {
			return refuse(why)
		}
		if prefix == "" && (strings.HasPrefix(end.key, "s3://") || strings.HasPrefix(end.key, "gs://")) {
			return refuse("is an address; give the whole key without s3://<bucket>/ or gs://<bucket>/")
		}
		if !strings.HasPrefix(end.key, prefix) {
			return refuse("does not start with the prefix in uri; give the whole key, prefix included, without s3://<bucket>/ or gs://<bucket>/")
		}
	}
	if after != "" && before != "" && after >= before {
		return mcptool.NewError(toolerr.CodeInvalidArguments, "key_before must sort after key_after, byte by byte").With("argument", "key_before")
	}
	return nil
}

// ParseObject is Parse for the tools that take one object: the key is needed.
func ParseObject(s string) (URI, error) {
	u, err := Parse(s)
	if err != nil {
		return URI{}, err
	}
	if u.Key == "" {
		return URI{}, bad("uri names a bucket, not an object; add the object's key")
	}
	return u, nil
}

// NotConfigured is the refusal of a provider the config has no section for.
func NotConfigured(p Provider) error {
	section := map[Provider]string{S3: "aws", GCS: "gcp"}[p]
	return mcptool.Errorf(toolerr.CodeProviderNotConfigured, "%s is not configured: the config has no [%s] section", p, section).With("key", section)
}

func bad(msg string) error {
	return mcptool.NewError(toolerr.CodeInvalidArguments, msg).With("argument", "uri")
}
