package gcsstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"
	"golang.org/x/oauth2"

	"github.com/nlink-jp/bucket-mcp/internal/childtest"
	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// writeADC writes an ADC file into the child's home. Only child tests call it.
func writeADC(t *testing.T, home, body string) {
	t.Helper()
	p, err := adcPath()
	if err != nil || !strings.HasPrefix(p, home) {
		t.Fatalf("the ADC path %q is not in the temporary home: %v", p, err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func user(tokenURI, refresh string) string {
	return fmt.Sprintf(`{"type":"authorized_user","client_id":"id","client_secret":"s","refresh_token":%q,"token_uri":%q,"quota_project_id":"stale"}`, refresh, tokenURI)
}

// The principal is the ADC file's, whatever the environment names; and a new
// sign-in takes effect in the same process.
func TestThePrincipalIsTheADCFiles(t *testing.T) {
	home := childtest.Home(t, "GOOGLE_APPLICATION_CREDENTIALS=/nonexistent/other.json", "GOOGLE_CLOUD_PROJECT=other", "CLOUDSDK_CONFIG=/nonexistent")
	if home == "" {
		return
	}
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.FormValue("refresh_token") == "expired" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"MARK Token has been expired or revoked."}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":"access-for-%s","expires_in":3600,"token_type":"Bearer"}`, r.FormValue("refresh_token"))
	}))
	defer issuer.Close()
	sent := make(chan http.Header, 10)
	gcs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent <- r.Header
		_, _ = io.WriteString(w, `{"kind":"storage#objects"}`)
	}))
	defer gcs.Close()
	s := New("", "")
	s.base, s.tokens.backoff = gcs.URL, time.Millisecond
	list := func() error {
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		return err
	}

	reason := func(err error) any {
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeAuthError {
			return fmt.Sprint("not auth_error: ", err)
		}
		if strings.Contains(fmt.Sprintf("%+v", *te), "MARK") {
			t.Errorf("the answer passes on the file's or the issuer's text: %+v", *te)
		}
		return te.Details["reason"]
	}
	if got := reason(list()); got != toolerr.ReasonNoCredentials {
		t.Errorf("without a file: %v", got)
	}
	for _, c := range []struct{ body, want string }{
		{"MARK {", toolerr.ReasonNoCredentials},
		{`{"type":"service_account","private_key":"MARK","client_email":"MARK"}`, toolerr.ReasonUnsupportedADCType},
		{`{"type":"external_account","credential_source":{"executable":{"command":"MARK"}}}`, toolerr.ReasonUnsupportedADCType},
		{`{"type":"impersonated_service_account","service_account_impersonation_url":"https://example.invalid/MARK"}`, toolerr.ReasonUnsupportedADCType},
		{`{}`, toolerr.ReasonUnsupportedADCType},
		{user(issuer.URL, "expired"), toolerr.ReasonExpired},
	} {
		writeADC(t, home, c.body)
		if got := reason(list()); got != c.want {
			t.Errorf("%.40s: %v, want %s", c.body, got, c.want)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("%d requests went out without a token", len(sent))
	}

	writeADC(t, home, user(issuer.URL, "alice"))
	if err := list(); err != nil {
		t.Fatalf("after signing in: %v", err)
	}
	h := <-sent
	if got := h.Get("Authorization"); got != "Bearer access-for-alice" {
		t.Errorf("sent %q", got)
	}
	if got := h.Get("X-Goog-User-Project"); got != "" {
		t.Errorf("the file's quota project was sent: %q", got)
	}
}

