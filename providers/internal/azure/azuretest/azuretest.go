// Package azuretest holds a fake azure.TokenCredentialFactory for tests of the
// Azure provider wrappers. It makes no network call and no real token ever
// passes through it. It lives under providers/internal, so out-of-tree plugins
// cannot import it.
package azuretest

import (
	"context"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// DefaultToken is the token a Credential returns when Token is empty.
const DefaultToken = "fake-aad-token" //nolint:gosec // G101 false positive: a fixed test marker, not a credential

// Credential is a fake azcore.TokenCredential.
type Credential struct {
	// Token is returned by GetToken; empty means DefaultToken.
	Token string
	// Err, when set, is returned by GetToken instead of a token.
	Err error
	// Block, when non-nil, makes GetToken wait until it is closed or ctx ends.
	Block <-chan struct{}
	// Entered receives one value per GetToken call that reached the block
	// (buffered by the caller); nil means no signal.
	Entered chan<- struct{}

	mu     sync.Mutex
	scopes [][]string
}

// GetToken implements azcore.TokenCredential.
func (c *Credential) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.mu.Lock()
	c.scopes = append(c.scopes, append([]string(nil), opts.Scopes...))
	c.mu.Unlock()
	if c.Entered != nil {
		select {
		case c.Entered <- struct{}{}:
		default:
		}
	}
	if c.Block != nil {
		select {
		case <-c.Block:
		case <-ctx.Done():
			return azcore.AccessToken{}, ctx.Err()
		}
	}
	if c.Err != nil {
		return azcore.AccessToken{}, c.Err
	}
	tok := c.Token
	if tok == "" {
		tok = DefaultToken
	}
	return azcore.AccessToken{Token: tok, ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// Scopes returns the scopes of every GetToken call so far.
func (c *Credential) Scopes() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]string(nil), c.scopes...)
}

// SecretBuild records one ClientSecret call.
type SecretBuild struct {
	TenantID, ClientID, Secret string
	AuthorityHost              string
	Cred                       *Credential
}

// Factory is a fake azure.TokenCredentialFactory.
type Factory struct {
	// SecretIsToken makes each client-secret credential return the client
	// secret it was built with as its token. Conformance uses it so the harness
	// can see a credential reach upstream; a real token is never a secret.
	SecretIsToken bool
	// Token is the token every credential returns (empty means DefaultToken).
	Token string
	// Err, Block and Entered are copied onto every credential built.
	Err     error
	Block   <-chan struct{}
	Entered chan<- struct{}

	mu       sync.Mutex
	secrets  []SecretBuild
	managed  []string
	managedC []*Credential
}

func (f *Factory) newCred(token string) *Credential {
	return &Credential{Token: token, Err: f.Err, Block: f.Block, Entered: f.Entered}
}

// ClientSecret implements azure.TokenCredentialFactory.
func (f *Factory) ClientSecret(tenantID, clientID, secret string, c cloud.Configuration, _ azcore.ClientOptions) (azcore.TokenCredential, error) {
	tok := f.Token
	if f.SecretIsToken {
		tok = secret
	}
	cr := f.newCred(tok)
	f.mu.Lock()
	f.secrets = append(f.secrets, SecretBuild{TenantID: tenantID, ClientID: clientID, Secret: secret, AuthorityHost: c.ActiveDirectoryAuthorityHost, Cred: cr})
	f.mu.Unlock()
	return cr, nil
}

// ManagedIdentity implements azure.TokenCredentialFactory.
func (f *Factory) ManagedIdentity(clientID string, _ azcore.ClientOptions) (azcore.TokenCredential, error) {
	cr := f.newCred(f.Token)
	f.mu.Lock()
	f.managed = append(f.managed, clientID)
	f.managedC = append(f.managedC, cr)
	f.mu.Unlock()
	return cr, nil
}

// SecretBuilds returns every ClientSecret call so far.
func (f *Factory) SecretBuilds() []SecretBuild {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SecretBuild(nil), f.secrets...)
}

// ManagedBuilds returns the client id of every ManagedIdentity call so far.
func (f *Factory) ManagedBuilds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.managed...)
}

// ManagedCredentials returns every managed-identity credential built.
func (f *Factory) ManagedCredentials() []*Credential {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Credential(nil), f.managedC...)
}
