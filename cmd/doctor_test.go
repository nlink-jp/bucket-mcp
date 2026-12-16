package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// doctorRun runs the real command and returns its two streams and exit code.
func doctorRun(t *testing.T, home string, env []string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	c := command(t, home, env, append([]string{"doctor"}, args...)...)
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	err := c.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return out.String(), errs.String(), c.ProcessState.ExitCode()
}

// fakeS3 answers only the key id good, and records which ones came.
type fakeS3 struct {
	*httptest.Server
	mu   sync.Mutex
	keys map[string]int
}

func newFakeS3(t *testing.T, good string) *fakeS3 {
	f := &fakeS3{keys: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && strings.Count(r.URL.Path, "/") == 1 {
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
			return
		}
		_, rest, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		id, _, _ := strings.Cut(rest, "/")
		f.mu.Lock()
		f.keys[id]++
		f.mu.Unlock()
		q := r.URL.Query()
		switch {
		case id != good:
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `<Error><Code>InvalidAccessKeyId</Code><Message>MARK</Message></Error>`)
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "11")
			w.Header().Set("Etag", `"MARK-etag"`)
			w.Header().Set("X-Amz-Meta-Note", "MARK")
			w.Header().Set("X-Amz-Server-Side-Encryption", "AES256")
		case r.Header.Get("Range") == "bytes=0-0":
			w.Header().Set("Content-Range", "bytes 0-0/11")
			w.WriteHeader(206)
			_, _ = io.WriteString(w, "M")
		case q.Has("versions"):
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>MARK is not authorized</Message></Error>`)
		case q.Has("list-type"):
			_, _ = io.WriteString(w, `<ListBucketResult><Name>bkt</Name><Contents><Key>a.txt</Key><Size>11</Size></Contents></ListBucketResult>`)
		default:
			_, _ = io.WriteString(w, `<ListAllMyBucketsResult><Buckets><Bucket><Name>MARK-bucket</Name></Bucket></Buckets></ListAllMyBucketsResult>`)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// doctor uses the principal serve uses, whatever the environment names, and
// shows nothing but the addresses and the config's path.
func TestDoctor(t *testing.T) {
	s3 := newFakeS3(t, "PROFILEKEY")
	home := t.TempDir()
	write(t, filepath.Join(home, ".aws", "config"), "[profile MARK-profile]\nendpoint_url = "+s3.URL+"\n")
	write(t, filepath.Join(home, ".aws", "credentials"), "[MARK-profile]\naws_access_key_id = PROFILEKEY\naws_secret_access_key = MARK-secret\n")
	write(t, configPath(home), "[aws]\nprofile = \"MARK-profile\"\n")
	env := []string{"AWS_ACCESS_KEY_ID=ENVKEY", "AWS_SECRET_ACCESS_KEY=MARK", "AWS_PROFILE=MARK-other", "GOOGLE_APPLICATION_CREDENTIALS=/MARK.json"}

	out, errs, exit := doctorRun(t, home, env, "s3://bkt/a.txt")
	want := `[OK]   config: ` + configPath(home) + `
[NOTE] environment: AWS_ environment variables are ignored; the config's profile decides the principal
[NOTE] environment: GOOGLE_APPLICATION_CREDENTIALS is ignored; only gcloud's Application Default Credentials file is used
[OK]   s3 credentials: obtained
[OK]   s3 list_buckets: the list works
[OK]   s3://bkt/a.txt list_objects: the object is listed
[OK]   s3://bkt/a.txt stat_object: 11 bytes, sse-s3
[OK]   s3://bkt/a.txt read_object: the content can be read
[NOTE] s3://bkt/a.txt list_object_versions: refused; needs s3:ListBucketVersions. Only list_object_versions is affected
doctor: no check failed
`
	if out != want || errs != "" || exit != 0 {
		t.Errorf("exit %d, stderr %q\n%s\nwant\n%s", exit, errs, out, want)
	}
	if len(s3.keys) != 1 || s3.keys["PROFILEKEY"] == 0 {
		t.Errorf("S3 was asked with %v", s3.keys)
	}

	// An address that cannot be read ends the run before anything is sent.
	clear(s3.keys)
	out, errs, exit = doctorRun(t, home, nil, "s3://bkt/a.txt", "https://bkt/a.txt")
	if out != "" || exit != 1 || !strings.Contains(errs, `"https://bkt/a.txt": uri must start with`) || len(s3.keys) != 0 {
		t.Errorf("a bad address: exit %d, %q, %q, asked with %v", exit, out, errs, s3.keys)
	}
}

// A config that cannot be used is the report's only failure, in serve's words.
func TestDoctorWithoutAConfig(t *testing.T) {
	home := t.TempDir()
	out, errs, exit := doctorRun(t, home, nil)
	if exit != 1 || errs != "" || !strings.HasPrefix(out, "[FAIL] config: ") || !strings.Contains(out, configPath(home)) || !strings.HasSuffix(out, "\ndoctor: 1 check failed\n") {
		t.Errorf("without a config: exit %d, %q, %q", exit, out, errs)
	}
	serve, _ := command(t, home, nil, "serve").CombinedOutput()
	said := strings.TrimPrefix(strings.TrimSpace(string(serve)), "Error: ")
	if !strings.Contains(out, said) {
		t.Errorf("serve says %q, doctor %q", said, out)
	}
	write(t, configPath(home), "[aws]\nprofile = \"MARK\"\nsecret = \"MARK\"\n")
	if out, _, exit = doctorRun(t, home, nil); exit != 1 || strings.Contains(out, "MARK") {
		t.Errorf("with an unknown key: exit %d, %q", exit, out)
	}
	// A named file that is missing does not fall back to the default one.
	write(t, configPath(home), "[aws]\nprofile = \"p\"\n")
	if out, _, exit = doctorRun(t, home, nil, "--config", filepath.Join(home, "no.toml")); exit != 1 || !strings.Contains(out, "no.toml") || strings.Contains(out, "[OK]") {
		t.Errorf("with a missing --config: exit %d, %q", exit, out)
	}
}

// What failing sign-ins say is not shown, and S3's failure leaves GCS checked.
func TestDoctorDoesNotQuoteAFailingSource(t *testing.T) {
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
	write(t, filepath.Join(home, ".aws", "config"), fmt.Sprintf("[profile MARK]\ncredential_process = /bin/sh %s\n", helper))
	write(t, filepath.Join(home, ".config", "gcloud", "application_default_credentials.json"),
		fmt.Sprintf(`{"type":"authorized_user","client_id":"MARK","client_secret":"MARK","refresh_token":"MARK","token_uri":%q}`, issuer.URL))
	write(t, configPath(home), "[aws]\nprofile = \"MARK\"\n[gcp]\nproject = \"MARK-project\"\n")
	out, errs, exit := doctorRun(t, home, nil, "s3://bkt/a.txt", "gs://bkt/a.txt")
	if exit != 1 || strings.Contains(out+errs, "MARK") {
		t.Errorf("exit %d, %q, %q", exit, out, errs)
	}
	for _, want := range []string{"[FAIL] s3 credentials: ", "[SKIP] s3: ", "[FAIL] gcs credentials: ", "gcloud auth application-default login", "[SKIP] gcs: ", "doctor: 2 checks failed\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in\n%s", want, out)
		}
	}
}
