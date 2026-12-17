//go:build live

// Package live runs the built server against real buckets (design §11). It is
// the one place where tests use real credentials. scripts/live makes the
// buckets and the principals that can only read them; `make live` runs this.
//
// What is right is asked of the provider's own command, acting as the same
// principal, not of this server or its SDK.
package live

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcp"
	"github.com/nlink-jp/mcp/client"
)

const root = "e2e/"

// keys are the current objects the setup scripts make, in the order of their
// UTF-8 bytes, which is the order of both providers.
var keys = []string{
	"e2e/archived", "e2e/binary", "e2e/folder/", "e2e/gz.txt", "e2e/long.txt",
	"e2e/special//double.txt", "e2e/special/a b+c%25&?#é 日本.txt", "e2e/text.txt", "e2e/versions.txt", "e2e/zero",
}

// version is one version as the provider's command tells it.
type version struct {
	key, id string
	marker  bool
	size    int64
}

// provider is the reference for one side.
type provider struct {
	scheme, name, bucket string
	current              []string
	versions             func(t *testing.T) []version
	fetch                func(t *testing.T, v version) []byte
	many                 func(t *testing.T) []listed // everything under many/
	unreadable           string                      // what download_objects fails with on many/archived, "" for nothing
	write                func() ([]byte, error)      // must fail
	refused              string                      // what the failure says
}

func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv("BUCKET_MCP_LIVE_" + name)
	if v == "" {
		t.Skipf("BUCKET_MCP_LIVE_%s is not set; see scripts/live", name)
	}
	return v
}

// run runs a provider's command and returns its standard output.
func run(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(name, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, args[0], err, stderr.String())
	}
	return out
}

// server is the built binary, spoken to over stdio.
type server struct {
	t *testing.T
	c *client.Client
}

func start(t *testing.T, config string) *server {
	t.Helper()
	bin, err := filepath.Abs("../../dist/bucket-mcp")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "serve", "--config", path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	conn, err := client.NewLineConn(out, in, func() { _ = cmd.Process.Kill() }, client.LineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Open(context.Background(), conn, client.Options{Client: mcp.Implementation{Name: "live", Version: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); _ = cmd.Wait() })
	return &server{t, c}
}

// listed is one object as the provider's command lists it.
type listed struct {
	key  string
	size int64
	md5  string
}

type object = map[string]any

// call returns a tool's answer and whether it is an error.
func (s *server) call(tool string, args object) (object, bool) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r, err := s.c.CallTool(ctx, tool, args, nil)
	if err != nil {
		s.t.Fatalf("%s: %v", tool, err)
	}
	var block struct{ Text string }
	var out object
	if len(r.Content) != 1 || json.Unmarshal(r.Content[0], &block) != nil || json.Unmarshal([]byte(block.Text), &out) != nil {
		s.t.Fatalf("%s: %s", tool, r.Content)
	}
	return out, r.IsError
}

func (s *server) ok(tool string, args object) object {
	s.t.Helper()
	out, failed := s.call(tool, args)
	if failed {
		s.t.Fatalf("%s %v: %v", tool, args, out)
	}
	return out
}

func (s *server) refused(tool string, args object, code string) object {
	s.t.Helper()
	out, failed := s.call(tool, args)
	if !failed || out["code"] != code {
		s.t.Errorf("%s %v: %v, want %s", tool, args, out, code)
	}
	details, _ := out["details"].(object)
	return details
}

// walk joins the pages of a list.
func (s *server) walk(tool, uri, field string, max int) []object {
	s.t.Helper()
	var all []object
	args := object{"uri": uri, "delimiter": "", "max_entries": max}
	for {
		r := s.ok(tool, args)
		for _, e := range r[field].([]any) {
			all = append(all, e.(object))
		}
		if r["truncated"] != true {
			return all
		}
		args["continuation_token"] = r["continuation_token"]
	}
}

