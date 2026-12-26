package netguard

import (
	"errors"
	"testing"
)

func TestCheckIdentity(t *testing.T) {
	g := &Guard{}
	if err := g.AllowIdentityHosts("apim.example.test"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		typ, mode, url string
		ok             bool
	}{
		{"azure-openai", "entra_managed_identity", "https://r.openai.azure.com", true},
		{"azure-foundry", "entra_managed_identity", "https://r.services.ai.azure.com/models", true},
		{"azure-openai", "entra_managed_identity", "https://r.openai.azure.us", true},
		{"azure-openai", "entra_managed_identity", "https://evil.test", false},
		{"azure-openai", "entra_managed_identity", "https://r.azure-api.net", false},
		{"azure-openai", "entra_managed_identity", "https://openai.azure.com.evil.test", false},
		{"azure-openai", "entra_managed_identity", "http://r.openai.azure.com", false},
		{"azure-openai", "entra_managed_identity", "https://apim.example.test", true},
		{"azure-openai", "api_key", "https://evil.test", true},
		{"vertex", "adc", "https://us-central1-aiplatform.googleapis.com", true},
		{"vertex", "adc", "", true},
		{"vertex", "adc", "https://evil.test", false},
		{"vertex", "impersonation", "https://evilgoogleapis.com", false},
		{"vertex", "service_account_key", "https://evil.test", true},
		{"bedrock", "iam_role", "https://bedrock-runtime.us-east-1.amazonaws.com", true},
		{"bedrock", "assume_role", "https://vpce-0a1-b2.bedrock-runtime.us-east-1.vpce.amazonaws.com", true},
		{"bedrock", "iam_role", "https://x.execute-api.us-east-1.amazonaws.com", false},
		{"bedrock", "assume_role", "https://lb-1.us-east-1.elb.amazonaws.com", false},
		{"bedrock", "access_key", "https://evil.test", true},
	}
	for _, tt := range tests {
		err := g.CheckIdentity(tt.typ, tt.mode, tt.url)
		if tt.ok != (err == nil) || (err != nil && !errors.Is(err, ErrBlocked)) {
			t.Errorf("CheckIdentity(%s, %s, %q) = %v, want ok=%v", tt.typ, tt.mode, tt.url, err, tt.ok)
		}
	}
	for _, bad := range []string{"https://x.test", "x.test:443", "*.x.test"} {
		if err := g.AllowIdentityHosts(bad); err == nil {
			t.Errorf("AllowIdentityHosts(%q) accepted", bad)
		}
	}
}
