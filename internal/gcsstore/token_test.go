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
	s := New("")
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
		s := New("")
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
	writeADC(t, home, user("http://127.0.0.1:1/", "r"))
	s := New("")
	s.tokens.backoff = time.Millisecond
	_, err := s.List(ctx, store.ListQuery{Bucket: "bkt", Max: 1})
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeUpstreamError || !te.Retryable {
		t.Errorf("unreachable: %v", err)
	}
}

func TestTokensAreSharedAndRenewed(t *testing.T) {
	tk := newTokens(nil)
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
