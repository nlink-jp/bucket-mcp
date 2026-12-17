package s3store

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/smithy-go/logging"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// credentialLimit bounds fetching credentials, retries included. The SDK's own
// limit for credential_process does not hold when a grandchild keeps its
// output open.
const credentialLimit = 90 * time.Second

// ClearEnv removes AWS_ variables from this process, so that the profile in
// the config alone decides the principal and the destination. It reports
// whether there were any.
func ClearEnv() bool {
	found := false
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(name), "AWS_") {
			_ = os.Unsetenv(name)
			found = true
		}
	}
	return found
}

func loader(profile, region string) func(context.Context) (aws.Config, error) {
	return func(ctx context.Context) (aws.Config, error) {
		opts := []func(*config.LoadOptions) error{
			config.WithSharedConfigProfile(profile),
			config.WithEC2IMDSClientEnableState(imds.ClientDisabled),
			config.WithRetryer(func() aws.Retryer {
				return retry.NewStandard(func(o *retry.StandardOptions) { o.MaxAttempts, o.MaxBackoff = 3, 5*time.Second })
			}),
			// The SDK accepts ca_bundle only with its own client type.
			config.WithHTTPClient(awshttp.NewBuildableClient().
				WithDialerOptions(func(d *net.Dialer) { d.Timeout = 10 * time.Second }).
				WithTransportOptions(func(t *http.Transport) { t.ResponseHeaderTimeout = 30 * time.Second })),
			config.WithLogger(logging.Nop{}),
			// Assuming a role needs a region too, before any bucket is asked for.
			config.WithDefaultRegion(fallbackRegion),
		}
		if region != "" {
			opts = append(opts, config.WithRegion(region))
		}
		return config.LoadDefaultConfig(ctx, opts...)
	}
}

// credentialError is a failure to get credentials, already judged. It does
// not unwrap: the SDK would retry the request for what it found inside, and
// an API error of STS or SSO would look like S3's.
type credentialError struct {
	te  *mcptool.Error
	cut bool // stopped by credentialLimit; the fetch may still hang
}

func (e *credentialError) Error() string { return "getting credentials failed" }

// marked is the profile's credentials with a time limit and marked errors.
//
// All calls wait for one fetch, which goes on when they leave, as the SDK's own
// does. So the limit is the fetch's and not a call's: a caller that always gives
// up sooner would otherwise wait for the same hanging fetch for ever.
type marked struct {
	src   aws.CredentialsProvider // the SDK's cache
	limit time.Duration

	mu  sync.Mutex
	cur *fetch // under way, nil when there is none
	// stuck is set when a fetch was cut off. The SDK still waits for it, so
	// nothing more comes from src.
	stuck bool
}

type fetch struct {
	done  chan struct{}
	creds aws.Credentials
	err   *credentialError // nil when creds are good
}

func (m *marked) Retrieve(ctx context.Context) (aws.Credentials, error) {
	m.mu.Lock()
	f := m.cur
	if f == nil {
		f = &fetch{done: make(chan struct{})}
		m.cur = f
		go m.fetch(context.WithoutCancel(ctx), f)
	}
	m.mu.Unlock()
	select {
	case <-f.done:
		if f.err != nil {
			return aws.Credentials{}, f.err
		}
		return f.creds, nil
	case <-ctx.Done():
		return aws.Credentials{}, &credentialError{te: mcptool.NewError(toolerr.CodeCancelled, "the call was cancelled")}
	}
}

func (m *marked) fetch(ctx context.Context, f *fetch) {
	ctx, cancel := context.WithTimeout(ctx, m.limit)
	defer cancel()
	creds, err := m.src.Retrieve(ctx) // returns when ctx ends
	switch {
	case err == nil:
		f.creds = creds
	case ctx.Err() != nil:
		f.err = &credentialError{te: stage("getting AWS credentials took too long"), cut: true}
	default:
		f.err = &credentialError{te: judge(err)}
	}
	m.mu.Lock()
	m.cur, m.stuck = nil, m.stuck || f.err != nil && f.err.cut
	m.mu.Unlock()
	close(f.done)
}

// usable is false when a fetch was cut off, which every call may have left
// before.
func (m *marked) usable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.stuck
}

