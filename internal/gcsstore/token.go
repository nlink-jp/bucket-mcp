package gcsstore

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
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
	signIn       = "the operator runs: gcloud auth application-default login"
	earlyRenewal = 5 * time.Minute
	mintTimeout  = 60 * time.Second
)

// tokens holds the current access token. The ADC file is read again for each
// new token, so a fresh sign-in is picked up without a restart.
type tokens struct {
	hc      *http.Client
	backoff time.Duration
	mint    func(ctx context.Context) (*oauth2.Token, http.Header, error) // the header of a failed answer

	minting chan struct{} // holds one while a token is being fetched
	mu      sync.Mutex
	cur     *oauth2.Token
}

func newTokens(hc *http.Client) *tokens {
	t := &tokens{hc: hc, backoff: 500 * time.Millisecond, minting: make(chan struct{}, 1)}
	t.mint = t.fromADC
	return t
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
	mctx, cancel := context.WithTimeout(context.WithValue(ctx, oauth2.HTTPClient, t.hc), mintTimeout)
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
