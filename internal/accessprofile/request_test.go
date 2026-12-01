package accessprofile_test

import (
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
)

func expectRefused(t *testing.T, p accessprofile.Profile, routed, body string, want bool) {
	t.Helper()
	reason, refused := p.Refuses(routed, []byte(body))
	if refused != want {
		t.Errorf("Refuses(%q, %s) = %v (%q), want %v", routed, body, refused, reason, want)
	}
	if refused && reason == "" {
		t.Errorf("Refuses(%q, %s): a refusal must give a reason", routed, body)
	}
}

func TestRefusesRoutedNameOutsideProfile(t *testing.T) {
	p := profileOf("gpt-5")
	expectRefused(t, p, "gpt-5", `{"model":"gpt-5"}`, false)
	expectRefused(t, p, "GPT-5", ``, false)
	expectRefused(t, p, "claude-opus", `{"model":"claude-opus"}`, true)
	expectRefused(t, p, "", `{}`, true)
}

func TestRefusesSecondaryNamesAsWritten(t *testing.T) {
	p := profileOf("gpt-5", "gpt-5-mini")
	allowed := []string{
		`{"models":["gpt-5","gpt-5-mini"]}`,
		`{"fallbacks":[{"model":"gpt-5-mini"},{"provider":"x"}]}`,
		`{"tools":[{"type":"image_generation","model":"gpt-5"},{"type":"function"}]}`,
		`{"input":[{"tools":[{"model":"gpt-5-mini"}]},{"role":"user","content":"hi"}]}`,
		`{"models":"not-an-array","tools":{"model":"other"},"input":"text"}`,
	}
	for _, body := range allowed {
		expectRefused(t, p, "gpt-5", body, false)
	}
	refused := []string{
		`{"models":["gpt-5","claude-opus"]}`,
		`{"fallbacks":[{"model":"gpt-5-mini"},{"model":"claude-opus"}]}`,
		`{"tools":[{"type":"image_generation","model":"gpt-image-2"}]}`,
		`{"input":[{"role":"user"},{"tools":[{"model":"claude-opus"}]}]}`,
		// A secondary name keeps its thinking suffix, because it is forwarded as written.
		`{"models":["gpt-5(high)"]}`,
	}
	for _, body := range refused {
		expectRefused(t, p, "gpt-5", body, true)
	}
}

func TestRefusesDuplicateOrCaseVariantMembers(t *testing.T) {
	p := profileOf("gpt-*")
	for _, body := range []string{
		`{"model":"gpt-5","model":"claude-opus"}`,
		`{"Model":"gpt-5"}`,
		`{"model":"gpt-5","MODEL":"claude-opus"}`,
		`{"agent":"a","agent":"b"}`,
		`{"Agent":"deep-research"}`,
		`{"models":["gpt-5"],"Models":["claude-opus"]}`,
		`{"fallbacks":[],"fallbacks":[{"model":"claude-opus"}]}`,
		`{"Tools":[{"model":"claude-opus"}]}`,
		`{"input":[],"INPUT":[]}`,
		`{"fallbacks":[{"model":"gpt-5","model":"claude-opus"}]}`,
		`{"tools":[{"Model":"claude-opus"}]}`,
		`{"input":[{"tools":[],"tools":[{"model":"claude-opus"}]}]}`,
		`{"input":[{"Tools":[{"model":"claude-opus"}]}]}`,
		`{"input":[{"tools":[{"model":"gpt-5","model":"claude-opus"}]}]}`,
	} {
		expectRefused(t, p, "gpt-5", body, true)
	}
	// Members the check does not read may repeat.
	expectRefused(t, p, "gpt-5", `{"model":"gpt-5","stream":true,"stream":false,"tools":[{"type":"function","name":"a","name":"b"}]}`, false)
}

func TestUnrestrictedProfileNeverRefuses(t *testing.T) {
	for _, p := range []accessprofile.Profile{profileOf("*"), accessprofile.For(nil).ForKey("")} {
		expectRefused(t, p, "anything", `{"model":"a","Model":"b","models":["c"],"tools":[{"model":"d"}]}`, false)
	}
}

func TestRefusesReadsOnlyAJSONObject(t *testing.T) {
	p := profileOf("gpt-5")
	expectRefused(t, p, "gpt-5", "--boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nclaude\r\n", false)
	expectRefused(t, p, "gpt-5", `["claude-opus"]`, false)
}

