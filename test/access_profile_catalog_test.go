package test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api"
	claudemodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/claude/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	e2eGPTModel    = "ap-e2e-gpt-5"
	e2eGPTMini     = "ap-e2e-gpt-5-mini"
	e2eClaudeModel = "claude-ap-e2e-opus"
)

var e2eModels = []string{e2eGPTModel, e2eGPTMini, e2eClaudeModel}

func registerE2EModels(t *testing.T) {
	t.Helper()
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient("access-profile-e2e-codex", "codex", []*registry.ModelInfo{
		{ID: e2eGPTModel, Object: "model", OwnedBy: "openai", DisplayName: "AP GPT 5"},
		{ID: e2eGPTMini, Object: "model", OwnedBy: "openai", DisplayName: "AP GPT 5 mini"},
	})
	modelRegistry.RegisterClient("access-profile-e2e-claude", "claude", []*registry.ModelInfo{
		{ID: e2eClaudeModel, Object: "model", OwnedBy: "anthropic", DisplayName: "AP Claude Opus"},
	})
	t.Cleanup(func() {
		modelRegistry.UnregisterClient("access-profile-e2e-codex")
		modelRegistry.UnregisterClient("access-profile-e2e-claude")
	})
}

func newProfileServer(t *testing.T, profiles map[string]config.AccessProfile) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	cfg := &config.Config{SDKConfig: config.SDKConfig{
		APIKeys:        []string{"k-gpt", "k-claude", "k-free"},
		AccessProfiles: profiles,
	}}
	cfg.AuthDir = filepath.Join(dir, "auth")
	server := api.NewServer(cfg, auth.NewManager(nil, nil, nil), sdkaccess.NewManager(), filepath.Join(dir, "config.yaml"))
	return server.Handler()
}

func twoProfiles() map[string]config.AccessProfile {
	return map[string]config.AccessProfile{
		"gpt":    {APIKeys: []string{"k-gpt"}, Models: []string{"AP-E2E-GPT-5"}},
		"claude": {APIKeys: []string{"k-claude"}, Models: []string{"claude-ap-*"}},
	}
}

func get(t *testing.T, handler http.Handler, path, key string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

// e2eNames returns the test models a catalog lists, in order, read from the member
// field of each entry of the array at path. A prefix is removed, and a Claude
// listing id decoded, before comparing.
func e2eNames(t *testing.T, rr *httptest.ResponseRecorder, path, field, prefix string) []string {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rr.Code, rr.Body.String())
	}
	names := []string{}
	ojson.GetBytes(rr.Body.Bytes(), path).ForEach(func(_, entry ojson.Result) bool {
		name := claudemodels.ResolveClaudeModelIDPrefix(entry.Get(field).String())
		if len(name) > len(prefix) && name[:len(prefix)] == prefix {
			name = name[len(prefix):]
		}
		if slices.Contains(e2eModels, name) {
			names = append(names, name)
		}
		return true
	})
	slices.Sort(names)
	return names
}

type catalogFormat struct {
	name    string
	path    string
	headers map[string]string
	list    string
	field   string
	prefix  string
}

var catalogFormats = []catalogFormat{
	{name: "openai", path: "/v1/models", list: "data", field: "id"},
	{name: "claude", path: "/v1/models", headers: map[string]string{"Anthropic-Version": "2023-06-01"}, list: "data", field: "id"},
	{name: "gemini", path: "/v1beta/models", list: "models", field: "name", prefix: "models/"},
	{name: "codex", path: "/v1/models?client_version=0.144.1", list: "models", field: "slug"},
	{name: "grok", path: "/v1/models", headers: map[string]string{"User-Agent": "grok-shell/1.0"}, list: "data", field: "id"},
}

func TestAccessProfilesNarrowEveryCatalogFormat(t *testing.T) {
	registerE2EModels(t)
	handler := newProfileServer(t, twoProfiles())

	for _, format := range catalogFormats {
		t.Run(format.name, func(t *testing.T) {
			gpt := e2eNames(t, get(t, handler, format.path, "k-gpt", format.headers), format.list, format.field, format.prefix)
			if !slices.Equal(gpt, []string{e2eGPTModel}) {
				t.Errorf("k-gpt sees %q", gpt)
			}
			claude := e2eNames(t, get(t, handler, format.path, "k-claude", format.headers), format.list, format.field, format.prefix)
			if !slices.Equal(claude, []string{e2eClaudeModel}) {
				t.Errorf("k-claude sees %q", claude)
			}
			free := e2eNames(t, get(t, handler, format.path, "k-free", format.headers), format.list, format.field, format.prefix)
			if !slices.Equal(free, []string{e2eGPTModel, e2eGPTMini, e2eClaudeModel}) {
				t.Errorf("a key in no profile sees %q", free)
			}
		})
	}

	claudeList := get(t, handler, "/v1/models", "k-claude", map[string]string{"Anthropic-Version": "2023-06-01"})
	if ojson.GetBytes(claudeList.Body.Bytes(), "first_id").String() != e2eClaudeModel || ojson.GetBytes(claudeList.Body.Bytes(), "last_id").String() != e2eClaudeModel {
		t.Errorf("claude first_id/last_id: %s", claudeList.Body.String())
	}
}

