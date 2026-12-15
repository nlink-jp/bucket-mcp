package gcsstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nlink-jp/mcptool"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

const (
	// ADC is shared by every tool on the machine, so its scope is left as
	// gcloud grants it; IAM is what makes a principal read-only.
	adcScope     = "https://www.googleapis.com/auth/cloud-platform"
	iamBase      = "https://iamcredentials.googleapis.com"
	saScope      = "https://www.googleapis.com/auth/devstorage.read_only"
	signIn       = "the operator runs: gcloud auth application-default login"
	earlyRenewal = 5 * time.Minute
	mintTimeout  = 60 * time.Second
)

// tokens holds the current access token. The ADC file is read again for each
// new token, so a fresh sign-in is picked up without a restart.
type tokens struct {
	hc      *http.Client // reads an answer whole before it passes it on
	backoff time.Duration
	limit   time.Duration                                                 // for one fetch
	iam     string                                                        // where a service account's tokens come from
	account string                                                        // the service account to act as, or ""
	mint    func(ctx context.Context) (*oauth2.Token, http.Header, error) // the header of a failed answer

	minting chan struct{} // holds one while a token is being fetched
	mu      sync.Mutex
	cur     *oauth2.Token
}

func newTokens(hc *http.Client, account string) *tokens {
	whole := *hc
	whole.Transport = wholeBody{hc.Transport}
	t := &tokens{hc: &whole, iam: iamBase, account: account, backoff: 500 * time.Millisecond, limit: mintTimeout, minting: make(chan struct{}, 1)}
	t.mint = t.fromADC
	if account != "" {
		t.mint = t.impersonated
	}
	return t
}

// wholeBody makes a body that is cut or stalls a failure of the request. The
// oauth2 library tells one only in words, as it does an answer that is no token.
type wholeBody struct{ next http.RoundTripper }

func (w wholeBody) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}

func (t *tokens) current() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cur == nil || (!t.cur.Expiry.IsZero() && time.Until(t.cur.Expiry) < earlyRenewal) {
		return ""
	}
	return t.cur.AccessToken
}

// get returns a usable token, fetching one if needed. Calls side by side wait
// for one fetch.
func (t *tokens) get(ctx context.Context) (string, error) {
	if tok := t.current(); tok != "" {
		return tok, nil
	}
	select {
	case t.minting <- struct{}{}:
		defer func() { <-t.minting }()
	case <-ctx.Done():
		return "", store.Cancelled(ctx)
	}
	if tok := t.current(); tok != "" {
		return tok, nil
	}
	for try := 1; ; try++ {
		tok, header, err := t.mint(ctx)
		if err == nil {
			t.mu.Lock()
			t.cur = tok
			t.mu.Unlock()
			return tok.AccessToken, nil
		}
		var te *mcptool.Error
		if !errors.As(err, &te) || !te.Retryable || try == attempts {
			return "", err
		}
		wait, ok := pause(t.backoff, try, header)
		if !ok {
			return "", err
		}
		if err := sleep(ctx, wait); err != nil {
			return "", err
		}
	}
}

// drop forgets token if it is still the current one.
func (t *tokens) drop(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cur != nil && t.cur.AccessToken == token {
		t.cur = nil
	}
}

// adcPath is where gcloud keeps Application Default Credentials. The
// environment does not move it: GOOGLE_APPLICATION_CREDENTIALS would let
// whoever starts the server choose the principal.
func adcPath() (string, error) {
	if runtime.GOOS == "windows" {
		if dir := os.Getenv("APPDATA"); dir != "" {
			return filepath.Join(dir, "gcloud", "application_default_credentials.json"), nil
		}
		return "", errors.New("APPDATA is not set")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gcloud", "application_default_credentials.json"), nil
}

func (t *tokens) fromADC(ctx context.Context) (*oauth2.Token, http.Header, error) {
	none := func(msg string) (*oauth2.Token, http.Header, error) {
		return nil, nil, mcptool.NewError(toolerr.CodeAuthError, msg+"; "+signIn).With("reason", toolerr.ReasonNoCredentials)
	}
	path, err := adcPath()
	if err != nil {
		return none("the place of Application Default Credentials is unknown")
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return none("there are no Application Default Credentials")
	}
	if err != nil {
		return none("the Application Default Credentials file cannot be read")
	}
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(b, &kind) != nil {
		return none("the Application Default Credentials file is not valid JSON")
	}
	if kind.Type != string(google.AuthorizedUser) {
		return nil, nil, mcptool.NewError(toolerr.CodeAuthError,
			"Application Default Credentials must be a user's sign-in (authorized_user); service account keys and other kinds are not accepted; "+signIn).
			With("reason", toolerr.ReasonUnsupportedADCType)
	}
	mctx, cancel := context.WithTimeout(context.WithValue(ctx, oauth2.HTTPClient, t.hc), t.limit)
	defer cancel()
	creds, err := google.CredentialsFromJSONWithType(mctx, b, google.AuthorizedUser, adcScope)
	if err != nil {
		return none("the Application Default Credentials file is not usable")
	}
	tok, err := creds.TokenSource.Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.Response != nil {
			return nil, re.Response.Header, mintFailure(ctx, err)
		}
		return nil, nil, mintFailure(ctx, err)
	}
	return tok, nil, nil
}

