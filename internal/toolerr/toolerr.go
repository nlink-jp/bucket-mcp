// Package toolerr holds the stable codes of bucket-mcp's tool errors and their
// list (Codes). The error type is mcptool's; retryable is written only when
// true. Messages are always our own: text from upstream, the SDK or an
// authentication server never reaches a result or a log (design §10).
package toolerr

import "github.com/nlink-jp/mcptool"

const (
	CodeInvalidArguments      = mcptool.CodeInvalidArguments
	CodeMissingArgument       = mcptool.CodeMissingArgument
	CodeInternalError         = mcptool.CodeInternal
	CodeProviderNotConfigured = "provider_not_configured"
	CodeNotFound              = "not_found"
	CodeAccessDenied          = "access_denied"
	CodeAuthError             = "auth_error"
	CodeRequesterPays         = "requester_pays"
	CodeArchived              = "archived"
	CodeCompressed            = "compressed"
	CodeNotText               = "not_text"
	CodeTooLarge              = "too_large"
	CodeFileExists            = "file_exists"
	CodeWriteFailed           = "write_failed"
	CodeObjectChanged         = "object_changed"
	CodeIntegrityFailed       = "integrity_failed"
	CodeRateLimited           = "rate_limited"
	CodeUpstreamError         = "upstream_error"
	CodeTimedOut              = "timed_out"
	CodeCancelled             = "cancelled"
)

// The values of details.reason on an auth_error (design §10).
const (
	ReasonNoCredentials      = "no_credentials"
	ReasonProfileInvalid     = "profile_invalid"
	ReasonExpired            = "expired"
	ReasonRejected           = "rejected"
	ReasonUnsupportedADCType = "unsupported_adc_type"
	ReasonSourceFailed       = "credential_source_failed"

	ReasonImpersonationDenied   = "impersonation_denied"
	ReasonImpersonationNotFound = "impersonation_target_not_found"
)

// checkSetup is said where the operator has to act. An agent's shell cannot run
// it: the sandbox hides the credentials there.
const checkSetup = "The operator can check the setup with `bucket-mcp doctor <uri>`, with the same --config the server is registered with, if any; in their own terminal, not from an agent's shell"

// CodeDoc documents one code for operators and agents.
type CodeDoc struct {
	Code      string
	Cause     string
	Recovery  string
	Retryable string
}

// Codes is the documented list, in the order get_usage prints it.
var Codes = []CodeDoc{
	{CodeInvalidArguments, "an unknown argument, a wrong type or a value out of range; details.argument names it", "fix the call", "no"},
	{CodeMissingArgument, "a required argument was left out or null; details.argument names it", "give it", "no"},
	{CodeProviderNotConfigured, "the config has no section for this provider, or lacks the key in details.key", "use the configured provider, or ask the operator", "no"},
	{CodeNotFound, "no such bucket, object or version; details.what says which, or unknown when the provider does not say", "check the name with list_buckets or list_objects. details.delete_marker true means it was deleted: list_object_versions shows the versions that remain", "no"},
	{CodeAccessDenied, "the credentials lack the permission in details.required_permission; without that detail, the message says the likely cause. On S3 it can also mean the object does not exist (without list permission), a Requester Pays bucket, or a missing KMS permission", "check the name, then tell the operator the permission. " + checkSetup, "no"},
	{CodeAuthError, "the credentials are missing, expired or rejected; details.reason says which", "the operator does what the message says. " + checkSetup, "no"},
	{CodeRequesterPays, "the bucket charges the requester; this server never accepts charges", "read it another way", "no"},
	{CodeArchived, "the object is in an archive storage class and has not been restored", "ask the operator to restore it", "no"},
	{CodeCompressed, "read_object does not decompress", "download_object, then decompress the file", "no"},
	{CodeNotText, "the content is not UTF-8 text", "download_object, then open the file", "no"},
	{CodeTooLarge, "the object is larger than this server downloads, or than download_objects takes; details.size and details.max", "in a failure of download_objects, use download_object; otherwise ask the operator to raise download_max_bytes", "no"},
	{CodeFileExists, "something with this name is already in work_dir/bucket-mcp; details.kind says what", "give another filename, or overwrite true for a file", "no"},
	{CodeWriteFailed, "the file could not be written on this machine", "check the space and permissions of work_dir", "no"},
	{CodeObjectChanged, "the object changed while it was being read", "start again from offset 0", "yes"},
	{CodeIntegrityFailed, "the size or checksum of what arrived does not match", "try again", "yes"},
	{CodeRateLimited, "the provider is limiting requests; the server already retried", "wait, then try again", "yes"},
	{CodeUpstreamError, "another provider or network failure; details.http_status and details.upstream_code when known. details.stage credentials means signing in to the provider failed, not the object", "try again if retryable is true, otherwise report it", "when retryable is true"},
	{CodeTimedOut, "only in a failure of download_objects: the object was still arriving when the call's time was over", "use download_object", "yes"},
	{CodeCancelled, "the call was cancelled", "call again if that was not intended", "no"},
	{CodeInternalError, "the server failed in a way nothing classified", "report it", "no"},
}
