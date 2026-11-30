package accessprofile_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func snapshot(keys []string, profiles map[string]config.AccessProfile) *config.SDKConfig {
	return &config.SDKConfig{APIKeys: keys, AccessProfiles: profiles}
}

// allowsExactly checks a profile against names it must allow and names it must not.
func allowsExactly(t *testing.T, label string, p accessprofile.Profile, allowed, denied []string) {
	t.Helper()
	for _, name := range allowed {
		if !p.Allows(name) {
			t.Errorf("%s: %q is not allowed", label, name)
		}
	}
	for _, name := range denied {
		if p.Allows(name) {
			t.Errorf("%s: %q is allowed", label, name)
		}
	}
}

func TestForKeyBindsListedKeyToItsProfile(t *testing.T) {
	set := accessprofile.For(snapshot([]string{"k-codex", "k-claude"}, map[string]config.AccessProfile{
		"codex":  {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
		"claude": {APIKeys: []string{" k-claude "}, Models: []string{"claude-*"}},
	}))
	allowsExactly(t, "codex", set.ForKey("k-codex"), []string{"gpt-5"}, []string{"claude-opus"})
	allowsExactly(t, "claude", set.ForKey("k-claude"), []string{"claude-opus"}, []string{"gpt-5"})
}

func TestForKeyUnlistedAndEmptyKeysGetTheDefault(t *testing.T) {
	cfg := snapshot([]string{"k-codex", "k-free"}, map[string]config.AccessProfile{
		"codex": {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
	})
	set := accessprofile.For(cfg)
	for _, key := range []string{"k-free", "", "not-a-key"} {
		if !set.ForKey(key).Unrestricted() {
			t.Errorf("key %q: built-in default should be unrestricted", key)
		}
	}
}

func TestForKeyUsesRedefinedDefault(t *testing.T) {
	set := accessprofile.For(snapshot([]string{"k-codex", "k-free"}, map[string]config.AccessProfile{
		"codex":     {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
		" Default ": {Models: []string{"gemini-*"}},
	}))
	for _, key := range []string{"k-free", ""} {
		p := set.ForKey(key)
		if p.Unrestricted() {
			t.Fatalf("key %q: redefined default must not be unrestricted", key)
		}
		allowsExactly(t, "default", p, []string{"gemini-2.5-pro"}, []string{"gpt-5"})
	}
}

func TestForWithoutProfilesIsUnrestricted(t *testing.T) {
	for label, cfg := range map[string]*config.SDKConfig{
		"nil":   nil,
		"empty": snapshot([]string{"k"}, nil),
		"map":   snapshot([]string{"k"}, map[string]config.AccessProfile{}),
	} {
		set := accessprofile.For(cfg)
		if !set.ForKey("k").Unrestricted() || !set.ForKey("").Unrestricted() {
			t.Errorf("%s: expected the built-in unrestricted default", label)
		}
	}
	var nilSet *accessprofile.Set
	if !nilSet.ForKey("k").Unrestricted() {
		t.Error("nil set: expected the built-in unrestricted default")
	}
}

func TestForComparesPatternsTrimmedAndCaseFolded(t *testing.T) {
	set := accessprofile.For(snapshot([]string{"k"}, map[string]config.AccessProfile{
		"Mixed": {APIKeys: []string{"k"}, Models: []string{"  GPT-5*  ", "Team/Claude-Opus"}},
	}))
	allowsExactly(t, "mixed", set.ForKey("k"),
		[]string{"gpt-5", "GPT-5-codex", " gpt-5.1 ", "team/claude-opus", "TEAM/CLAUDE-OPUS"},
		[]string{"claude-opus", "gpt-4o", "other/team/claude-opus"})
}

func TestForResolvesBrokenSnapshotsTowardsLessAccess(t *testing.T) {
	keys := []string{"k-twice", "k-blank", "k-dup-a", "k-dup-b", "k-fine"}
	set := accessprofile.For(snapshot(keys, map[string]config.AccessProfile{
		"one":    {APIKeys: []string{"k-twice", "k-fine"}, Models: []string{"*"}},
		"two":    {APIKeys: []string{"k-twice"}, Models: []string{"*"}},
		"  ":     {APIKeys: []string{"k-blank"}, Models: []string{"*"}},
		"Codex":  {APIKeys: []string{"k-dup-a"}, Models: []string{"*"}},
		" codex": {APIKeys: []string{"k-dup-b"}, Models: []string{"*"}},
	}))
	for _, key := range []string{"k-twice", "k-blank", "k-dup-a", "k-dup-b"} {
		p := set.ForKey(key)
		if p.Unrestricted() || p.Allows("gpt-5") {
			t.Errorf("key %q: expected a profile that allows no model", key)
		}
	}
	if !set.ForKey("k-fine").Unrestricted() {
		t.Error("k-fine: an unaffected key keeps its profile")
	}
}

func TestForTwoDefaultsResolveToNoModel(t *testing.T) {
	set := accessprofile.For(snapshot([]string{"k"}, map[string]config.AccessProfile{
		"default": {Models: []string{"*"}},
		"DEFAULT": {Models: []string{"*"}},
	}))
	if p := set.ForKey("k"); p.Unrestricted() || p.Allows("gpt-5") {
		t.Error("ambiguous default must allow no model")
	}
}

func TestForIgnoresEntriesThatAreNotClientKeys(t *testing.T) {
	set := accessprofile.For(snapshot([]string{"k-real"}, map[string]config.AccessProfile{
		"codex": {APIKeys: []string{"k-ghost", "k-real"}, Models: []string{"gpt-*"}},
		"other": {APIKeys: []string{"k-ghost"}, Models: []string{"claude-*"}},
	}))
	if !set.ForKey("k-ghost").Unrestricted() {
		t.Error("a key that is not a client key is ignored and gets the default")
	}
	// k-ghost is listed twice, but neither entry counts, so k-real is unaffected.
	allowsExactly(t, "k-real", set.ForKey("k-real"), []string{"gpt-5"}, []string{"claude-opus"})
}

func TestUnrestrictedAndAllows(t *testing.T) {
	cases := []struct {
		name         string
		patterns     []string
		unrestricted bool
		allowed      []string
		denied       []string
	}{
		{"star", []string{"*"}, true, []string{"gpt-5", "team/gpt-5", ""}, nil},
		{"double star", []string{"**"}, true, []string{"gpt-5", "team/gpt-5"}, nil},
		{"star among others", []string{"gpt-5", " *** "}, true, []string{"claude-opus"}, nil},
		{"prefixed name", []string{"team/gpt-5"}, false, []string{"team/gpt-5", "Team/GPT-5"}, []string{"gpt-5", "team/gpt-5-mini"}},
		{"prefix wildcard", []string{"team/*"}, false, []string{"team/gpt-5", "TEAM/claude"}, []string{"gpt-5", "other/team/x"}},
		{"inner wildcard", []string{"gpt-*-codex"}, false, []string{"gpt-5-codex", "GPT-5.1-CODEX"}, []string{"gpt-5", "team/gpt-5-codex"}},
		{"empty list", nil, false, nil, []string{"gpt-5", ""}},
		{"blank pattern", []string{"   "}, false, nil, []string{"gpt-5", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set := accessprofile.For(snapshot([]string{"k"}, map[string]config.AccessProfile{
				"p": {APIKeys: []string{"k"}, Models: tc.patterns},
			}))
			p := set.ForKey("k")
			if p.Unrestricted() != tc.unrestricted {
				t.Fatalf("Unrestricted() = %v, want %v", p.Unrestricted(), tc.unrestricted)
			}
			allowsExactly(t, tc.name, p, tc.allowed, tc.denied)
		})
	}
	if (accessprofile.Profile{}).Allows("gpt-5") {
		t.Error("the zero profile allows no model")
	}
}

// requestContext builds a request context the way the auth middleware and
// GetContextWithCancel leave it: identity in the request context, the gin context
// under the key "gin".
func requestContext(provider, apiKey string, metadata map[string]string) (context.Context, *gin.Context) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/v1/models", nil)
	ctx := c.Request.Context()
	if provider != "" {
		c.Set("userApiKey", apiKey)
		c.Set("accessProvider", provider)
		if metadata != nil {
			c.Set("accessMetadata", metadata)
		}
		ctx = usage.WithAPIKey(ctx, apiKey)
		ctx = usage.WithAccessProvider(ctx, provider)
	}
	c.Request = c.Request.WithContext(ctx)
	return context.WithValue(ctx, "gin", c), c
}

func TestFromRequestRules(t *testing.T) {
	cfg := snapshot([]string{"k-codex", "k-free"}, map[string]config.AccessProfile{
		"codex":   {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
		"default": {Models: []string{"gemini-*"}},
	})

	t.Run("built-in check attached a profile", func(t *testing.T) {
		ctx, c := requestContext("config-inline", "k-codex", map[string]string{"source": "authorization", accessprofile.MetadataKey: `["claude-*"]`})
		allowsExactly(t, "attached", accessprofile.FromRequest(ctx, cfg), []string{"claude-opus"}, []string{"gpt-5", "gemini-2.5-pro"})
		allowsExactly(t, "attached via gin", accessprofile.FromGin(c, cfg), []string{"claude-opus"}, []string{"gpt-5"})
	})
	t.Run("attached metadata that does not decode allows no model", func(t *testing.T) {
		ctx, _ := requestContext("config-inline", "k-codex", map[string]string{accessprofile.MetadataKey: `not json`})
		if p := accessprofile.FromRequest(ctx, cfg); p.Allows("gpt-5") || p.Unrestricted() {
			t.Error("undecodable attached profile must allow no model")
		}
	})
	t.Run("built-in check attached none", func(t *testing.T) {
		ctx, c := requestContext("config-inline", "k-codex", map[string]string{"source": "authorization"})
		allowsExactly(t, "by key", accessprofile.FromRequest(ctx, cfg), []string{"gpt-5"}, []string{"gemini-2.5-pro"})
		allowsExactly(t, "by key via gin", accessprofile.FromGin(c, cfg), []string{"gpt-5"}, []string{"gemini-2.5-pro"})
		ctx, _ = requestContext("config-inline", "k-free", nil)
		allowsExactly(t, "unbound key", accessprofile.FromRequest(ctx, cfg), []string{"gemini-2.5-pro"}, []string{"gpt-5"})
	})
	t.Run("another provider cannot select a profile", func(t *testing.T) {
		ctx, c := requestContext("plugin:acme:keys", "k-codex", map[string]string{accessprofile.MetadataKey: `["*"]`})
		allowsExactly(t, "plugin", accessprofile.FromRequest(ctx, cfg), []string{"gemini-2.5-pro"}, []string{"gpt-5", "claude-opus"})
		allowsExactly(t, "plugin via gin", accessprofile.FromGin(c, cfg), []string{"gemini-2.5-pro"}, []string{"gpt-5"})
	})
	t.Run("unauthenticated request", func(t *testing.T) {
		ctx, _ := requestContext("", "", nil)
		allowsExactly(t, "anonymous", accessprofile.FromRequest(ctx, cfg), []string{"gemini-2.5-pro"}, []string{"gpt-5"})
		allowsExactly(t, "no context", accessprofile.FromRequest(context.Background(), cfg), []string{"gemini-2.5-pro"}, []string{"gpt-5"})
		if !accessprofile.FromRequest(ctx, nil).Unrestricted() {
			t.Error("no snapshot means no profiles")
		}
	})
	t.Run("request context without gin", func(t *testing.T) {
		ctx := usage.WithAccessProvider(usage.WithAPIKey(context.Background(), "k-codex"), "config-inline")
		allowsExactly(t, "no gin", accessprofile.FromRequest(ctx, cfg), []string{"gpt-5"}, []string{"gemini-2.5-pro"})
	})
}

func TestMetadataValueRoundTrips(t *testing.T) {
	set := accessprofile.For(snapshot([]string{"k", "k-none"}, map[string]config.AccessProfile{
		"p":    {APIKeys: []string{"k"}, Models: []string{" GPT-* ", "team/x"}},
		"none": {APIKeys: []string{"k-none"}, Models: nil},
	}))
	if got := set.ForKey("k").MetadataValue(); got != `["gpt-*","team/x"]` {
		t.Errorf("metadata value = %s", got)
	}
	if got := set.ForKey("k-none").MetadataValue(); got != `[]` {
		t.Errorf("empty profile metadata value = %s", got)
	}
	if got := set.ForKey("unbound").MetadataValue(); got != `["*"]` {
		t.Errorf("built-in default metadata value = %s", got)
	}
}
