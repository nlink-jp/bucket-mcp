package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const runMarker = "BUCKET_MCP_TEST_RUN"

// The test binary is the server when runMarker is set, so that these tests
// see the real process: its streams, its environment and its home directory,
// which is always a temporary one.
func TestMain(m *testing.M) {
	if os.Getenv(runMarker) != "" {
		Execute()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type process struct {
	*exec.Cmd
	in     io.WriteCloser
	lines  chan string
	stderr bytes.Buffer
}

func command(t *testing.T, home string, env []string, args ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command(os.Args[0], args...)
	c.Env = append([]string{
		runMarker + "=1", "HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + home,
		"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
		"HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", // no way out
	}, env...)
	return c
}

func start(t *testing.T, home string, env ...string) *process {
	t.Helper()
	return startWith(t, home, env, "serve")
}

func startWith(t *testing.T, home string, env []string, args ...string) *process {
	t.Helper()
	p := &process{Cmd: command(t, home, env, args...), lines: make(chan string, 16)}
	p.Stderr = &p.stderr
	var err error
	if p.in, err = p.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := p.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Process.Kill() })
	go func() {
		defer close(p.lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 32<<20)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
	}()
	p.send(t, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	p.answer(t)
	p.send(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return p
}

func (p *process) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(p.in, line+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (p *process) answer(t *testing.T) string {
	t.Helper()
	select {
	case line, ok := <-p.lines:
		if !ok || !json.Valid([]byte(line)) {
			t.Fatalf("answer %q; stderr %s", line, p.stderr.String())
		}
		return line
	case <-time.After(20 * time.Second):
		t.Fatal("no answer")
		return ""
	}
}

func (p *process) call(t *testing.T, id int, tool, args string) string {
	t.Helper()
	p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, args))
	return p.answer(t)
}

// end closes stdin and returns what the process wrote to stderr.
func (p *process) end(t *testing.T) string {
	t.Helper()
	_ = p.in.Close()
	for range p.lines { // until stdout closes, as Wait requires
	}
	if err := p.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
	return p.stderr.String()
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func configPath(home string) string {
	return filepath.Join(home, ".config", "bucket-mcp", "config.toml")
}

// Startup failures must reach the operator although os.Stderr was replaced.
func TestStartupFailuresAreShown(t *testing.T) {
	home := t.TempDir()
	run := func(args ...string) (string, error) {
		c := command(t, home, nil, args...)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	out, err := run("serve")
	if err == nil || !strings.Contains(out, configPath(home)) || !strings.Contains(out, "[aws]") {
		t.Errorf("without a config: %v, %q", err, out)
	}
	write(t, configPath(home), "[aws]\nprofile = \"MARK\"\nsecret = \"MARK\"\n")
	out, err = run("serve")
	if err == nil || strings.Contains(out, "MARK") || !strings.Contains(out, "secret") {
		t.Errorf("with an unknown key: %v, %q", err, out)
	}
	// A named file that is missing must not fall back to the default one.
	write(t, configPath(home), "[aws]\nprofile = \"p\"\n")
	out, err = run("serve", "--config", filepath.Join(home, "no.toml"))
	if err == nil || !strings.Contains(out, "no.toml") {
		t.Errorf("with a missing --config: %v, %q", err, out)
	}
	if out, err = run("--version"); err != nil || strings.TrimSpace(out) != Version {
		t.Errorf("--version: %v, %q", err, out)
	}
}

// The ways a registration writes --config, which no shell takes apart.
func TestConfigWrittenInARegistration(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, "other.toml"), "[aws]\nprofile = \"p\"\n")
	for _, args := range [][]string{{"--config", "~/other.toml"}, {"--config=~/other.toml"}} {
		p := startWith(t, home, nil, append([]string{"serve"}, args...)...)
		if got := p.call(t, 1, "get_usage", "{}"); !strings.Contains(got, `"id":1`) {
			t.Errorf("%q: %s", args, got)
		}
		if log := p.end(t); log != "" {
			t.Errorf("%q: the log says %q", args, log)
		}
	}
	const hint = "separate elements of args"
	for _, sub := range []string{"serve", "doctor"} {
		out, err := command(t, home, nil, sub, "--config ~/other.toml").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "unknown flag: --config ~/other.toml") || !strings.Contains(string(out), hint) {
			t.Errorf("%s with the flag and its value in one argument: %v, %q", sub, err, out)
		}
		out, err = command(t, home, nil, sub, "--confg", "~/other.toml").CombinedOutput()
		if err == nil || strings.TrimSpace(string(out)) != "Error: unknown flag: --confg" {
			t.Errorf("%s with a misspelt flag: %v, %q", sub, err, out)
		}
	}
}