// A failing token service is not a reason to sign in again.
func TestTheTokenServiceFailing(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	for _, status := range []int{429, 500, 503} {
		asked := make(chan struct{}, 10)
		issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked <- struct{}{}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "MARK")
		}))
		writeADC(t, home, user(issuer.URL, "r"))
		s := New("", "")
		s.tokens.backoff = time.Millisecond
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		issuer.Close()
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable || te.Details["stage"] != "credentials" || te.Details["http_status"] != status || len(asked) != 3 {
			t.Fatalf("%d: %v after %d requests", status, err, len(asked))
		}
		if strings.Contains(fmt.Sprintf("%+v", *te), "MARK") {
			t.Errorf("passes on the issuer's text: %+v", *te)
		}
	}
	// An answer that breaks or stalls is a failed connection; one that came
	// whole and is no token would be the same when asked again.
	for _, c := range []struct {
		name  string
		write func(w http.ResponseWriter, r *http.Request)
		retry bool
		asked int
	}{
		{"cut", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, "MARK")
		}, true, 3},
		{"stalled", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "MARK")
			w.(http.Flusher).Flush()
			<-r.Context().Done() // until the client gives up
		}, true, 3},
		{"not JSON", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>MARK") }, false, 1},
		{"no token", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }, false, 1},
	} {
		asked := make(chan struct{}, 10)
		issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked <- struct{}{}
			w.Header().Set("Content-Type", "application/json")
			c.write(w, r)
		}))
		defer issuer.Close()
		writeADC(t, home, user(issuer.URL, "r"))
		s := New("", "")
		s.tokens.backoff, s.tokens.limit = time.Millisecond, 200*time.Millisecond
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || te.Retryable != c.retry || te.Details["stage"] != "credentials" || len(asked) != c.asked {
			t.Errorf("%s: %+v after %d requests", c.name, te, len(asked))
		} else if strings.Contains(fmt.Sprintf("%+v", *te), "MARK") {
			t.Errorf("%s passes on the issuer's text: %+v", c.name, *te)
		}
	}

	writeADC(t, home, user("http://127.0.0.1:1/", "r"))
	s := New("", "")
	s.tokens.backoff = time.Millisecond
	_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable {
		t.Errorf("unreachable: %v", err)
	}
}

