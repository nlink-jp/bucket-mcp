package s3store

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/childtest"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// cloud plays S3, SSO and STS at once. A profile's endpoint_url covers only S3;
// services gives the other two.
type cloud struct {
	*httptest.Server
	mu    sync.Mutex
	login answer // what SSO and STS say
	asked int    // how often
	keys  []string
}

func newCloud(t *testing.T) *cloud {
	c := &cloud{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch {
		case r.URL.Path == "/federation/credentials" || (r.Method == http.MethodPost && r.URL.Path == "/"):
			c.asked++
			for k, v := range c.login.header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.login.status)
			_, _ = io.WriteString(w, c.login.body)
		case r.Method == http.MethodHead:
			w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
		default:
			_, rest, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
			key, _, _ := strings.Cut(rest, "/")
			c.keys = append(c.keys, key)
			_, _ = io.WriteString(w, `<ListBucketResult><Name>bkt</Name></ListBucketResult>`)
		}
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *cloud) services() string {
	return fmt.Sprintf("[services fakes]\nsso =\n  endpoint_url = %[1]s\nsts =\n  endpoint_url = %[1]s\n", c.URL)
}

func writeConfig(t *testing.T, home, body string) {
	t.Helper()
	dir := filepath.Join(home, ".aws")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func listWith(s *Store) error {
	_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	return err
}

// judged is an error's code, reason and stage; it fails the test when the
// error carries the marker planted in the source.
func judged(t *testing.T, err error) string {
	t.Helper()
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return fmt.Sprintf("%v", err)
	}
	if strings.Contains(fmt.Sprintf("%+v", *te), "MARK") {
		t.Errorf("the source's text is passed on: %+v", *te)
	}
	out := te.Code
	for _, k := range []string{"reason", "stage"} {
		if v, ok := te.Details[k]; ok {
			out += fmt.Sprint(" ", v)
		}
	}
	if te.Retryable {
		out += " retryable"
	}
	return out
}

// The principal and the destination are the config's profile's, whatever the
// environment names.
func TestThePrincipalIsTheProfiles(t *testing.T) {
	home := childtest.Home(t, "AWS_ACCESS_KEY_ID=ENVKEY", "AWS_SECRET_ACCESS_KEY=x", "AWS_PROFILE=other", "AWS_ENDPOINT_URL=http://127.0.0.1:1", "AWS_CONFIG_FILE=/nonexistent")
	if home == "" {
		return
	}
	if !ClearEnv() {
		t.Fatal("no variable was found")
	}
	if ClearEnv() || os.Getenv("AWS_ACCESS_KEY_ID") != "" {
		t.Fatal("variables are left")
	}
	c := newCloud(t)
	writeConfig(t, home, fmt.Sprintf(`
[default]
aws_access_key_id = DEFAULTKEY
aws_secret_access_key = x
endpoint_url = %[1]s
[profile mine]
aws_access_key_id = MYKEY
aws_secret_access_key = x
endpoint_url = %[1]s
`, c.URL))
	if err := listWith(New("mine", "")); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(c.keys) != "[MYKEY]" {
		t.Errorf("signed with %v", c.keys)
	}
}