func TestAccessProfilesHideModelDetails(t *testing.T) {
	registerE2EModels(t)
	handler := newProfileServer(t, twoProfiles())

	missingOpenAI := get(t, handler, "/v1/models/ap-e2e-does-not-exist", "k-gpt", nil)
	hiddenOpenAI := get(t, handler, "/v1/models/"+e2eGPTMini, "k-gpt", nil)
	if hiddenOpenAI.Code != http.StatusNotFound || hiddenOpenAI.Body.String() != missingOpenAI.Body.String() {
		t.Errorf("hidden OpenAI detail: %d %s", hiddenOpenAI.Code, hiddenOpenAI.Body.String())
	}
	if rr := get(t, handler, "/v1/models/"+e2eClaudeModel, "k-gpt", nil); rr.Code != http.StatusNotFound {
		t.Errorf("model of another provider: %d %s", rr.Code, rr.Body.String())
	}
	if rr := get(t, handler, "/v1/models/"+e2eGPTModel, "k-gpt", nil); rr.Code != http.StatusOK || ojson.GetBytes(rr.Body.Bytes(), "id").String() != e2eGPTModel {
		t.Errorf("allowed OpenAI detail: %d %s", rr.Code, rr.Body.String())
	}

	missingGemini := get(t, handler, "/v1beta/models/ap-e2e-does-not-exist", "k-gpt", nil)
	hiddenGemini := get(t, handler, "/v1beta/models/"+e2eGPTMini, "k-gpt", nil)
	if hiddenGemini.Code != missingGemini.Code || hiddenGemini.Body.String() != missingGemini.Body.String() {
		t.Errorf("hidden Gemini detail: %d %s", hiddenGemini.Code, hiddenGemini.Body.String())
	}
	if rr := get(t, handler, "/v1beta/models/"+e2eGPTModel, "k-gpt", nil); rr.Code != http.StatusOK || ojson.GetBytes(rr.Body.Bytes(), "name").String() != "models/"+e2eGPTModel {
		t.Errorf("allowed Gemini detail: %d %s", rr.Code, rr.Body.String())
	}
}

func TestAccessProfilesRedefinedAndEmptyDefaults(t *testing.T) {
	registerE2EModels(t)
	profiles := twoProfiles()
	profiles["Default"] = config.AccessProfile{Models: []string{"ap-e2e-gpt-5-*"}}
	handler := newProfileServer(t, profiles)
	if got := e2eNames(t, get(t, handler, "/v1/models", "k-free", nil), "data", "id", ""); !slices.Equal(got, []string{e2eGPTMini}) {
		t.Errorf("a key in no profile sees the redefined default only, got %q", got)
	}

	profiles["Default"] = config.AccessProfile{Models: []string{}}
	handler = newProfileServer(t, profiles)
	rr := get(t, handler, "/v1/models", "k-free", nil)
	if rr.Code != http.StatusOK || ojson.GetBytes(rr.Body.Bytes(), "data").Raw != "[]" {
		t.Errorf("models: [] gives an empty catalog, got %d %s", rr.Code, rr.Body.String())
	}
}

func TestAccessProfilesAbsentLeaveCatalogsAsBuilt(t *testing.T) {
	registerE2EModels(t)
	handler := newProfileServer(t, nil)

	// The OpenAI list as the handler builds it without profiles.
	available := registry.GetGlobalRegistry().GetAvailableModels("openai")
	openAIData := make([]map[string]any, 0, len(available))
	for _, model := range available {
		entry := map[string]any{"id": model["id"], "object": model["object"]}
		if created, ok := model["created"]; ok {
			entry["created"] = created
		}
		if ownedBy, ok := model["owned_by"]; ok {
			entry["owned_by"] = ownedBy
		}
		openAIData = append(openAIData, entry)
	}
	wantOpenAI, errMarshal := json.Marshal(gin.H{"object": "list", "data": openAIData})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	if rr := get(t, handler, "/v1/models", "k-gpt", nil); rr.Body.String() != string(wantOpenAI) {
		t.Errorf("OpenAI list changed:\n got %s\nwant %s", rr.Body.String(), wantOpenAI)
	}

	wantClaude, errMarshal := json.Marshal(claudemodels.BuildResponse(registry.GetGlobalRegistry().GetAvailableModels("claude"), false))
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	if rr := get(t, handler, "/v1/models", "k-gpt", map[string]string{"Anthropic-Version": "2023-06-01"}); rr.Body.String() != string(wantClaude) {
		t.Errorf("Claude list changed:\n got %s\nwant %s", rr.Body.String(), wantClaude)
	}

	// Every other format is the same for a key with no profile on a config with
	// no profiles as for a caller whose profile allows everything.
	allowAll := newProfileServer(t, map[string]config.AccessProfile{"all": {APIKeys: []string{"k-gpt"}, Models: []string{"*"}}})
	for _, format := range catalogFormats {
		plain := get(t, handler, format.path, "k-gpt", format.headers)
		open := get(t, allowAll, format.path, "k-gpt", format.headers)
		if plain.Code != http.StatusOK || plain.Body.String() != open.Body.String() {
			t.Errorf("%s: responses differ:\n%s\n%s", format.name, plain.Body.String(), open.Body.String())
		}
	}
}
