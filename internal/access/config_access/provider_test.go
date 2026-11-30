package configaccess

import (
	"context"
	"maps"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func authenticateWith(t *testing.T, cfg *sdkconfig.SDKConfig, key string) *sdkaccess.Result {
	t.Helper()
	Register(cfg)
	t.Cleanup(func() { sdkaccess.UnregisterProvider(sdkaccess.AccessProviderTypeConfigAPIKey) })
	providers := sdkaccess.RegisteredProviders()
	if len(providers) != 1 {
		t.Fatalf("registered providers = %d", len(providers))
	}
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	result, authErr := providers[0].Authenticate(context.Background(), req)
	if authErr != nil {
		t.Fatalf("authenticate: %v", authErr)
	}
	return result
}

func TestAuthenticateAttachesProfileWhenSnapshotHasProfiles(t *testing.T) {
	cfg := &sdkconfig.SDKConfig{
		APIKeys: []string{"k-codex", "k-free"},
		AccessProfiles: map[string]config.AccessProfile{
			"codex":   {APIKeys: []string{"k-codex"}, Models: []string{" GPT-* "}},
			"default": {Models: []string{"gemini-*"}},
		},
	}
	result := authenticateWith(t, cfg, "k-codex")
	want := map[string]string{"source": "authorization", accessprofile.MetadataKey: `["gpt-*"]`}
	if !maps.Equal(result.Metadata, want) {
		t.Errorf("metadata = %v, want %v", result.Metadata, want)
	}
	if result.Provider != sdkaccess.DefaultAccessProviderName || result.Principal != "k-codex" {
		t.Errorf("result = %+v", result)
	}

	result = authenticateWith(t, cfg, "k-free")
	if got := result.Metadata[accessprofile.MetadataKey]; got != `["gemini-*"]` {
		t.Errorf("unbound key gets the default profile, got %s", got)
	}
}

func TestAuthenticateAttachesNothingWithoutProfiles(t *testing.T) {
	cfg := &sdkconfig.SDKConfig{APIKeys: []string{"k"}}
	result := authenticateWith(t, cfg, "k")
	want := map[string]string{"source": "authorization"}
	if !maps.Equal(result.Metadata, want) {
		t.Errorf("metadata = %v, want %v", result.Metadata, want)
	}
}