// Every kind of failure, and recovery in the same process once the operator
// has put it right.
func TestCredentialFailures(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("the credential_process lines are for a Unix shell")
	}
	c := newCloud(t)
	good := fmt.Sprintf("[profile p]\naws_access_key_id = GOOD\naws_secret_access_key = x\nendpoint_url = %s\n", c.URL)
	sso := fmt.Sprintf("[profile p]\nsso_start_url = https://example.invalid/start\nsso_region = us-east-1\nsso_account_id = 1\nsso_role_name = r\nendpoint_url = %s\nservices = fakes\n%s", c.URL, c.services())
	role := fmt.Sprintf("[profile p]\nrole_arn = arn:aws:iam::1:role/r\nsource_profile = base\nendpoint_url = %s\nservices = fakes\n[profile base]\naws_access_key_id = BASE\naws_secret_access_key = x\n%s", c.URL, c.services())
	process := func(cmd string) string {
		return fmt.Sprintf("[profile p]\ncredential_process = %s\nendpoint_url = %s\n", cmd, c.URL)
	}
	tokenFile := func(expires string) {
		dir := filepath.Join(home, ".aws", "sso", "cache")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		sum := sha1.Sum([]byte("https://example.invalid/start"))
		body := fmt.Sprintf(`{"accessToken":"MARK","expiresAt":%q,"refreshToken":"MARK","clientId":"MARK","clientSecret":"MARK"}`, expires)
		if err := os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	ssoError := func(status int, code string) answer {
		return answer{status, map[string]string{"X-Amzn-Errortype": code, "Content-Type": "application/json"}, `{"message":"MARK"}`}
	}
	stsError := func(status int, code string) answer {
		return answer{status, nil, fmt.Sprintf(`<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code><Message>MARK</Message></Error><RequestId>R</RequestId></ErrorResponse>`, code)}
	}
	const upstream = "upstream_error credentials retryable"
	const nowhere = "http://127.0.0.1:1"
	closed := func(config string) string {
		return strings.ReplaceAll(config, c.services(), strings.ReplaceAll(c.services(), c.URL, nowhere))
	}
	// A session whose token is renewed when it has expired.
	session := fmt.Sprintf("[profile p]\nsso_session = https://example.invalid/start\nsso_account_id = 1\nsso_role_name = r\nendpoint_url = %s\nservices = fakes\n[sso-session https://example.invalid/start]\nsso_start_url = https://example.invalid/start\nsso_region = us-east-1\n[services fakes]\nsso_oidc =\n  endpoint_url = %s\n", c.URL, nowhere)
	for _, k := range []struct {
		name, config string
		token        string
		login        answer
		want         string
	}{
		{"no profile", "[profile other]\n", "", answer{}, "auth_error profile_invalid"},
		{"a role whose source is missing", "[profile p]\nrole_arn = arn:aws:iam::1:role/r\nsource_profile = MARK\n", "", answer{}, "auth_error profile_invalid"},
		{"a missing ca_bundle", good + "ca_bundle = /nonexistent/MARK\n", "", answer{}, "auth_error profile_invalid"},
		{"a profile without credentials", "[profile p]\nregion = us-east-1\nendpoint_url = " + c.URL + "\n", "", answer{}, "auth_error no_credentials"},
		{"sso, never signed in", sso, "", answer{}, "auth_error expired"},
		{"sso, expired", sso, "2020-01-01T00:00:00Z", answer{}, "auth_error expired"},
		{"sso, signed out elsewhere", sso, future, ssoError(401, "UnauthorizedException"), "auth_error expired"},
		{"sso, role not assigned", sso, future, ssoError(403, "ForbiddenException"), "auth_error rejected"},
		{"sso, failing", sso, future, ssoError(500, "InternalError"), upstream},
		{"sso, throttled", sso, future, ssoError(429, "TooManyRequestsException"), upstream},
		{"sso, unreachable", closed(sso), future, answer{}, upstream},
		{"sso, renewing the token while unreachable", session, "2020-01-01T00:00:00Z", answer{}, upstream},
		{"role, unreachable", closed(role), "", answer{}, upstream},
		{"aws login, never signed in", "[profile p]\nlogin_session = arn:aws:sts::1:assumed-role/MARK/MARK\nregion = us-east-1\nendpoint_url = " + c.URL + "\n", "", answer{}, "auth_error expired"},
		{"role refused", role, "", stsError(403, "AccessDenied"), "auth_error rejected"},
		{"role, expired source", role, "", stsError(403, "ExpiredToken"), "auth_error expired"},
		{"role, throttled with 400", role, "", stsError(400, "Throttling"), upstream},
		{"role, failing", role, "", stsError(503, "ServiceUnavailable"), upstream},
		{"process fails", process(`/bin/sh -c "echo MARK; echo MARK >&2; exit 3"`), "", answer{}, "auth_error credential_source_failed"},
		{"process prints something else", process(`/bin/echo MARK`), "", answer{}, "auth_error credential_source_failed"},
	} {
		writeConfig(t, home, k.config)
		if k.token != "" {
			tokenFile(k.token)
		}
		c.login, c.asked, c.keys = k.login, 0, nil
		s := New("p", "")
		if got := judged(t, listWith(s)); got != k.want {
			t.Errorf("%s: %s, want %s", k.name, got, k.want)
		}
		if (k.login.status != 0) != (c.asked > 0) || c.asked > 3 {
			t.Errorf("%s: SSO or STS was asked %d times", k.name, c.asked)
		}
		if k.want == upstream {
			continue
		}
		writeConfig(t, home, good)
		if err := listWith(s); err != nil || fmt.Sprint(c.keys) != "[GOOD]" {
			t.Errorf("%s, then put right: %v, signed with %v", k.name, err, c.keys)
		}
	}
}

// A grandchild that keeps the output open defeats the SDK's own limit. Ours
// ends the call, and the next one starts afresh instead of waiting too.
func TestAHangingSourceIsCutOff(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("the credential_process line is for a Unix shell")
	}
	c := newCloud(t)
	writeConfig(t, home, fmt.Sprintf("[profile p]\ncredential_process = /bin/sh -c \"sleep 5 & exit 0\"\nendpoint_url = %s\n", c.URL))
	s := New("p", "")
	se, err := s.session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	se.cfg.Credentials.(*marked).limit = 300 * time.Millisecond
	start := time.Now()
	if got := judged(t, listWith(s)); got != "upstream_error credentials retryable" {
		t.Error(got)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v: the call was retried or waited for the source", d)
	}
	writeConfig(t, home, fmt.Sprintf("[profile p]\naws_access_key_id = GOOD\naws_secret_access_key = x\nendpoint_url = %s\n", c.URL))
	if err := listWith(s); err != nil || fmt.Sprint(c.keys) != "[GOOD]" {
		t.Errorf("after the cut-off: %v, signed with %v", err, c.keys)
	}
	if code(err) == toolerr.CodeInternalError {
		t.Error(err)
	}
}