func TestS3(t *testing.T) {
	bucket, profile := env(t, "S3_BUCKET"), env(t, "S3_PROFILE")
	aws := func(args ...string) []string { return append([]string{"--profile", profile, "s3api"}, args...) }
	current := append(slices.Clone(keys), "e2e/kms.txt")
	slices.Sort(current)
	p := provider{
		scheme: "s3://", name: "s3", bucket: bucket, current: current,
		versions: func(t *testing.T) []version {
			var out struct {
				Versions, DeleteMarkers []struct {
					Key, VersionId string
					Size           int64
				}
			}
			if err := json.Unmarshal(run(t, "aws", aws("list-object-versions", "--bucket", bucket, "--prefix", root, "--output", "json")...), &out); err != nil {
				t.Fatal(err)
			}
			var vs []version
			for _, v := range out.Versions {
				vs = append(vs, version{v.Key, v.VersionId, false, v.Size})
			}
			for _, v := range out.DeleteMarkers {
				vs = append(vs, version{v.Key, v.VersionId, true, 0})
			}
			return vs
		},
		fetch: func(t *testing.T, v version) []byte {
			to := filepath.Join(t.TempDir(), "object")
			run(t, "aws", aws("get-object", "--bucket", bucket, "--key", v.key, "--version-id", v.id, to)...)
			b, err := os.ReadFile(to)
			if err != nil {
				t.Fatal(err)
			}
			return b
		},
		many: func(t *testing.T) []listed {
			var out struct {
				Contents []struct {
					Key, ETag string
					Size      int64
				}
			}
			if err := json.Unmarshal(run(t, "aws", aws("list-objects-v2", "--bucket", bucket, "--prefix", "many/", "--output", "json")...), &out); err != nil {
				t.Fatal(err)
			}
			var ls []listed
			for _, o := range out.Contents {
				ls = append(ls, listed{o.Key, o.Size, strings.Trim(o.ETag, `"`)})
			}
			return ls
		},
		unreadable: "archived",
		write: func() ([]byte, error) {
			return exec.Command("aws", aws("put-object", "--bucket", bucket, "--key", root+"refused")...).CombinedOutput()
		},
		refused: "AccessDenied",
	}
	s := start(t, fmt.Sprintf("[aws]\nprofile = %q\n", profile))
	check(t, s, p)

	buckets := s.ok("list_buckets", object{"provider": "s3", "max_entries": 10000})["buckets"].([]any)
	if !slices.ContainsFunc(buckets, func(b any) bool { return b.(object)["name"] == bucket }) {
		t.Error("the test bucket is not listed")
	}
	for key, want := range map[string]string{"kms.txt": "sse-kms", "text.txt": "sse-s3"} {
		if o := s.ok("stat_object", object{"uri": "s3://" + bucket + "/" + root + key}); o["encryption"] != want {
			t.Errorf("%s: %v", key, o)
		}
	}
	// A multipart object's checksum is not the SDK's to check; its size is ours.
	if o := s.ok("stat_object", object{"uri": "s3://" + bucket + "/" + root + "binary"}); !strings.Contains(fmt.Sprint(o["etag"]), "-") {
		t.Errorf("the binary object was not sent in parts: %v", o)
	}
	archived := object{"uri": "s3://" + bucket + "/" + root + "archived"}
	if o := s.ok("stat_object", archived); o["storage_class"] != "GLACIER" {
		t.Errorf("%v", o)
	}
	s.refused("read_object", archived, "archived")
	archived["work_dir"] = t.TempDir()
	s.refused("download_object", archived, "archived")
	if d := s.refused("stat_object", object{"uri": "s3://" + bucket + "/" + root + "deleted.txt"}, "not_found"); d["delete_marker"] != true {
		t.Errorf("a deleted object: %v", d)
	}
	for _, v := range p.versions(t) {
		if v.marker {
			if d := s.refused("stat_object", object{"uri": "s3://" + bucket + "/" + v.key, "version": v.id}, "not_found"); d["delete_marker"] != true {
				t.Errorf("a delete marker: %v", d)
			}
		}
	}
	s.refused("stat_object", object{"uri": "s3://" + bucket + "/" + root + "text.txt", "version": "not-a-version"}, "invalid_arguments")
}

