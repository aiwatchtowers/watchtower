package planusage

// Reason codes of the plan-usage sources (claude.UsageError and
// codex.UsageError) and of the operations around them. Every set the
// package switches on is defined here.
const (
	CodeCLIMissing      = "cli_missing"
	CodeUnsupportedCLI  = "unsupported_cli"
	CodeNoCredentials   = "no_credentials"
	CodeUnsupportedAuth = "unsupported_auth"
	CodeCloudBedrock    = "cloud_bedrock"
	CodeCloudVertex     = "cloud_vertex"
	CodeCloudFoundry    = "cloud_foundry"
	CodeNetwork         = "network"
	CodeParse           = "parse"
	CodeTimeout         = "timeout"
	CodeCancelled       = "cancelled"
	CodeStorage         = "storage"
	CodeBusy            = "busy"
	CodeFeatureDisabled = "feature_disabled"
	// CodeFailed: the harness's CLI ended without an answer; one that is
	// signed out may read so too.
	CodeFailed = "failed"
	// CodeFormat: the CLI answered in a form the module cannot read.
	CodeFormat = "format"
)

func codeSet(codes ...string) map[string]bool {
	set := make(map[string]bool, len(codes))
	for _, c := range codes {
		set[c] = true
	}
	return set
}

var (
	// CLICodes say nothing about the account: the row keeps its data.
	CLICodes = codeSet(CodeCLIMissing, CodeUnsupportedCLI)
	// AccountCodes mean no plan limits apply to the account: the row's
	// plan label and numbers are cleared.
	AccountCodes = codeSet(CodeNoCredentials, CodeUnsupportedAuth, CodeCloudBedrock, CodeCloudVertex, CodeCloudFoundry)
	// quietCodes are steady states that persist until the user changes
	// something; Provider.Run logs each once per change. CodeFailed is one
	// because a signed-out CLI answers so until the user signs in, CodeFormat
	// because the answer stays unreadable until the CLI or this app is
	// updated. Both are still polled with the back-off of an error.
	quietCodes = codeSet(CodeCLIMissing, CodeUnsupportedCLI, CodeNoCredentials, CodeUnsupportedAuth,
		CodeCloudBedrock, CodeCloudVertex, CodeCloudFoundry, CodeFailed, CodeFormat)
	// storedReasons are the reasons a status row may carry and a reader
	// shows as themselves (safeStoredReason).
	storedReasons = codeSet(CodeNoCredentials, CodeUnsupportedAuth, CodeCloudBedrock, CodeCloudVertex, CodeCloudFoundry,
		CodeCLIMissing, CodeUnsupportedCLI, CodeNetwork, CodeParse, CodeTimeout, CodeFailed, CodeFormat)
	// publicCodes are the `usage plans --json` error codes; the Desktop's
	// PlansOperationError.codes must list exactly these
	// (TestPlanUsageCodes_SwiftPublicSetMatches).
	publicCodes = codeSet(CodeNoCredentials, CodeUnsupportedAuth, CodeCloudBedrock, CodeCloudVertex, CodeCloudFoundry,
		CodeCLIMissing, CodeUnsupportedCLI, CodeNetwork, CodeParse, CodeStorage, CodeBusy, CodeFeatureDisabled,
		CodeCancelled, CodeTimeout, CodeFailed, CodeFormat)
)