// The user's token goes to the IAM Credentials API only, and the service
// account's to GCS.
func TestActingAsAServiceAccount(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"of-the-user","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer issuer.Close()
	writeADC(t, home, user(issuer.URL, "r"))

	status, answer, asked := 200, "", 0
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/v1/projects/-/serviceAccounts/reader@example.com:generateAccessToken" ||
			r.Header.Get("Authorization") != "Bearer of-the-user" || r.Header.Get("X-Goog-User-Project") != "" ||
			string(body) != `{"scope":["https://www.googleapis.com/auth/devstorage.read_only"],"lifetime":"3600s"}` {
			t.Errorf("asked %s %s %s %v", r.Method, r.URL, body, r.Header)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer iam.Close()
	var sent []string
	gcs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"kind":"storage#objects"}`)
	}))
	defer gcs.Close()
	list := func() error {
		s := New("", "reader@example.com")
		s.base, s.tokens.iam, s.tokens.backoff = gcs.URL, iam.URL, time.Millisecond
		_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
		if err == nil {
			_, err = s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1}) // the token is kept
		}
		return err
	}

	// The shapes are from the API's reference and the Phase 1 measurement.
	refused := func(code string) string { return `{"error":{"code":1,"message":"MARK","status":"` + code + `"}}` }
	for _, c := range []struct {
		status       int
		answer       string
		code, reason string
		retry        bool
		asked        int
		upstream     string
	}{
		{403, refused("PERMISSION_DENIED"), toolerr.CodeAuthError, toolerr.ReasonImpersonationDenied, false, 1, "PERMISSION_DENIED"},
		{404, refused("NOT_FOUND"), toolerr.CodeAuthError, toolerr.ReasonImpersonationNotFound, false, 1, "NOT_FOUND"},
		{401, refused("UNAUTHENTICATED"), toolerr.CodeAuthError, toolerr.ReasonRejected, false, 1, "UNAUTHENTICATED"},
		{503, "<html>MARK", toolerr.CodeUpstreamError, "", true, 3, ""},
		{200, "MARK", toolerr.CodeUpstreamError, "", false, 1, ""},
		{200, `{"accessToken":"MARK"}`, toolerr.CodeUpstreamError, "", false, 1, ""},
	} {
		status, answer, asked = c.status, c.answer, 0
		err := list()
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != c.code || te.Retryable != c.retry || asked != c.asked {
			t.Fatalf("%d %s: %v after %d requests", c.status, c.answer, err, asked)
		}
		if r, _ := te.Details["reason"].(string); r != c.reason {
			t.Errorf("%d: reason %q, want %q", c.status, r, c.reason)
		}
		if u, _ := te.Details["upstream_code"].(string); u != c.upstream {
			t.Errorf("%d: upstream_code %q", c.status, u)
		}
		if c.code == toolerr.CodeUpstreamError && te.Details["stage"] != "credentials" {
			t.Errorf("%d: %+v", c.status, te.Details)
		}
		if all := fmt.Sprintf("%+v", *te); strings.Contains(all, "MARK") || strings.Contains(all, "reader@") {
			t.Errorf("passes on the API's text or the account: %s", all)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("GCS was asked without the account's token: %v", sent)
	}

	status, asked = 200, 0
	answer = fmt.Sprintf(`{"accessToken":"of-the-account","expireTime":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if err := list(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sent) != "[Bearer of-the-account Bearer of-the-account]" || asked != 1 {
		t.Errorf("GCS got %v after %d requests for a token", sent, asked)
	}
}

func TestTokensAreSharedAndRenewed(t *testing.T) {
	tk := newTokens(&http.Client{}, "")
	minted, life := 0, time.Hour // only touched by the one fetch at a time
	tk.mint = func(context.Context) (*oauth2.Token, http.Header, error) {
		minted++
		time.Sleep(10 * time.Millisecond)
		return &oauth2.Token{AccessToken: fmt.Sprint("t", minted), Expiry: time.Now().Add(life)}, nil, nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if tok, err := tk.get(ctx); tok != "t1" || err != nil {
				t.Errorf("%q, %v", tok, err)
			}
		})
	}
	wg.Wait()
	tk.drop("some older token")
	if tok, _ := tk.get(ctx); tok != "t1" {
		t.Errorf("dropping an older token lost the current one: %q", tok)
	}
	tk.drop("t1")
	life = 4 * time.Minute // inside the early renewal
	if tok, _ := tk.get(ctx); tok != "t2" {
		t.Errorf("%q", tok)
	}
	if tok, _ := tk.get(ctx); tok != "t3" {
		t.Errorf("a token about to expire was used again: %q", tok)
	}

	// A token service that asks for a long wait is not asked again.
	tk.drop("t3")
	asked := 0
	tk.mint = func(context.Context) (*oauth2.Token, http.Header, error) {
		asked++
		return nil, http.Header{"Retry-After": {"60"}}, mcptool.NewError(toolerr.CodeUpstreamError, "x").AsRetryable()
	}
	if _, err := tk.get(ctx); code(err) != toolerr.CodeUpstreamError || asked != 1 {
		t.Errorf("%v after %d requests", err, asked)
	}

	// A call that is cancelled while another fetches does not wait.
	tk.minting <- struct{}{}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tk.get(cctx); code(err) != toolerr.CodeCancelled {
		t.Errorf("%v", err)
	}
}

// Credentials gets a token as a call would, and asks GCS nothing.
func TestCredentialsAlone(t *testing.T) {
	home := childtest.Home(t)
	if home == "" {
		return
	}
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.FormValue("refresh_token") == "expired" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"a","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer issuer.Close()
	asked := 0
	gcs := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer gcs.Close()
	s := New("", "")
	s.base, s.tokens.backoff = gcs.URL, time.Millisecond
	if got := code(s.Credentials(ctx)); got != toolerr.CodeAuthError {
		t.Errorf("without a file: %s", got)
	}
	writeADC(t, home, user(issuer.URL, "expired"))
	if got := code(s.Credentials(ctx)); got != toolerr.CodeAuthError {
		t.Errorf("with an expired sign-in: %s", got)
	}
	writeADC(t, home, user(issuer.URL, "alice"))
	if err := s.Credentials(ctx); err != nil {
		t.Errorf("after signing in: %v", err)
	}
	if asked != 0 {
		t.Errorf("GCS was asked %d times", asked)
	}
}