// doctor runs the built command, whose report is the only thing it may say.
func doctor(t *testing.T, config string, uris ...string) (string, int) {
	t.Helper()
	bin, err := filepath.Abs("../../dist/bucket-mcp")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, append([]string{"doctor", "--config", path}, uris...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, _ := cmd.Output()
	if stderr.Len() > 0 || cmd.ProcessState == nil {
		t.Errorf("doctor: %s", stderr.String())
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// reported checks one line of a report.
func reported(t *testing.T, report, start string, parts ...string) {
	t.Helper()
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, start) {
			for _, p := range parts {
				if !strings.Contains(line, p) {
					t.Errorf("%q is not in %q", p, line)
				}
			}
			return
		}
	}
	t.Errorf("no line starts with %q:\n%s", start, report)
}

// The customer managed key encrypts objects of two buckets, with a bucket key
// and without. Both principals may read all of them; one may not use the key,
// the other has the README's policy for the first bucket. Whether content can
// be read is what the aws command, as the same principal, finds.
func TestS3KMS(t *testing.T) {
	bucket, other := env(t, "S3_BUCKET"), env(t, "S3_OTHER_BUCKET")
	for _, c := range []struct {
		profile string
		opens   string // the bucket whose content this principal reads
	}{{env(t, "S3_PROFILE"), ""}, {env(t, "S3_KMS_PROFILE"), bucket}} {
		config := fmt.Sprintf("[aws]\nprofile = %q\n", c.profile)
		s := start(t, config)
		var uris []string
		failed := 0
		for _, b := range []string{bucket, other} {
			for _, key := range []string{"kms/object-key.txt", "kms/bucket-key.txt"} {
				uri := "s3://" + b + "/" + key
				uris = append(uris, uri)
				err := exec.Command("aws", "--profile", c.profile, "s3api", "get-object", "--bucket", b, "--key", key, filepath.Join(t.TempDir(), "object")).Run()
				if (err == nil) != (b == c.opens) {
					t.Fatalf("%s: the aws command's reading of %s: %v", c.profile, key, err)
				}
				if o := s.ok("stat_object", object{"uri": uri}); o["encryption"] != "sse-kms" {
					t.Errorf("%s: %v", key, o)
				}
				get := object{"uri": uri, "work_dir": t.TempDir()}
				if err == nil {
					if o := s.ok("read_object", object{"uri": uri}); o["text"] != "hello, 世界 🌏\n" {
						t.Errorf("%s: %v", key, o)
					}
					s.ok("download_object", get)
					continue
				}
				failed++
				for tool, args := range map[string]object{"read_object": {"uri": uri}, "download_object": get} {
					if d := s.refused(tool, args, "access_denied"); d["required_permission"] != "kms:Decrypt" {
						t.Errorf("%s %s: %v", tool, key, d)
					}
				}
			}
		}
		report, exit := doctor(t, config, uris...)
		if exit != 1 || strings.Count(report, "[FAIL]") != failed {
			t.Errorf("exit %d, want %d failures:\n%s", exit, failed, report)
		}
		for _, uri := range uris {
			reported(t, report, "[OK]   "+uri+" stat_object:", "sse-kms")
			if c.opens != "" && strings.HasPrefix(uri, "s3://"+c.opens+"/") {
				reported(t, report, "[OK]   "+uri+" read_object:")
			} else {
				reported(t, report, "[FAIL] "+uri+" read_object:", "kms:Decrypt", "access_denied, HTTP 403, AccessDenied")
			}
		}
	}
	// Several refusals in one call: the first is looked into, and names the key.
	for profile, want := range map[string]string{env(t, "S3_PROFILE"): "0 2", env(t, "S3_KMS_PROFILE"): "2 0"} {
		r := start(t, fmt.Sprintf("[aws]\nprofile = %q\n", profile)).ok("download_objects", object{"uri": "s3://" + bucket + "/kms/", "work_dir": t.TempDir()})
		if got := fmt.Sprint(r["stored"], r["failed"]); got != want || (want == "0 2") != (strings.Count(fmt.Sprint(r["failures"]), "required_permission:kms:Decrypt") == 1) {
			t.Errorf("%s: %v", profile, r)
		}
	}
	text := "s3://" + bucket + "/" + root + "text.txt"
	report, exit := doctor(t, fmt.Sprintf("[aws]\nprofile = %q\n", env(t, "S3_PROFILE")), text, "s3://"+bucket+"/"+root+"zero")
	if exit != 0 || strings.Contains(report, "[NOTE]") || strings.Contains(report, "[SKIP]") {
		t.Errorf("exit %d:\n%s", exit, report)
	}
	reported(t, report, "[OK]   "+text+" version argument:")
}

// A principal without the list permission can still read what it can name.
func TestGCSDoctor(t *testing.T) {
	uri := "gs://" + env(t, "GCS_BUCKET") + "/" + root
	report, exit := doctor(t, fmt.Sprintf("[gcp]\nimpersonate_service_account = %q\n", env(t, "GCS_GET_ACCOUNT")), uri+"text.txt", uri+"zero", uri+"none")
	if exit != 1 || strings.Count(report, "[FAIL]") != 1 {
		t.Errorf("exit %d:\n%s", exit, report)
	}
	reported(t, report, "[NOTE] gcs list_buckets:", "project")
	reported(t, report, "[NOTE] "+uri+"text.txt list_objects:", "storage.objects.list")
	reported(t, report, "[OK]   "+uri+"text.txt read_object:")
	reported(t, report, "[OK]   "+uri+"zero read_object:")
	reported(t, report, "[FAIL] "+uri+"none stat_object:", "not_found")
}

func TestGCS(t *testing.T) {
	bucket, account, project := env(t, "GCS_BUCKET"), env(t, "GCS_ACCOUNT"), env(t, "GCP_PROJECT")
	// The reference acts as the same principal.
	as := "--impersonate-service-account=" + account
	p := provider{
		scheme: "gs://", name: "gcs", bucket: bucket, current: keys,
		versions: func(t *testing.T) []version {
			var out []struct {
				Metadata struct {
					Name, Generation, Size string
				}
			}
			if err := json.Unmarshal(run(t, "gcloud", "storage", "ls", "--recursive", "--all-versions", "--json", "gs://"+bucket+"/"+root+"**", as), &out); err != nil {
				t.Fatal(err)
			}
			var vs []version
			for _, v := range out {
				size, err := strconv.ParseInt(v.Metadata.Size, 10, 64)
				if err != nil || v.Metadata.Generation == "" {
					t.Fatalf("gcloud told %+v", v)
				}
				vs = append(vs, version{v.Metadata.Name, v.Metadata.Generation, false, size})
			}
			return vs
		},
		fetch: func(t *testing.T, v version) []byte {
			// gcloud gives ?, # and * in a URL a meaning, so ask the API.
			token := strings.TrimSpace(string(run(t, "gcloud", "auth", "print-access-token", as)))
			cmd := exec.Command("curl", "-sSf", "-H", "@-", "-H", "Accept-Encoding: gzip",
				"https://storage.googleapis.com/storage/v1/b/"+bucket+"/o/"+escape(v.key)+"?alt=media&generation="+v.id)
			cmd.Stdin = strings.NewReader("Authorization: Bearer " + token + "\n")
			b, err := cmd.Output()
			if err != nil {
				t.Fatalf("curl: %v", err)
			}
			return b
		},
		many: func(t *testing.T) []listed {
			var out []struct {
				Metadata struct{ Name, Size, Md5Hash string }
			}
			if err := json.Unmarshal(run(t, "gcloud", "storage", "ls", "--recursive", "--json", "gs://"+bucket+"/many/**", as), &out); err != nil {
				t.Fatal(err)
			}
			var ls []listed
			for _, o := range out {
				size, err := strconv.ParseInt(o.Metadata.Size, 10, 64)
				sum, err2 := base64.StdEncoding.DecodeString(o.Metadata.Md5Hash)
				if err != nil || err2 != nil {
					t.Fatalf("gcloud told %+v", o)
				}
				ls = append(ls, listed{o.Metadata.Name, size, hex.EncodeToString(sum)})
			}
			return ls
		},
		write: func() ([]byte, error) {
			cmd := exec.Command("gcloud", "storage", "cp", "-", "gs://"+bucket+"/"+root+"refused", as)
			cmd.Stdin = strings.NewReader("x")
			return cmd.CombinedOutput()
		},
		refused: "storage.objects.create",
	}
	s := start(t, fmt.Sprintf("[gcp]\nproject = %q\nimpersonate_service_account = %q\n", project, account))
	check(t, s, p)

	// The account may read the bucket and nothing of the project.
	if d := s.refused("list_buckets", object{"provider": "gcs"}, "access_denied"); d["required_permission"] != "storage.buckets.list" {
		t.Errorf("%v", d)
	}
	// GCS reads its archive class as any other.
	if o := s.ok("read_object", object{"uri": "gs://" + bucket + "/" + root + "archived"}); o["text"] != "hello, 世界 🌏\n" {
		t.Errorf("%v", o)
	}
	s.refused("stat_object", object{"uri": "gs://" + bucket + "/" + root + "deleted.txt"}, "not_found")
}

// escape encodes every byte that is not a letter or a digit.
func escape(key string) string {
	var b strings.Builder
	for _, c := range []byte(key) {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// check is what both providers must do.
func check(t *testing.T, s *server, p provider) {
	at := func(key string) string { return p.scheme + p.bucket + "/" + key }

	// The current objects, whatever the page size.
	for _, max := range []int{1, 2, 3, 7, 1000} {
		var got []string
		for _, o := range s.walk("list_objects", at(root), "objects", max) {
			got = append(got, o["key"].(string))
		}
		if !slices.Equal(got, p.current) {
			t.Fatalf("max %d: got  %q\nwant %q", max, got, p.current)
		}
	}
	if r := s.ok("list_objects", object{"uri": at(root + "nothing/")}); r["returned"] != 0.0 || r["truncated"] != false {
		t.Errorf("an empty prefix: %v", r)
	}
	if r := s.ok("list_objects", object{"uri": at(root)}); fmt.Sprint(r["prefixes"]) != "[e2e/folder/ e2e/special/]" {
		t.Errorf("one level: %v", r["prefixes"])
	}

	// The versions: the same set as the provider's command, and the same order
	// whatever the page size.
	id := func(key, v string, marker bool) string { return fmt.Sprint(key, "|", v, "|", marker) }
	reference := p.versions(t)
	var want []string
	for _, v := range reference {
		want = append(want, id(v.key, v.id, v.marker))
	}
	slices.Sort(want)
	var order []string
	for _, max := range []int{1000, 1, 2, 3, 5} {
		var got []string
		latest := 0
		for _, v := range s.walk("list_object_versions", at(root), "versions", max) {
			got = append(got, id(v["key"].(string), v["version"].(string), v["delete_marker"] == true))
			if v["is_latest"] == true {
				latest++
			}
		}
		if order == nil {
			order = got
			sorted := slices.Sorted(slices.Values(got))
			if !slices.Equal(sorted, want) {
				t.Fatalf("got  %q\nwant %q", sorted, want)
			}
			t.Logf("%s: %d versions, %d of them current", p.name, len(got), latest)
		}
		if !slices.Equal(got, order) {
			t.Errorf("max %d: the versions come in another order:\n%q\n%q", max, got, order)
		}
	}

	// Every version's bytes.
	dir := t.TempDir()
	for i, v := range reference {
		if v.marker || (p.name == "s3" && v.key == root+"archived") {
			continue
		}
		args := object{"uri": at(v.key), "version": v.id}
		if o := s.ok("stat_object", args); o["size"] != float64(v.size) || o["version"] != v.id {
			t.Errorf("%s: %v, want %d bytes", v.key, o, v.size)
		}
		args["work_dir"], args["filename"] = dir, fmt.Sprint("object", i)
		r := s.ok("download_object", args)
		content := p.fetch(t, v)
		sum := sha256.Sum256(content)
		if r["sha256"] != hex.EncodeToString(sum[:]) || r["size"] != float64(len(content)) {
			t.Errorf("%s: %v differs from the %d bytes of the provider's command", v.key, r, len(content))
		}
		if f, err := os.Open(r["abs_path"].(string)); err != nil {
			t.Error(err)
		} else {
			h := sha256.New()
			_, _ = io.Copy(h, f)
			_ = f.Close()
			if hex.EncodeToString(h.Sum(nil)) != r["sha256"] {
				t.Errorf("%s: the file is not what the answer says", v.key)
			}
		}
	}

	// Text, across pages, and what is not text.
	var long strings.Builder
	for offset := 0.0; ; {
		r := s.ok("read_object", object{"uri": at(root + "long.txt"), "offset": offset, "max_bytes": 50001})
		long.WriteString(r["text"].(string))
		if r["truncated"] != true {
			break
		}
		offset = r["next_offset"].(float64)
	}
	if !strings.HasPrefix(long.String(), "line 1, 日本\n") || !strings.HasSuffix(long.String(), "line 10000, 日本\n") || strings.Count(long.String(), "\n") != 10000 {
		t.Errorf("the long text: %d bytes", long.Len())
	}
	for key, text := range map[string]string{
		"text.txt": "hello, 世界 🌏\n", "zero": "", "versions.txt": "three\n",
		"special/a b+c%25&?#é 日本.txt": "hello, 世界 🌏\n", "special//double.txt": "hello, 世界 🌏\n",
	} {
		if r := s.ok("read_object", object{"uri": at(root + key)}); r["text"] != text {
			t.Errorf("%s: %v", key, r)
		}
	}
	s.refused("read_object", object{"uri": at(root + "gz.txt")}, "compressed")
	s.refused("read_object", object{"uri": at(root + "binary")}, "not_text")
	s.refused("stat_object", object{"uri": at(root + "nothing")}, "not_found")

	checkMany(t, s, p)

	// The principal can only read.
	if out, err := p.write(); err == nil || !strings.Contains(string(out), p.refused) {
		t.Errorf("writing as the reader: %v\n%s", err, out)
	}
}

// checkMany goes through many/ with ranges of keys and with download_objects,
// against the list of the provider's command.
func checkMany(t *testing.T, s *server, p provider) {
	uri := p.scheme + p.bucket + "/many/"
	all := p.many(t)
	slices.SortFunc(all, func(a, b listed) int { return strings.Compare(a.key, b.key) })
	if len(all) < 1209 {
		t.Fatalf("%s: %d objects under many/", p.name, len(all))
	}
	within := func(after, before string) []listed {
		var in []listed
		for _, o := range all {
			if o.key > after && (before == "" || o.key < before) {
				in = append(in, o)
			}
		}
		return in
	}
	query := func(after, before string, more object) object {
		args := object{"uri": uri}
		if after != "" {
			args["key_after"] = after
		}
		if before != "" {
			args["key_before"] = before
		}
		for k, v := range more {
			args[k] = v
		}
		return args
	}

	// Keys that exist, beginnings of keys, and what lies outside.
	ends := []string{"", "many/", "many/E1TEST.2026-12-03", "many/E1TEST.2026-12-03-11.2.txt", "many/E1TEST.2026-12-10-23.4.txt",
		"many/a/same.txt", "many/special/", "many/special/a b+c%25&?#é 日本.txt", "many/zero", "many/~"}
	for _, after := range ends {
		for _, before := range ends {
			if after != "" && before != "" && after >= before {
				continue
			}
			var want, got []string
			for _, o := range within(after, before) {
				want = append(want, o.key)
			}
			for args := query(after, before, object{"delimiter": "", "max_entries": 700}); ; {
				r := s.ok("list_objects", args)
				for _, o := range r["objects"].([]any) {
					got = append(got, o.(object)["key"].(string))
				}
				if r["truncated"] != true {
					break
				}
				args["continuation_token"] = r["continuation_token"]
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %q to %q: %d keys, want %d", p.name, after, before, len(got), len(want))
			}
		}
	}

	// Everything once: whatever the size of a call, and one by one through the
	// keys a call has to be able to go on from.
	for _, c := range []struct {
		after, before string
		max           int
	}{{"", "", 10000}, {"", "", 500}, {"many/E1TEST.2026-12-10-23.2", "", 1}, {"many/E1TEST.2026-12-03", "many/E1TEST.2026-12-04", 10000}} {
		dir := t.TempDir()
		want := within(c.after, c.before)
		handled, folders, calls := 0, 0, 0
		began := time.Now()
		for args := query(c.after, c.before, object{"work_dir": dir, "max_objects": c.max}); ; {
			r := s.ok("download_objects", args)
			calls++
			folders += number(r["folder_markers"])
			files := 0
			if path, _ := r["index_abs_path"].(string); path != "" {
				for _, l := range lines(t, path) {
					for handled < len(want) && want[handled].size == 0 && strings.HasSuffix(want[handled].key, "/") {
						handled++ // counted, not stored
					}
					if handled == len(want) || l["key"] != want[handled].key || number(l["size"]) != int(want[handled].size) {
						t.Fatalf("%s: line %d is %v", p.name, handled, l)
					}
					o := want[handled]
					handled++
					refused := map[string]string{"many/big": "too_large", "many/archived": p.unreadable}[o.key]
					if refused != "" {
						if l["code"] != refused || l["file"] != nil {
							t.Errorf("%s: %v, want %s", p.name, l, refused)
						}
						continue
					}
					files++
					b, err := os.ReadFile(filepath.Join(r["abs_path"].(string), fmt.Sprint(l["file"])))
					sum, sha := md5.Sum(b), sha256.Sum256(b)
					if err != nil || hex.EncodeToString(sum[:]) != o.md5 || l["sha256"] != hex.EncodeToString(sha[:]) {
						t.Errorf("%s: %v holds other bytes, %v", p.name, l, err)
					}
				}
			}
			if files != number(r["stored"]) {
				t.Errorf("%s: %d files, stored %v", p.name, files, r["stored"])
			}
			if path, _ := r["abs_path"].(string); path != "" {
				if es, _ := os.ReadDir(path); len(es) != files {
					t.Errorf("%s: %d in the folder, %d in the index", p.name, len(es), files)
				}
			}
			if r["truncated"] != true {
				break
			}
			if r["stopped_by"] != "max_objects" {
				t.Fatalf("%s: stopped by %v: %v", p.name, r["stopped_by"], r["error"])
			}
			args["continuation_token"] = r["continuation_token"]
		}
		for handled < len(want) && want[handled].size == 0 && strings.HasSuffix(want[handled].key, "/") {
			handled++
		}
		wantFolders := 0
		for _, o := range want {
			if o.size == 0 && strings.HasSuffix(o.key, "/") {
				wantFolders++
			}
		}
		if handled != len(want) || folders != wantFolders {
			t.Errorf("%s: %d of %d handled, %d folders of %d", p.name, handled, len(want), folders, wantFolders)
		}
		t.Logf("%s: download_objects from %q, %d at a time: %d objects in %d calls, %v", p.name, c.after, c.max, len(want), calls, time.Since(began).Round(time.Millisecond))
	}
}

func number(v any) int { f, _ := v.(float64); return int(f) }

// lines reads an index.
func lines(t *testing.T, path string) []object {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []object
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		var o object
		if err := json.Unmarshal([]byte(l), &o); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	return out
}
