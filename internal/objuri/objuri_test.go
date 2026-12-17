package objuri

import (
	"errors"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

func TestParseKeepsTheKeyByteForByte(t *testing.T) {
	for _, c := range []struct {
		in   string
		want URI
	}{
		{"s3://bkt/a.txt", URI{S3, "bkt", "a.txt"}},
		{"gs://bkt/a.txt", URI{GCS, "bkt", "a.txt"}},
		{"s3://bkt", URI{S3, "bkt", ""}},
		{"s3://bkt/", URI{S3, "bkt", ""}},
		{"s3://bkt//x", URI{S3, "bkt", "/x"}},
		{"s3://bkt/a//b/", URI{S3, "bkt", "a//b/"}},
		{"s3://bkt/a%20b", URI{S3, "bkt", "a%20b"}},
		{"s3://bkt/a?b=c#d", URI{S3, "bkt", "a?b=c#d"}},
		{"s3://bkt/a+b c", URI{S3, "bkt", "a+b c"}},
		{"s3://bkt/../x", URI{S3, "bkt", "../x"}},
		{"s3://bkt/.", URI{S3, "bkt", "."}},
		{"gs://my_bkt.example.com/日本語", URI{GCS, "my_bkt.example.com", "日本語"}},
		{"s3://bkt/" + strings.Repeat("k", 1024), URI{S3, "bkt", strings.Repeat("k", 1024)}},
		{"gs://" + strings.Repeat("b", 222) + "/k", URI{GCS, strings.Repeat("b", 222), "k"}},
	} {
		got, err := Parse(c.in)
		if err != nil || got != c.want {
			t.Errorf("Parse(%.60q) = %+v, %v", c.in, got, err)
			continue
		}
		if again, err := Parse(got.String()); err != nil || again != got {
			t.Errorf("%.60q does not survive String: %+v, %v", c.in, again, err)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, in := range []string{
		"", "bkt/key", "S3://bkt/k", "https://bkt.s3.amazonaws.com/k", "s3:/bkt/k", "gcs://bkt/k",
		"s3://", "s3:///k", "s3://ab/k", "s3://-bkt/k", "s3://.bkt/k",
		"s3://b@evil.example/k", "s3://bkt:443/k", "s3://bkt?x/k", "s3://bkt#x/k", "s3://bk%74/k", "s3://バケット/k", "s3://bk t/k",
		"s3://arn:aws:s3:us-east-1:111122223333:accesspoint/x/k",
		"s3://bkt--use1-az4--x-s3/k", "s3://bkt--xa-s3/k", "s3://bkt--op-s3/k",
		"s3://bkt/" + strings.Repeat("k", 1025),
		"gs://" + strings.Repeat("b", 223) + "/k",
		"s3://bkt/a\x00b", "s3://bkt/a\nb", "s3://bkt/a\rb", "s3://bkt/\xff",
		"gs://bkt/.", "gs://bkt/..",
	} {
		_, err := Parse(in)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments || te.Details["argument"] != "uri" {
			t.Errorf("Parse(%.60q) = %v, want invalid_arguments on uri", in, err)
		}
	}
}

func TestParseObjectNeedsAKey(t *testing.T) {
	for _, in := range []string{"s3://bkt", "gs://bkt/"} {
		if _, err := ParseObject(in); err == nil {
			t.Errorf("ParseObject(%q) accepted a bucket", in)
		}
	}
	if u, err := ParseObject("s3://bkt/dir/"); err != nil || u.Key != "dir/" {
		t.Errorf("a key ending in / is an object too: %+v, %v", u, err)
	}
}

func TestCheckRange(t *testing.T) {
	for _, c := range []struct{ prefix, after, before, argument string }{
		{"", "", "", ""}, {"p/E1.", "p/E1.2026-12-16", "p/E1.2026-12-18", ""}, {"p/", "p/", "", ""}, {"p/", "", "p/é", ""},
		{"", "a%2Fb?#", "", ""}, {"s3://x/", "s3://x/a", "", ""}, {"", strings.Repeat("k", 1024), "", ""},
		{"p/E1.", "2026-12-16", "", "key_after"}, {"p/E1.", "", "2026-12-18", "key_before"},
		{"p/", "s3://b/p/a", "", "key_after"}, {"", "s3://b/a", "", "key_after"}, {"", "", "gs://b/a", "key_before"},
		{"p/", "p/b", "p/a", "key_before"}, {"p/", "p/a", "p/a", "key_before"}, {"", "é", "z", "key_before"},
		{"", "a\x00", "", "key_after"}, {"", "", "a\nb", "key_before"}, {"", "a\rb", "", "key_after"},
		{"", "a\xff", "", "key_after"}, {"", strings.Repeat("k", 1025), "", "key_after"},
	} {
		err := CheckRange(c.prefix, c.after, c.before)
		var te *mcptool.Error
		if c.argument == "" && err != nil || c.argument != "" && (!errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments || te.Details["argument"] != c.argument) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