func TestTheLoadedConfig(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	writeConfig(t, home, "[profile with]\nregion = eu-west-1\n[profile without]\noutput = json\n")
	for _, c := range []struct{ profile, region, want string }{
		{"with", "ap-northeast-1", "ap-northeast-1"}, {"with", "", "eu-west-1"}, {"without", "", "us-east-1"},
	} {
		cfg, err := loader(c.profile, c.region)(ctx)
		if err != nil || cfg.Region != c.want {
			t.Errorf("%+v: %q, %v", c, cfg.Region, err)
			continue
		}
		hc := cfg.HTTPClient.(*awshttp.BuildableClient)
		if d, h := hc.GetDialer().Timeout, hc.GetTransport().ResponseHeaderTimeout; d != 10*time.Second || h != 30*time.Second {
			t.Errorf("connecting may take %v, and the header %v", d, h)
		}
	}
}

// A file that cannot be written is not a connection that failed, although the
// system's error number has the methods of a net.Error.
func TestAFileErrorIsNotTransport(t *testing.T) {
	dir := t.TempDir()
	_, open := os.Open(filepath.Join(dir, "none"))
	for _, err := range []error{open, os.Rename(filepath.Join(dir, "none"), filepath.Join(dir, "b"))} {
		if err == nil || isTransport(fmt.Errorf("wrapped: %w", err)) {
			t.Errorf("%T: %v", err, err)
		}
	}
}