func TestAmbiguousFormValue(t *testing.T) {
	file := []*multipart.FileHeader{{Filename: "model.txt"}}
	cases := []struct {
		form *multipart.Form
		want bool
	}{
		{&multipart.Form{Value: map[string][]string{"model": {"gpt-image-2"}, "prompt": {"a", "b"}}}, false},
		{&multipart.Form{}, false},
		{nil, false},
		{&multipart.Form{Value: map[string][]string{"model": {"gpt-image-2", "other"}}}, true},
		{&multipart.Form{Value: map[string][]string{"Model": {"gpt-image-2"}}}, true},
		{&multipart.Form{Value: map[string][]string{"model": {"gpt-image-2"}, "MODEL": {"other"}}}, true},
		{&multipart.Form{Value: map[string][]string{"model": {"gpt-image-2"}}, File: map[string][]*multipart.FileHeader{"image": file}}, false},
		{&multipart.Form{Value: map[string][]string{"model": {"gpt-image-2"}}, File: map[string][]*multipart.FileHeader{"model": file}}, true},
		{&multipart.Form{Value: map[string][]string{"model": {"gpt-image-2"}}, File: map[string][]*multipart.FileHeader{"Model": file}}, true},
		{&multipart.Form{File: map[string][]*multipart.FileHeader{"model": file}}, true},
		{&multipart.Form{File: map[string][]*multipart.FileHeader{"MODEL": file}}, true},
	}
	for i, tc := range cases {
		if got := accessprofile.AmbiguousFormValue(tc.form, "model"); got != tc.want {
			t.Errorf("case %d: AmbiguousFormValue = %v, want %v", i, got, tc.want)
		}
	}
}

func TestFromAuthenticationFollowsTheRequestRules(t *testing.T) {
	cfg := snapshot([]string{"k-codex", "k-free"}, map[string]config.AccessProfile{
		"codex":   {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
		"default": {Models: []string{"gemini-*"}},
	})
	builtIn := sdkaccess.DefaultAccessProviderName
	allowsExactly(t, "attached", accessprofile.FromAuthentication(builtIn, "k-free", map[string]string{accessprofile.MetadataKey: `["claude-*"]`}, cfg),
		[]string{"claude-opus"}, []string{"gemini-pro", "gpt-5"})
	allowsExactly(t, "attached but undecodable", accessprofile.FromAuthentication(builtIn, "k-codex", map[string]string{accessprofile.MetadataKey: `{`}, cfg),
		nil, []string{"gpt-5", "gemini-pro"})
	allowsExactly(t, "looked up", accessprofile.FromAuthentication(builtIn, "k-codex", nil, cfg), []string{"gpt-5"}, []string{"gemini-pro"})
	allowsExactly(t, "other provider", accessprofile.FromAuthentication("plugin", "k-codex", map[string]string{accessprofile.MetadataKey: `["*"]`}, cfg),
		[]string{"gemini-pro"}, []string{"gpt-5"})
}

func serveGuarded(cfg *config.SDKConfig, metadata map[string]string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/guarded", func(c *gin.Context) {
		c.Set("userApiKey", "k-codex")
		c.Set("accessProvider", sdkaccess.DefaultAccessProviderName)
		if metadata != nil {
			c.Set("accessMetadata", metadata)
		}
	}, accessprofile.RefuseRestricted(func() *config.SDKConfig { return cfg }), func(c *gin.Context) {
		c.String(http.StatusOK, "served")
	})
	rr := httptest.NewRecorder()
	engine.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/guarded", nil))
	return rr
}

func TestRefuseRestrictedAnswersRouteResponse(t *testing.T) {
	cfg := snapshot([]string{"k-codex"}, map[string]config.AccessProfile{
		"codex": {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
	})
	for label, metadata := range map[string]map[string]string{
		"attached":  {accessprofile.MetadataKey: `["gpt-*"]`},
		"looked up": nil,
	} {
		rr := serveGuarded(cfg, metadata)
		want := `{"error":{"message":"this endpoint is not available for this API key","type":"permission_error","code":"access_profile_denied"}}`
		if rr.Code != http.StatusForbidden || rr.Body.String() != want {
			t.Errorf("%s: %d %s", label, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Errorf("%s: Content-Type = %q", label, got)
		}
	}
}

func TestRefuseRestrictedServesUnrestrictedCaller(t *testing.T) {
	for label, cfg := range map[string]*config.SDKConfig{
		"no profiles": snapshot([]string{"k-codex"}, nil),
		"allow all": snapshot([]string{"k-codex"}, map[string]config.AccessProfile{
			"all": {APIKeys: []string{"k-codex"}, Models: []string{"**"}},
		}),
	} {
		if rr := serveGuarded(cfg, nil); rr.Code != http.StatusOK || rr.Body.String() != "served" {
			t.Errorf("%s: %d %s", label, rr.Code, rr.Body.String())
		}
	}
}

func TestRequestModel(t *testing.T) {
	for body, want := range map[string]string{
		`{"model":"gpt-5","query":"x"}`: "gpt-5",
		`{"model":" gpt-5 "}`:           "gpt-5",
	} {
		if got, ok := accessprofile.RequestModel([]byte(body)); !ok || got != want {
			t.Errorf("RequestModel(%s) = %q, %v", body, got, ok)
		}
	}
	for _, body := range []string{
		`{"query":"x"}`, `{"model":""}`, `{"model":7}`, `{"model":"a","model":"b"}`, `{"Model":"a"}`, `not json`, `["a"]`,
	} {
		if got, ok := accessprofile.RequestModel([]byte(body)); ok {
			t.Errorf("RequestModel(%s) = %q, want no model", body, got)
		}
	}
}