// The whole server over a real pipe: a credential_process that reads stdin to
// its end and talks on stderr takes none of the MCP requests and adds nothing
// to the log; and no bucket, key, content or credential reaches the log.
func TestServe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the credential_process line is for a Unix shell")
	}
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && strings.Count(r.URL.Path, "/") == 1:
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
		case !strings.Contains(r.Header.Get("Authorization"), "Credential=PROCESSKEY/"):
			w.WriteHeader(403)
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "11")
			w.Header().Set("Etag", `"e"`)
		case r.Header.Get("Range") != "":
			w.Header().Set("Content-Range", "bytes 0-10/11")
			w.WriteHeader(206)
			_, _ = io.WriteString(w, "MARK secret")
		default:
			_, _ = io.WriteString(w, `<ListBucketResult><Name>markbucket</Name><Contents><Key>MARKkey</Key><Size>11</Size></Contents></ListBucketResult>`)
		}
	}))
	defer s3.Close()
	home := t.TempDir()
	helper := filepath.Join(home, "helper.sh")
	write(t, helper, "#!/bin/sh\ncat >/dev/null\necho MARK-helper >&2\necho '{\"Version\":1,\"AccessKeyId\":\"PROCESSKEY\",\"SecretAccessKey\":\"MARK-secret\"}'\n")
	write(t, filepath.Join(home, ".aws", "config"), fmt.Sprintf("[profile p]\ncredential_process = /bin/sh %s\nendpoint_url = %s\n", helper, s3.URL))
	write(t, configPath(home), "[aws]\nprofile = \"p\"\n[gcp]\nproject = \"MARK-project\"\n")

	p := start(t, home, "AWS_ACCESS_KEY_ID=MARK-env", "AWS_PROFILE=MARK-other", "GOOGLE_APPLICATION_CREDENTIALS=/MARK.json")
	for i, c := range []struct{ tool, args, want string }{
		{"list_objects", `{"uri":"s3://markbucket/"}`, "MARKkey"},
		{"stat_object", `{"uri":"s3://markbucket/MARKkey"}`, `\"size\":11`},
		{"read_object", `{"uri":"s3://markbucket/MARKkey"}`, "MARK secret"},
		{"list_buckets", `{"provider":"gcs"}`, "no_credentials"},
		{"stat_object", `{"uri":"s3://markbucket/MARK` + "\\u0000" + `"}`, "invalid_arguments"},
		{"get_usage", `{}`, "s3, gcs"},
	} {
		if got := p.call(t, i+1, c.tool, c.args); !strings.Contains(got, c.want) || !strings.Contains(got, fmt.Sprintf(`"id":%d`, i+1)) {
			t.Errorf("%s: %s", c.tool, got)
		}
	}
	log := p.end(t)
	if strings.Contains(log, "MARK") || strings.Contains(log, "markbucket") {
		t.Errorf("the log holds what it must not: %s", log)
	}
	if strings.Count(log, "level=WARN") != 2 || strings.Count(log, "\n") != 2 {
		t.Errorf("want one warning for AWS_ and one for GOOGLE_APPLICATION_CREDENTIALS: %s", log)
	}
}

