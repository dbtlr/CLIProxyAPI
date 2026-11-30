package accessprofile_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	claudemodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/claude/models"
	codexmodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/client/grokbuild"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/client/musecode"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func profileOf(patterns ...string) accessprofile.Profile {
	return accessprofile.For(snapshot([]string{"k"}, map[string]config.AccessProfile{
		"p": {APIKeys: []string{"k"}, Models: patterns},
	})).ForKey("k")
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return body
}

func mustFilter(t *testing.T, p accessprofile.Profile, format string, body []byte) []byte {
	t.Helper()
	out, err := accessprofile.FilterCatalog(p, format, body)
	if err != nil {
		t.Fatalf("FilterCatalog: %v\nbody: %s", err, body)
	}
	if !ojson.ValidBytes(out) {
		t.Fatalf("FilterCatalog returned invalid JSON: %s", out)
	}
	return out
}

// listedNames returns the member named field of each entry of the array at path.
func listedNames(body []byte, path, field string) []string {
	names := []string{}
	ojson.GetBytes(body, path).ForEach(func(_, entry ojson.Result) bool {
		names = append(names, entry.Get(field).String())
		return true
	})
	return names
}

func expectNames(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: names = %q, want %q", label, got, want)
	}
}

func TestFilterCatalogUnrestrictedReturnsBodyUnparsed(t *testing.T) {
	body := []byte(`not even json {"data":[{"id":"x"}]}`)
	out, err := accessprofile.FilterCatalog(profileOf("*"), "openai", body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if &out[0] != &body[0] || len(out) != len(body) {
		t.Error("an unrestricted profile must return the same byte slice")
	}
	out, err = accessprofile.FilterCatalog(accessprofile.For(nil).ForKey(""), "claude", body)
	if err != nil || string(out) != string(body) {
		t.Error("the built-in default must return the body unchanged")
	}
}

func TestFilterCatalogOpenAIList(t *testing.T) {
	body := mustMarshal(t, map[string]any{"object": "list", "data": []map[string]any{
		{"id": "gpt-5", "object": "model", "owned_by": "openai"},
		{"id": "claude-opus-4", "object": "model", "owned_by": "anthropic"},
		{"id": "team/gpt-5", "object": "model", "owned_by": "openai"},
	}})
	out := mustFilter(t, profileOf("gpt-*"), "openai", body)
	expectNames(t, "openai", listedNames(out, "data", "id"), []string{"gpt-5"})
	if ojson.GetBytes(out, "object").String() != "list" || ojson.GetBytes(out, "data.0.owned_by").String() != "openai" {
		t.Errorf("other fields must be kept: %s", out)
	}
	out = mustFilter(t, profileOf("team/*", "claude-*"), "openai", body)
	expectNames(t, "openai prefixed", listedNames(out, "data", "id"), []string{"claude-opus-4", "team/gpt-5"})
}

func TestFilterCatalogClaudeList(t *testing.T) {
	available := []map[string]any{
		{"id": "claude-opus-4", "display_name": "Claude Opus 4"},
		{"id": "gpt-5", "display_name": "GPT 5"},
		{"id": "gemini-2.5-pro", "display_name": "Gemini 2.5 Pro"},
		{"id": "claude-haiku-4", "display_name": "Claude Haiku 4"},
	}
	t.Run("listing encoding on", func(t *testing.T) {
		body := mustMarshal(t, claudemodels.BuildResponse(available, false))
		out := mustFilter(t, profileOf("gpt-5", "claude-haiku-*"), "claude", body)
		names := listedNames(out, "data", "id")
		wantGPT := claudemodels.EnsureClaudeModelIDPrefix("gpt-5")
		expectNames(t, "claude encoded", names, []string{"claude-haiku-4", wantGPT})
		if got := ojson.GetBytes(out, "first_id").String(); got != "claude-haiku-4" {
			t.Errorf("first_id = %q", got)
		}
		if got := ojson.GetBytes(out, "last_id").String(); got != wantGPT {
			t.Errorf("last_id = %q, want %q", got, wantGPT)
		}
		if ojson.GetBytes(out, "has_more").Type != ojson.False {
			t.Errorf("has_more must be kept: %s", out)
		}
	})
	t.Run("listing encoding off", func(t *testing.T) {
		body := mustMarshal(t, claudemodels.BuildResponse(available, true))
		out := mustFilter(t, profileOf("gpt-5", "claude-opus-*"), "claude", body)
		expectNames(t, "claude plain", listedNames(out, "data", "id"), []string{"claude-opus-4", "gpt-5"})
		if ojson.GetBytes(out, "first_id").String() != "claude-opus-4" || ojson.GetBytes(out, "last_id").String() != "gpt-5" {
			t.Errorf("first_id/last_id not recomputed: %s", out)
		}
	})
	t.Run("nothing kept", func(t *testing.T) {
		body := mustMarshal(t, claudemodels.BuildResponse(available, false))
		out := mustFilter(t, profileOf(), "claude", body)
		expectNames(t, "claude empty", listedNames(out, "data", "id"), []string{})
		if !ojson.GetBytes(out, "first_id").Exists() || ojson.GetBytes(out, "first_id").String() != "" || ojson.GetBytes(out, "last_id").String() != "" {
			t.Errorf("first_id/last_id must be empty strings: %s", out)
		}
	})
	t.Run("encoded form only decodes in the claude format", func(t *testing.T) {
		encoded := claudemodels.EnsureClaudeModelIDPrefix("gpt-5")
		body := []byte(`{"data":[{"id":"` + encoded + `"}]}`)
		expectNames(t, "claude decodes", listedNames(mustFilter(t, profileOf("gpt-5"), "claude", body), "data", "id"), []string{encoded})
		expectNames(t, "openai does not", listedNames(mustFilter(t, profileOf("gpt-5"), "openai", body), "data", "id"), []string{})
	})
}

func TestFilterCatalogGeminiList(t *testing.T) {
	body := []byte(`{"models":[{"name":"models/gemini-2.5-pro","displayName":"Gemini"},{"name":"models/gemini-2.5-flash"},{"name":"team/gemini-2.5-pro"},{"name":"models/models/x"}]}`)
	out := mustFilter(t, profileOf("gemini-2.5-pro", "team/*", "models/x"), "gemini", body)
	expectNames(t, "gemini", listedNames(out, "models", "name"), []string{"models/gemini-2.5-pro", "team/gemini-2.5-pro", "models/models/x"})
	out = mustFilter(t, profileOf("models/gemini-2.5-pro"), "gemini", body)
	expectNames(t, "gemini prefix removed before compare", listedNames(out, "models", "name"), []string{})
}

func TestFilterCatalogCodexClientCatalog(t *testing.T) {
	available := []map[string]any{
		{"id": "gpt-5", "object": "model"},
		{"id": "gpt-5-codex", "object": "model"},
		{"id": "claude-opus-4", "object": "model"},
	}
	body, err := codexmodels.MarshalCompact(codexmodels.BuildResponseForClient(available, nil, false, ""))
	if err != nil {
		t.Fatalf("marshal codex catalog: %v", err)
	}
	all := listedNames(body, "models", "slug")
	if len(all) != 3 {
		t.Fatalf("fixture catalog has %d entries: %q", len(all), all)
	}
	out := mustFilter(t, profileOf("gpt-5*"), "openai", body)
	got := listedNames(out, "models", "slug")
	slices.Sort(got)
	expectNames(t, "codex", got, []string{"gpt-5", "gpt-5-codex"})
}

func TestFilterCatalogCodexReferences(t *testing.T) {
	body := []byte(`{"models":[` +
		`{"slug":"gpt-5","upgrade":"gpt-5.1","auto_review_model_override":"hidden-model"},` +
		`{"slug":"gpt-5.1","upgrade":{"model":"gpt-5.1"},"auto_review_model_override":null},` +
		`{"slug":"gpt-5.2","upgrade":"GPT-5.1 "}` +
		`]}`)
	out := mustFilter(t, profileOf("gpt-5*"), "openai", body)
	if got := ojson.GetBytes(out, "models.0.upgrade").String(); got != "gpt-5.1" {
		t.Errorf("allowed upgrade must be kept, got %q", got)
	}
	if ojson.GetBytes(out, "models.0.auto_review_model_override").Type != ojson.Null {
		t.Errorf("hidden auto review override must be null: %s", out)
	}
	if ojson.GetBytes(out, "models.1.upgrade").Type != ojson.Null {
		t.Errorf("an upgrade of unknown shape must be null: %s", out)
	}
	if ojson.GetBytes(out, "models.2.upgrade").String() != "GPT-5.1 " {
		t.Errorf("an allowed name is kept as written: %s", out)
	}
	if ojson.GetBytes(out, "models.2.auto_review_model_override").Exists() {
		t.Errorf("an absent reference stays absent: %s", out)
	}
	out = mustFilter(t, profileOf("gpt-5"), "openai", body)
	if !strings.Contains(string(out), `"upgrade":null`) || ojson.GetBytes(out, "models.0.upgrade").Type != ojson.Null {
		t.Errorf("an upgrade to a hidden model must be null: %s", out)
	}
}

func TestFilterCatalogGrokShellList(t *testing.T) {
	body := mustMarshal(t, grokbuild.BuildResponse([]grokbuild.ModelInfo{
		{ID: "grok-4", DisplayName: "Grok 4"},
		{ID: "gpt-5", DisplayName: "gpt-5"},
	}))
	out := mustFilter(t, profileOf("grok-*"), "openai", body)
	expectNames(t, "grok", listedNames(out, "data", "id"), []string{"grok-4"})
	if ojson.GetBytes(out, "data.0.name").String() != "Grok 4" {
		t.Errorf("display name must be kept: %s", out)
	}
}

func TestFilterCatalogMuseCodeList(t *testing.T) {
	body, err := musecode.MarshalCompact(musecode.BuildModelsResponse([]musecode.ModelInput{
		{ID: "muse-wonder-1", OwnedBy: "muse"},
		{ID: "muse-spark-1.3", OwnedBy: "muse"},
		{ID: "gpt-5", OwnedBy: "openai"},
	}))
	if err != nil {
		t.Fatalf("marshal muse code catalog: %v", err)
	}
	backgroundPath := `metadata.muse-code.background_agent_model`
	wonderIndex := slices.Index(listedNames(body, "data", "id"), "muse-wonder-1")
	if wonderIndex < 0 || ojson.GetBytes(body, "data."+itoa(wonderIndex)+"."+backgroundPath).String() != "muse-spark-1.3" {
		t.Fatalf("fixture must name a background agent model: %s", body)
	}

	out := mustFilter(t, profileOf("muse-*"), "openai", body)
	names := listedNames(out, "data", "id")
	if slices.Contains(names, "gpt-5") || !slices.Contains(names, "muse-wonder-1") {
		t.Fatalf("muse code names: %q", names)
	}
	index := slices.Index(names, "muse-wonder-1")
	if ojson.GetBytes(out, "data."+itoa(index)+"."+backgroundPath).String() != "muse-spark-1.3" {
		t.Errorf("an allowed background agent model is kept: %s", out)
	}

	out = mustFilter(t, profileOf("muse-wonder-*"), "openai", body)
	if got := listedNames(out, "data", "id"); !slices.Equal(got, []string{"muse-wonder-1"}) {
		t.Fatalf("muse code names: %q", got)
	}
	if ojson.GetBytes(out, "data.0.metadata.muse-code").Get("background_agent_model").Exists() {
		t.Errorf("a hidden background agent model must be removed: %s", out)
	}
	if !ojson.GetBytes(out, "data.0.metadata.muse-code.family").Exists() {
		t.Errorf("other metadata must be kept: %s", out)
	}

	odd := []byte(`{"data":[{"id":"muse-wonder-1","metadata":{"muse-code":{"background_agent_model":7}}}]}`)
	out = mustFilter(t, profileOf("*-*"), "openai", odd)
	if ojson.GetBytes(out, "data.0.metadata.muse-code").Get("background_agent_model").Exists() {
		t.Errorf("a background agent model that is not a string must be removed: %s", out)
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func TestFilterCatalogErrors(t *testing.T) {
	for name, body := range map[string]string{
		"not json":           `nope`,
		"truncated":          `{"data":[`,
		"array":              `[{"id":"gpt-5"}]`,
		"string":             `"x"`,
		"no list":            `{"object":"list"}`,
		"data not array":     `{"data":{"id":"gpt-5"}}`,
		"models not array":   `{"data":[],"models":"gpt-5"}`,
		"data null":          `{"data":null}`,
		"duplicate data":     `{"data":[],"data":[{"id":"gpt-5"}]}`,
		"case variant data":  `{"data":[],"Data":[{"id":"gpt-5"}]}`,
		"case variant model": `{"Models":[{"id":"gpt-5"}]}`,
		"empty":              ``,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := accessprofile.FilterCatalog(profileOf("gpt-*"), "openai", []byte(body))
			if err == nil {
				t.Fatalf("expected an error, got body %s", out)
			}
			if out != nil {
				t.Errorf("an error must come with no body, got %s", out)
			}
		})
	}
}

func TestFilterCatalogEntryRules(t *testing.T) {
	body := []byte(`{"object":"list","data":[` +
		`{"object":"model"},` + // no name
		`"gpt-5",` + // not an object
		`{"id":""},` + // blank name
		`{"id":5,"slug":"gpt-5"},` + // id that is not a string
		`{"id":"gpt-5-dup"},{"id":"gpt-5-dup","owned_by":"other"},` + // one public name twice
		`{"id":"gpt-5-case","ID":"hidden"},` + // id and ID
		`{"slug":"gpt-5-slug","SLUG":"gpt-5-other"},` + // slug and SLUG
		`{"ID":"gpt-5-upper"},` + // the only id member written in another case
		`{"slug":"gpt-5-slug-only","name":"Display"},` + // slug before name
		`{"name":"gpt-5-name-only"},` +
		`{"id":"gpt-5","slug":"ignored","name":"GPT 5"}` +
		`],"models":[{"slug":"gpt-5-dup"}],"first_id":"x","last_id":"y"}`)
	out := mustFilter(t, profileOf("gpt-*"), "openai", body)
	var kept []string
	ojson.GetBytes(out, "data").ForEach(func(_, entry ojson.Result) bool {
		kept = append(kept, entry.Raw)
		return true
	})
	want := []string{`{"ID":"gpt-5-upper"}`, `{"slug":"gpt-5-slug-only","name":"Display"}`, `{"name":"gpt-5-name-only"}`, `{"id":"gpt-5","slug":"ignored","name":"GPT 5"}`}
	if !slices.Equal(kept, want) {
		t.Errorf("kept entries:\n got %q\nwant %q", kept, want)
	}
	if got := ojson.GetBytes(out, "models").Raw; got != `[]` {
		t.Errorf("a name shared across data and models is removed from both: %s", got)
	}
	if ojson.GetBytes(out, "first_id").String() != "gpt-5-upper" || ojson.GetBytes(out, "last_id").String() != "gpt-5" {
		t.Errorf("first_id/last_id: %s", out)
	}
}

func TestFilterCatalogFirstAndLastSpanBothLists(t *testing.T) {
	body := []byte(`{"data":[{"id":"gpt-a"},{"id":"hidden"}],"models":[{"slug":"gpt-b"}],"last_id":"hidden"}`)
	out := mustFilter(t, profileOf("gpt-*"), "openai", body)
	if ojson.GetBytes(out, "last_id").String() != "gpt-b" {
		t.Errorf("last_id: %s", out)
	}
	if ojson.GetBytes(out, "first_id").Exists() {
		t.Errorf("first_id is only set where present: %s", out)
	}
}

func TestFilterCatalogRemovesEntryWithAmbiguousReference(t *testing.T) {
	for name, entry := range map[string]string{
		"duplicate upgrade":        `{"slug":"gpt-5","upgrade":null,"upgrade":"hidden-model"}`,
		"case variant upgrade":     `{"slug":"gpt-5","Upgrade":"hidden-model"}`,
		"case variant auto review": `{"slug":"gpt-5","AUTO_REVIEW_MODEL_OVERRIDE":"hidden-model"}`,
		"duplicate background":     `{"id":"gpt-5","metadata":{"muse-code":{"background_agent_model":null,"background_agent_model":"hidden-model"}}}`,
		"case variant background":  `{"id":"gpt-5","metadata":{"muse-code":{"Background_Agent_Model":"hidden-model"}}}`,
		"duplicate metadata":       `{"id":"gpt-5","metadata":{},"metadata":{"muse-code":{"background_agent_model":"hidden-model"}}}`,
		"case variant metadata":    `{"id":"gpt-5","Metadata":{"muse-code":{"background_agent_model":"hidden-model"}}}`,
		"duplicate muse-code":      `{"id":"gpt-5","metadata":{"muse-code":{},"muse-code":{"background_agent_model":"hidden-model"}}}`,
		"case variant muse-code":   `{"id":"gpt-5","metadata":{"MUSE-CODE":{"background_agent_model":"hidden-model"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := []byte(`{"data":[{"id":"gpt-kept"}, ` + entry + ` ],"last_id":"x"}`)
			out := mustFilter(t, profileOf("gpt-*"), "openai", body)
			if strings.Contains(string(out), "hidden-model") {
				t.Fatalf("hidden reference kept: %s", out)
			}
			expectNames(t, name, listedNames(out, "data", "id"), []string{"gpt-kept"})
			if ojson.GetBytes(out, "last_id").String() != "gpt-kept" {
				t.Errorf("last_id: %s", out)
			}
		})
	}
}

func TestFilterCatalogRemovesEntryWhoseNameIsNotAString(t *testing.T) {
	out, err := accessprofile.FilterCatalog(profileOf("*hidden*"), "openai", []byte(`{"data":[{"id":["hidden-model"]}]}`))
	if err != nil || string(out) != `{"data":[]}` {
		t.Fatalf("kept: %s %v", out, err)
	}
}