// impersonated gets a token of the service account with the user's. The API
// wants a scope, so it is the least that reading needs.
func (t *tokens) impersonated(ctx context.Context) (*oauth2.Token, http.Header, error) {
	user, header, err := t.fromADC(ctx)
	if err != nil {
		return nil, header, err
	}
	ictx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	// The account's form was checked with the config; nothing in it can change
	// the path.
	req, err := http.NewRequestWithContext(ictx, http.MethodPost, t.iam+"/v1/projects/-/serviceAccounts/"+t.account+":generateAccessToken",
		strings.NewReader(`{"scope":["`+saScope+`"],"lifetime":"3600s"}`))
	if err != nil {
		return nil, nil, unexpected("the request could not be built").With("stage", "credentials")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+user.AccessToken)
	resp, err := t.hc.Do(req)
	if err != nil {
		return nil, nil, transport(ctx, err, "credentials")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
		return nil, nil, transport(ctx, err, "credentials")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, impersonationFailure(ctx, resp.StatusCode, body)
	}
	var out struct {
		AccessToken string    `json:"accessToken"`
		ExpireTime  time.Time `json:"expireTime"`
	}
	if json.Unmarshal(body, &out) != nil || out.AccessToken == "" || out.ExpireTime.IsZero() {
		return nil, nil, unexpected("the IAM Credentials API answered with something that is not a token").With("stage", "credentials")
	}
	return &oauth2.Token{AccessToken: out.AccessToken, Expiry: out.ExpireTime}, nil, nil
}

func impersonationFailure(ctx context.Context, status int, body []byte) *mcptool.Error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	var parsed struct {
		Error struct {
			Status string `json:"status"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed) // without it, the status alone is told
	details := store.Upstream{Status: status, Code: parsed.Error.Status}.Details()
	auth := func(reason, msg string) *mcptool.Error {
		return mcptool.NewError(toolerr.CodeAuthError, msg).WithDetails(details).With("reason", reason)
	}
	switch {
	case retryable(status):
		return mcptool.NewError(toolerr.CodeUpstreamError, "the IAM Credentials API is failing").WithDetails(details).With("stage", "credentials").AsRetryable()
	case status == http.StatusForbidden:
		return auth(toolerr.ReasonImpersonationDenied, "the signed-in user may not act as the configured service account; the operator grants that user roles/iam.serviceAccountTokenCreator on it, and checks that the IAM Credentials API is enabled in its project")
	case status == http.StatusNotFound:
		return auth(toolerr.ReasonImpersonationNotFound, "the service account in the config does not exist; the operator corrects [gcp] impersonate_service_account")
	}
	return auth(toolerr.ReasonRejected, "Google rejected the sign-in when acting as the service account; "+signIn)
}

// mintFailure maps a token endpoint's failure. What the library says is not
// passed on: it quotes the response.
func mintFailure(ctx context.Context, err error) *mcptool.Error {
	if c := store.Cancelled(ctx); c != nil {
		return c
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.Response != nil {
		status := re.Response.StatusCode
		details := store.Upstream{Status: status, Code: re.ErrorCode}.Details()
		if retryable(status) {
			// Signing in again would not help.
			return mcptool.NewError(toolerr.CodeUpstreamError, "the Google authentication service is failing").WithDetails(details).With("stage", "credentials").AsRetryable()
		}
		if re.ErrorCode == "invalid_grant" {
			return mcptool.NewError(toolerr.CodeAuthError, "the Google sign-in has expired or was revoked; "+signIn).WithDetails(details).With("reason", toolerr.ReasonExpired)
		}
		return mcptool.NewError(toolerr.CodeAuthError, "Google rejected the sign-in; "+signIn).WithDetails(details).With("reason", toolerr.ReasonRejected)
	}
	var ue *url.Error
	if errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) {
		return transport(ctx, err, "credentials")
	}
	return unexpected("the Google authentication service answered with something unexpected").With("stage", "credentials")
}