// What a failing sign-in says reaches neither the answer nor the log.
func TestAFailingSourceIsNotQuoted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the credential_process line is for a Unix shell")
	}
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"MARK"}`)
	}))
	defer issuer.Close()
	home := t.TempDir()
	helper := filepath.Join(home, "helper.sh")
	write(t, helper, "echo MARK\necho MARK >&2\nexit 1\n")
	write(t, filepath.Join(home, ".aws", "config"), fmt.Sprintf("[profile p]\ncredential_process = /bin/sh %s\nendpoint_url = %s\n", helper, issuer.URL))
	write(t, filepath.Join(home, ".config", "gcloud", "application_default_credentials.json"),
		fmt.Sprintf(`{"type":"authorized_user","client_id":"MARK","client_secret":"MARK","refresh_token":"MARK","token_uri":%q}`, issuer.URL))
	write(t, configPath(home), "[aws]\nprofile = \"p\"\n[gcp]\nproject = \"project\"\n")
	p := start(t, home)
	for i, c := range []struct{ provider, reason string }{{"s3", "credential_source_failed"}, {"gcs", "expired"}} {
		if got := p.call(t, i+1, "list_buckets", fmt.Sprintf(`{"provider":%q}`, c.provider)); !strings.Contains(got, c.reason) || strings.Contains(got, "MARK") {
			t.Errorf("%s: %s", c.provider, got)
		}
	}
	if log := p.end(t); log != "" {
		t.Errorf("the log says %q", log)
	}
}

// No download reaches the config in use, one beside it in a directory a
// download can land in, or the default config directory.
func TestNoDownloadReachesTheConfigs(t *testing.T) {
	home := t.TempDir()
	write(t, configPath(home), "[aws]\nprofile = \"p\"\n")
	dir := filepath.Join(home, "elsewhere", "bucket-mcp")
	write(t, filepath.Join(dir, "dev.toml"), "[aws]\nprofile = \"p\"\n")
	write(t, filepath.Join(dir, "prod.toml"), "mine")
	linked := filepath.Join(home, "linked", "bucket-mcp")
	write(t, filepath.Join(linked, "real.toml"), "[aws]\nprofile = \"p\"\n")
	write(t, filepath.Join(linked, "prod.toml"), "mine")
	link := filepath.Join(home, "link.toml")
	if err := os.Symlink(filepath.Join(linked, "real.toml"), link); err != nil {
		t.Skip("links cannot be made here")
	}
	plain := filepath.Join(home, "project")
	write(t, filepath.Join(plain, "bucket.toml"), "[aws]\nprofile = \"p\"\n")
	get := func(config, workDir, name string) string {
		p := startWith(t, home, nil, "serve", "--config", config)
		defer p.end(t)
		return p.call(t, 1, "download_object", fmt.Sprintf(`{"uri":"s3://bkt/%s","work_dir":%q,"overwrite":true}`, name, workDir))
	}
	for _, c := range []struct{ config, workDir, name string }{
		{filepath.Join(dir, "dev.toml"), filepath.Dir(dir), "dev.toml"},
		{filepath.Join(dir, "dev.toml"), filepath.Dir(dir), "prod.toml"},
		{filepath.Join(dir, "dev.toml"), filepath.Join(home, ".config"), "config.toml"},
		{"~/elsewhere/bucket-mcp/dev.toml", filepath.Dir(dir), "dev.toml"},
		{"~/elsewhere/bucket-mcp/dev.toml", filepath.Dir(dir), "prod.toml"},
		{link, filepath.Dir(linked), "real.toml"},
		{link, filepath.Dir(linked), "prod.toml"},
	} {
		if got := get(c.config, c.workDir, c.name); !strings.Contains(got, "work_dir_denied") {
			t.Errorf("%+v: %s", c, got)
		}
	}
	// A config elsewhere does not close the work directories around it: this
	// one is stopped later, for want of a profile.
	if got := get(filepath.Join(plain, "bucket.toml"), plain, "bucket.toml"); !strings.Contains(got, "profile_invalid") {
		t.Errorf("beside a config: %s", got)
	}
}
