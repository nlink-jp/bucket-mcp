package tools

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// download calls the tool with a work directory and more arguments.
func downloadArgsOf(uri, dir, more string) string {
	b, _ := json.Marshal(map[string]string{"uri": uri, "work_dir": dir})
	return strings.TrimSuffix(string(b), "}") + more + "}"
}

func TestDownloadObject(t *testing.T) {
	b := &bucket{content: "\x1f\x8bbinary", object: store.Object{ETag: "e1", Version: "v1", ContentType: "application/gzip", ContentEncoding: "gzip", Pin: store.Pin{ETag: "PIN", KMS: true}}}
	c := tooltest.Open(t, build(Stores{objuri.S3: b}))
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := succeed[downloadResult](t, c, "download_object", downloadArgsOf("s3://bkt/a/b.gz", dir, ""))
	// shasum -a 256 of the same bytes.
	want := downloadResult{"s3://bkt/a/b.gz", "v1", "e1", "application/gzip", "gzip", 8, "64cd9abcc51310191d845029c1e11b93b8704a92638a1a4f4ee83ee6f200933d", real, "bucket-mcp/b.gz", filepath.Join(real, "bucket-mcp", "b.gz")}
	if r != want {
		t.Errorf("got  %+v\nwant %+v", r, want)
	}
	if got, err := os.ReadFile(r.AbsPath); string(got) != b.content {
		t.Errorf("%q, %v", got, err)
	}
	if fmt.Sprint(b.calls) != "[stat bkt a/b.gz open a/b.gz {Version: ETag:PIN KMS:true} whole]" {
		t.Errorf("%v", b.calls)
	}

	// What can be refused without a request is.
	b.calls = nil
	if e := refuse(t, c, "download_object", downloadArgsOf("s3://bkt/a/b.gz", dir, ""), toolerr.CodeFileExists); e.Details["kind"] != "file" {
		t.Errorf("%+v", e)
	}
	refuse(t, c, "download_object", `{"uri":"s3://bkt/k"}`, workdir.CodeRequired)
	refuse(t, c, "download_object", downloadArgsOf("s3://bkt/k", "relative", ""), workdir.CodeInvalid)
	refuse(t, c, "download_object", downloadArgsOf("s3://bkt/k", filepath.Join(dir, "none"), ""), workdir.CodeNotFound)
	for _, more := range []string{`,"filename":""`, `,"filename":"../x"`, `,"filename":".x"`} {
		if e := refuse(t, c, "download_object", downloadArgsOf("s3://bkt/k", dir, more), toolerr.CodeInvalidArguments); e.Details["argument"] != "filename" {
			t.Errorf("%s: %+v", more, e)
		}
	}
	refuse(t, c, "download_object", downloadArgsOf("s3://bkt/dir/", dir, ""), toolerr.CodeInvalidArguments)
	if len(b.calls) != 0 {
		t.Errorf("sent: %v", b.calls)
	}

	b.content = "second"
	r = succeed[downloadResult](t, c, "download_object", downloadArgsOf("s3://bkt/dir/", dir, `,"filename":"b.gz","overwrite":true,"version":"V"`))
	if got, _ := os.ReadFile(r.AbsPath); string(got) != "second" || b.calls[0] != "stat bkt dir/ V" {
		t.Errorf("%q, %v", got, b.calls)
	}
}

func TestDownloadObjectRefuses(t *testing.T) {
	b := &bucket{content: strings.Repeat("x", 4097)}
	c := tooltest.Open(t, build(Stores{objuri.GCS: b}))
	dir := t.TempDir()
	e := refuse(t, c, "download_object", downloadArgsOf("gs://bkt/k", dir, ""), toolerr.CodeTooLarge)
	if fmt.Sprint(e.Details["size"], e.Details["max"]) != "4097 4096" || len(b.calls) != 1 {
		t.Errorf("%+v, %v", e, b.calls)
	}
	b.content = b.content[1:]
	succeed[downloadResult](t, c, "download_object", downloadArgsOf("gs://bkt/k", dir, ""))
	b.short = 1
	refuse(t, c, "download_object", downloadArgsOf("gs://bkt/short", dir, ""), toolerr.CodeIntegrityFailed)
	b.short, b.object.CRC32C = 0, "AAAAAA=="
	refuse(t, c, "download_object", downloadArgsOf("gs://bkt/crc", dir, ""), toolerr.CodeIntegrityFailed)
	b.content, b.object.CRC32C = "", "AAAAAA=="
	if r := succeed[downloadResult](t, c, "download_object", downloadArgsOf("gs://bkt/empty", dir, "")); r.Size != 0 {
		t.Errorf("%+v", r)
	}
	left, err := os.ReadDir(filepath.Join(dir, "bucket-mcp"))
	if err != nil || len(left) != 2 {
		t.Errorf("left: %v, %v", left, err)
	}
}

// The server's own config can be replaced neither where it usually is nor
// where --config says.
func TestTheServersOwnFilesAreOutOfReach(t *testing.T) {
	parent := t.TempDir()
	own := filepath.Join(parent, "bucket-mcp")
	b := &bucket{content: "[aws]"}
	open := func(places ...string) func(testing.TB) *mcptool.Server {
		return func(t testing.TB) *mcptool.Server {
			s, err := mcptool.New(mcptool.Info{Name: "bucket-mcp", Version: "test"}, mcptool.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			if err == nil {
				err = Register(s, Stores{objuri.S3: b}, limits, places)
			}
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	args := downloadArgsOf("s3://bkt/config.toml", parent, `,"overwrite":true`)

	refuse(t, tooltest.Open(t, open(own)), "download_object", args, workdir.CodeDenied)
	if _, err := os.Lstat(own); err == nil {
		t.Error("the directory was made")
	}

	if err := os.Mkdir(own, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(own, "config.toml")
	if err := os.WriteFile(file, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, place := range []string{own, file} {
		refuse(t, tooltest.Open(t, open(place)), "download_object", args, workdir.CodeDenied)
		if got, _ := os.ReadFile(file); string(got) != "mine" || len(b.calls) != 0 {
			t.Errorf("%q, %v", got, b.calls)
		}
	}
	// Beside the named file there is room.
	succeed[downloadResult](t, tooltest.Open(t, open(file)), "download_object", downloadArgsOf("s3://bkt/other", parent, ""))
}