// A machine without the aws command has neither a config file nor a sign-in:
// the key in the credentials file is enough.
func TestAnAccessKeyNeedsNoCLI(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	t.Setenv("PATH", "")
	dir := filepath.Join(home, ".aws")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials"), []byte("[only-a-key]\naws_access_key_id = ONLYKEY\naws_secret_access_key = x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loader("only-a-key", "")(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if creds, err := cfg.Credentials.Retrieve(ctx); err != nil || creds.AccessKeyID != "ONLYKEY" || creds.CanExpire {
		t.Errorf("%q, expires %v, %v", creds.AccessKeyID, creds.CanExpire, err)
	}
}

// Credentials signs in as a call would, maps the failure the same way, and
// asks S3 nothing.
func TestCredentialsAlone(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	c := newCloud(t)
	if got := judged(t, New("p", "").Credentials(ctx)); got != "auth_error profile_invalid" {
		t.Errorf("without the profile: %s", got)
	}
	writeConfig(t, home, "[profile p]\nregion = us-east-1\nendpoint_url = "+c.URL+"\n")
	if got := judged(t, New("p", "").Credentials(ctx)); got != judged(t, listWith(New("p", ""))) || !strings.HasPrefix(got, "auth_error") {
		t.Errorf("a profile with nothing to sign in with: %s", got)
	}
	writeConfig(t, home, "[profile p]\nregion = us-east-1\naws_access_key_id = KEY\naws_secret_access_key = x\nendpoint_url = "+c.URL+"\n")
	s := New("p", "")
	if err := s.Credentials(ctx); err != nil || len(c.keys) != 0 {
		t.Errorf("with a key: %v, S3 was asked with %v", err, c.keys)
	}
	if err := listWith(s); err != nil {
		t.Errorf("the call after it: %v", err)
	}
}

// slowSource is credentials that take as long as a test says.
type slowSource struct {
	mu   sync.Mutex
	n    int
	take func(n int) time.Duration
	// lasts is how long what it gives is good for; 0 for ever.
	lasts time.Duration
	// fails is how many fail, from the first.
	fails int
}

func (s *slowSource) Retrieve(context.Context) (aws.Credentials, error) {
	s.mu.Lock()
	s.n++
	n := s.n
	d := s.take(n)
	s.mu.Unlock()
	time.Sleep(d) // like a process that does not hear ctx
	if n <= s.fails {
		return aws.Credentials{}, errors.New("MARK")
	}
	return aws.Credentials{AccessKeyID: "GOOD", SecretAccessKey: "x", CanExpire: s.lasts > 0, Expires: time.Now().Add(s.lasts)}, nil
}

// A caller that gives up before the limit, every time, still comes past a fetch
// that hangs, and does not lose one that is only slow.
func TestTheLimitCountsFromTheFetch(t *testing.T) {
	call := func(s *Store, limit time.Duration) error {
		cctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		return s.Credentials(cctx)
	}
	setUp := func(src *slowSource) *Store {
		s := New("", "")
		s.load = func(context.Context) (aws.Config, error) {
			return aws.Config{Region: "r", Credentials: aws.NewCredentialsCache(src)}, nil
		}
		return s
	}
	limit := func(s *Store, d time.Duration) {
		se, err := s.session(ctx)
		if err != nil {
			t.Fatal(err)
		}
		se.cfg.Credentials.(*marked).limit = d
	}

	hangs := &slowSource{take: func(n int) time.Duration {
		if n == 1 {
			return time.Hour
		}
		return 0
	}}
	synctest.Test(t, func(t *testing.T) {
		s := setUp(hangs)
		limit(s, 90*time.Second)
		var got []string
		for range 3 {
			got = append(got, code(call(s, 50*time.Second)))
		}
		if fmt.Sprint(got) != "[cancelled upstream_error <nil>]" || hangs.n != 2 {
			t.Errorf("%v, %d fetches", got, hangs.n)
		}
		time.Sleep(time.Hour) // the first one ends
	})

	slow := &slowSource{take: func(int) time.Duration { return 70 * time.Second }}
	synctest.Test(t, func(t *testing.T) {
		s := setUp(slow)
		limit(s, 90*time.Second)
		if err := call(s, 50*time.Second); code(err) != toolerr.CodeCancelled {
			t.Errorf("%v", err)
		}
		if err := call(s, 50*time.Second); err != nil || slow.n != 1 {
			t.Errorf("%v, %d fetches", err, slow.n)
		}
	})

	// The next fetch, when the credentials run out, has a limit of its own.
	slow = &slowSource{take: func(int) time.Duration { return 70 * time.Second }, lasts: 10 * time.Minute}
	synctest.Test(t, func(t *testing.T) {
		s := setUp(slow)
		limit(s, 90*time.Second)
		for n := 1; n <= 3; n++ {
			if err := call(s, 80*time.Second); err != nil || slow.n != n {
				t.Errorf("%v, %d fetches, want %d", err, slow.n, n)
			}
			time.Sleep(10 * time.Minute)
		}
	})

	// A fetch that ended while nobody waited takes nothing from the next one,
	// whatever came of it.
	for name, c := range map[string]struct {
		first, pause time.Duration
		src          *slowSource
		fetches      int
	}{
		"it failed": {50 * time.Second, 10 * time.Minute, &slowSource{take: func(n int) time.Duration { return 55 * time.Second / time.Duration(n*n) }, fails: 1}, 2},
		"it failed just now, and the next takes 45 seconds": {50 * time.Second, 20 * time.Second, &slowSource{take: func(n int) time.Duration { return time.Duration(65-10*n) * time.Second }, fails: 1}, 2},
		"it has run out since":                              {time.Second, 2 * time.Hour, &slowSource{take: func(int) time.Duration { return 2 * time.Second }, lasts: time.Hour}, 2},
		"it was cut off":                                    {50 * time.Second, 10 * time.Minute, &slowSource{take: func(n int) time.Duration { return time.Hour / time.Duration(n*n*n*n*n*n*n) }}, 2},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := setUp(c.src)
			limit(s, 90*time.Second)
			if err := call(s, c.first); code(err) != toolerr.CodeCancelled {
				t.Errorf("%s: %v", name, err)
			}
			time.Sleep(c.pause)
			if err := call(s, 50*time.Second); err != nil || c.src.n != c.fetches {
				t.Errorf("%s: %v, %d fetches", name, err, c.src.n)
			}
			time.Sleep(2 * time.Hour)
		})
	}

	// Many calls at a time, each leaving after 50 seconds, share one fetch, and
	// are through once it was cut off.
	hangs = &slowSource{take: func(n int) time.Duration {
		if n == 1 {
			return time.Hour
		}
		return time.Second
	}}
	synctest.Test(t, func(t *testing.T) {
		s := setUp(hangs)
		start := time.Now()
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(i) * time.Second)
				if err := call(s, 50*time.Second); err != nil && time.Since(start) > 90*time.Second {
					t.Errorf("call %d: %v after %v", i, err, time.Since(start))
				}
			}()
		}
		wg.Wait()
		if hangs.n != 2 {
			t.Errorf("%d fetches", hangs.n)
		}
		time.Sleep(time.Hour)
	})

	// It ended while nobody waited, and the next call comes long after.
	slow = &slowSource{take: func(int) time.Duration { return 70 * time.Second }}
	synctest.Test(t, func(t *testing.T) {
		s := setUp(slow)
		limit(s, 90*time.Second)
		_ = call(s, 50*time.Second)
		time.Sleep(10 * time.Minute)
		if err := call(s, 50*time.Second); err != nil || slow.n != 1 {
			t.Errorf("%v, %d fetches", err, slow.n)
		}
	})
}
