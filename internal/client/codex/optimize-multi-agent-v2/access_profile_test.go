package multiagentv2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

const (
	agentProfileGPT    = "ap-agent-gpt-model"
	agentProfileClaude = "ap-agent-claude-model"
)

func agentProfileConfig() *config.Config {
	return &config.Config{SDKConfig: config.SDKConfig{
		APIKeys: []string{"k-gpt", "k-claude"},
		AccessProfiles: map[string]config.AccessProfile{
			"gpt":    {APIKeys: []string{"k-gpt"}, Models: []string{"ap-agent-gpt-*"}},
			"claude": {APIKeys: []string{"k-claude"}, Models: []string{"ap-agent-claude-*"}},
		},
		Client: config.ClientConfig{Codex: config.CodexClientConfig{OptimizeMultiAgentV2: true}},
	}}
}

func registerAgentProfileModels(t *testing.T) {
	t.Helper()
	const clientID = "access-profile-agent-models"
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(clientID, "openai", []*registry.ModelInfo{
		{ID: agentProfileGPT, Description: "GPT agent model."},
		{ID: agentProfileClaude, Description: "Claude agent model."},
	})
	t.Cleanup(func() { modelRegistry.UnregisterClient(clientID) })
}

const agentProfilePayload = `{"tools":[{"type":"namespace","name":"collaboration","tools":[{"type":"function","name":"spawn_agent","description":"Spawns an agent.","parameters":{"properties":{"message":{"type":"string","encrypted":true}}}}]}]}`

// callerContext is the request context of a caller the built-in key check accepted.
// With attach set, the gin context carries the profile the check attached.
func callerContext(cfg *config.Config, key string, attach bool) context.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
	c.Set("userApiKey", key)
	c.Set("accessProvider", "config-inline")
	if attach {
		c.Set("accessMetadata", map[string]string{accessprofile.MetadataKey: accessprofile.For(&cfg.SDKConfig).ForKey(key).MetadataValue()})
	}
	ctx := usage.WithAccessProvider(usage.WithAPIKey(c.Request.Context(), key), "config-inline")
	c.Request = c.Request.WithContext(ctx)
	return context.WithValue(ctx, "gin", c)
}

func spawnAgentDescription(payload []byte) string {
	return ojson.GetBytes(payload, "tools.0.tools.0.description").String()
}

func expectAgentList(t *testing.T, label, description, visible, hidden string) {
	t.Helper()
	if !strings.Contains(description, "`"+visible+"`") {
		t.Errorf("%s: description does not list %s: %q", label, visible, description)
	}
	if strings.Contains(description, hidden) {
		t.Errorf("%s: description names hidden model %s: %q", label, hidden, description)
	}
}

func TestSpawnAgentModelsAreFilteredPerCallerOnBothPaths(t *testing.T) {
	registerAgentProfileModels(t)
	cfg := agentProfileConfig()
	headers := http.Header{"User-Agent": []string{"codex_cli_rs/0.144.1"}}

	for _, attach := range []bool{true, false} {
		// Executor path: the profile is resolved from the request and the config.
		gptOut, _ := OptimizeCodexMultiAgentV2Request(callerContext(cfg, "k-gpt", attach), headers, []byte(agentProfilePayload), cfg)
		claudeOut, _ := OptimizeCodexMultiAgentV2Request(callerContext(cfg, "k-claude", attach), headers, []byte(agentProfilePayload), cfg)
		expectAgentList(t, "executor gpt", spawnAgentDescription(gptOut), agentProfileGPT, agentProfileClaude)
		expectAgentList(t, "executor claude", spawnAgentDescription(claudeOut), agentProfileClaude, agentProfileGPT)

		// Handler path: the boundary passes the caller's profile in.
		gptCtx := callerContext(cfg, "k-gpt", attach)
		gptOut, _ = PrepareCodexMultiAgentV2Tools(gptCtx, headers, []byte(agentProfilePayload), true, false, accessprofile.FromRequest(gptCtx, &cfg.SDKConfig))
		claudeCtx := callerContext(cfg, "k-claude", attach)
		claudeOut, _ = PrepareCodexMultiAgentV2Tools(claudeCtx, headers, []byte(agentProfilePayload), true, false, accessprofile.FromRequest(claudeCtx, &cfg.SDKConfig))
		expectAgentList(t, "handler gpt", spawnAgentDescription(gptOut), agentProfileGPT, agentProfileClaude)
		expectAgentList(t, "handler claude", spawnAgentDescription(claudeOut), agentProfileClaude, agentProfileGPT)
	}

	// The shared cache still holds every model after the filtered calls.
	models, markdown := codexSpawnAgentModelsAndMarkdownForRequest(context.Background(), nil, false)
	if !strings.Contains(markdown, agentProfileGPT) || !strings.Contains(markdown, agentProfileClaude) {
		t.Errorf("shared Markdown was narrowed: %q", markdown)
	}
	var ids []string
	for _, model := range models {
		ids = append(ids, model.id)
	}
	if !strings.Contains(strings.Join(ids, ","), agentProfileGPT) || !strings.Contains(strings.Join(ids, ","), agentProfileClaude) {
		t.Errorf("shared entries were narrowed: %q", ids)
	}
}

func TestSpawnAgentModelsForUnrestrictedProfileAreTheSharedList(t *testing.T) {
	registerAgentProfileModels(t)
	models, markdown := codexSpawnAgentModelsAndMarkdownForRequest(context.Background(), nil, false)
	gotModels, gotMarkdown := codexSpawnAgentModelsForProfile(accessprofile.For(nil).ForKey(""), models, markdown)
	if gotMarkdown != markdown || len(gotModels) != len(models) || (len(models) > 0 && &gotModels[0] != &models[0]) {
		t.Error("an unrestricted profile must get the shared list itself")
	}
	gotModels, gotMarkdown = codexSpawnAgentModelsForProfile(accessprofile.Profile{}, models, markdown)
	if len(gotModels) != 0 || gotMarkdown != "" {
		t.Errorf("a profile that allows no model gets no list: %d %q", len(gotModels), gotMarkdown)
	}
}
