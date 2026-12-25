package provider

import "context"

// ConnectionTester is implemented by providers that can verify their
// credentials without a chat call. It is detected by type assertion, like the
// other optional capabilities, and backs the "Test connection" action.
type ConnectionTester interface {
	// TestConnection resolves credentials and, where the provider can, the
	// identity they act as. It may make network calls bounded by ctx. The
	// result holds no secret.
	TestConnection(ctx context.Context) (ConnectionResult, error)
}

// ConnectionResult is what Test connection shows.
type ConnectionResult struct {
	// Identity is the principal the credentials act as. For AWS it is the
	// caller ARN.
	Identity string
	// Details holds non-secret extras. Keys are snake_case strings.
	Details map[string]string
}