func stage(msg string) *mcptool.Error {
	return mcptool.NewError(toolerr.CodeUpstreamError, msg).With("stage", "credentials").AsRetryable()
}

const (
	signIn       = "the operator signs in again (aws sso login or aws login, with --profile and the profile that signs in) or, for an access key, corrects it in ~/.aws/credentials"
	loginEnded   = "please reauthenticate"                         // what the SDK ends with when a session of aws login is gone; its type is not exported
	imdsDisabled = "access disabled to EC2 IMDS via client option" // the end of the SDK's chain
)

const unreachable = "the connection to the AWS authentication service failed"

// expiredCodes are SSO's, SSO OIDC's and STS's words for a session that ended.
var expiredCodes = map[string]bool{
	"UnauthorizedException": true, "InvalidGrantException": true, "ExpiredTokenException": true, "ExpiredToken": true,
}

var throttleCodes = map[string]bool{
	"TooManyRequestsException": true, "Throttling": true, "ThrottlingException": true, "RequestLimitExceeded": true, "SlowDownException": true,
}

func auth(reason, msg string) *mcptool.Error {
	return mcptool.NewError(toolerr.CodeAuthError, msg).With("reason", reason)
}

func profileInvalid() *mcptool.Error {
	return auth(toolerr.ReasonProfileInvalid, "the AWS profile in the config cannot be used: it does not exist, or is incomplete, or names a file that is missing; the operator checks it in ~/.aws/config and ~/.aws/credentials")
}

// judge maps a failure to get credentials. The SDK's text stays here: it can
// hold the output of credential_process.
func judge(err error) *mcptool.Error {
	up, _ := upstreamOf(err)
	details := up.Details()
	var (
		invalid *ssocreds.InvalidTokenError
		old     *ssocreds.TokenExpiredError
		process *processcreds.ProviderError
		empty   *credentials.StaticCredentialsEmptyError
	)
	switch {
	case errors.As(err, &old) && isTransport(old.Err):
		// The SDK calls every failure to renew an SSO token an expiry.
		return stage(unreachable)
	case up.Status == http.StatusTooManyRequests || up.Status >= 500 || throttleCodes[up.Code]:
		return mcptool.NewError(toolerr.CodeUpstreamError, "the AWS authentication service is failing").WithDetails(details).With("stage", "credentials").AsRetryable()
	case errors.As(err, &invalid) || errors.As(err, &old) || expiredCodes[up.Code]:
		return mcptool.NewError(toolerr.CodeAuthError, "the AWS sign-in has expired or was never done; "+signIn).WithDetails(details).With("reason", toolerr.ReasonExpired)
	case errors.As(err, &process):
		return auth(toolerr.ReasonSourceFailed, "the profile's credential_process failed; the operator can run it by hand. It cannot ask anything on the terminal here")
	case strings.Contains(err.Error(), loginEnded):
		return mcptool.NewError(toolerr.CodeAuthError, "the AWS sign-in has expired or was never done; "+signIn).WithDetails(details).With("reason", toolerr.ReasonExpired)
	case errors.As(err, &empty) || strings.Contains(err.Error(), imdsDisabled):
		return auth(toolerr.ReasonNoCredentials, "the AWS profile has no credentials; "+signIn)
	case up.Status > 0 || up.Code != "":
		return mcptool.NewError(toolerr.CodeAuthError, "AWS rejected the profile's sign-in or role; for a role, the operator checks that its trust policy allows the principal of source_profile; otherwise "+signIn).WithDetails(details).With("reason", toolerr.ReasonRejected)
	case isTransport(err):
		return stage(unreachable)
	}
	return auth(toolerr.ReasonSourceFailed, "the AWS profile's credentials could not be read; the operator checks the profile in ~/.aws/config and ~/.aws/credentials")
}

func isTransport(err error) bool {
	var (
		file *fs.PathError // these two hold a number of the system that passes for a net.Error
		link *os.LinkError
		send *smithyhttp.RequestSendError
		ue   *url.Error
		ne   net.Error
	)
	if errors.As(err, &file) || errors.As(err, &link) {
		return false
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &send) || errors.As(err, &ue) || errors.As(err, &ne)
}

var _ store.Store = (*Store)(nil)
