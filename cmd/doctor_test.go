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
	"slices"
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

// asked returns the keys that came since the last time.
func (f *fakeS3) asked() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	was := f.keys
	f.keys = map[string]int{}
	return was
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
	if asked := s3.asked(); len(asked) != 1 || asked["PROFILEKEY"] == 0 {
		t.Errorf("S3 was asked with %v", asked)
	}

	// An address that cannot be read ends the run before anything is sent.
	out, errs, exit = doctorRun(t, home, nil, "s3://bkt/a.txt", "https://bkt/a.txt")
	if out != "" || exit != 1 || !strings.Contains(errs, `"https://bkt/a.txt": uri must start with`) || len(s3.asked()) != 0 {
		t.Errorf("a bad address: exit %d, %q, %q", exit, out, errs)
	}
}

// The config's region and service account are used. Without the account the
// server would read as the user, who may read more; doctor would not notice,
// because it makes its providers the same way.
func TestTheConfigsPrincipalIsUsed(t *testing.T) {
	home := t.TempDir()
	adc := filepath.Join(home, ".config", "gcloud")
	if runtime.GOOS == "windows" {
		adc = filepath.Join(home, "gcloud") // below APPDATA
	}
	var mu sync.Mutex
	var scopes, hosts []string
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		scopes = append(scopes, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `<ListAllMyBucketsResult></ListAllMyBucketsResult>`)
	}))
	defer s3.Close()
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"MARK-token","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer issuer.Close()
	// Google's own addresses can only be reached through this proxy, which
	// notes the host and refuses.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	write(t, filepath.Join(home, ".aws", "config"), "[profile p]\nregion = us-west-2\nendpoint_url = "+s3.URL+"\n")
	write(t, filepath.Join(home, ".aws", "credentials"), "[p]\naws_access_key_id = KEY\naws_secret_access_key = x\n")
	write(t, filepath.Join(adc, "application_default_credentials.json"),
		fmt.Sprintf(`{"type":"authorized_user","client_id":"id","client_secret":"s","refresh_token":"r","token_uri":%q}`, issuer.URL))
	for account, want := range map[string]string{"": "storage.googleapis.com:443", "MARK@example.iam.gserviceaccount.com": "iamcredentials.googleapis.com:443"} {
		config := "[aws]\nprofile = \"p\"\nregion = \"eu-north-1\"\n[gcp]\nproject = \"MARK-project\"\n"
		if account != "" {
			config += fmt.Sprintf("impersonate_service_account = %q\n", account)
		}
		write(t, configPath(home), config)
		mu.Lock()
		scopes, hosts = nil, nil
		mu.Unlock()
		out, errs, _ := doctorRun(t, home, []string{"HTTPS_PROXY=" + proxy.URL})
		mu.Lock()
		scopes, hosts := slices.Clone(scopes), slices.Clone(hosts)
		mu.Unlock()
		if strings.Contains(out+errs, "MARK") {
			t.Errorf("%q: the report holds what it must not: %s%s", account, out, errs)
		}
		if slices.Sort(hosts); !slices.Equal(slices.Compact(hosts), []string{want}) {
			t.Errorf("%q: asked %v, want only %s\n%s", account, hosts, want, out)
		}
		if len(scopes) != 1 || !strings.Contains(scopes[0], "/eu-north-1/s3/") {
			t.Errorf("S3 was asked with %v", scopes)
		}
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
	// A named file that is missing, or an empty name, does not fall back to the
	// default one.
	write(t, configPath(home), "[aws]\nprofile = \"p\"\n")
	for _, named := range []string{filepath.Join(home, "no.toml"), ""} {
		if out, _, exit = doctorRun(t, home, nil, "--config", named); exit != 1 || !strings.Contains(out, named) || strings.Contains(out, "[OK]") {
			t.Errorf("with --config %q: exit %d, %q", named, exit, out)
		}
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
