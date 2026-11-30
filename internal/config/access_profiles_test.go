package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// Values that must never appear in a message about the profiles block.
var accessProfileSecrets = []string{"sk-secret-alpha", "sk-secret-beta", "gpt-secret-one", "gpt-secret-two"}

const accessProfileClientKeys = "[sk-secret-alpha, sk-secret-beta]"

// nestedProfilesConfig writes block as access.profiles, beside the client keys.
func nestedProfilesConfig(block string) string {
	return "access:\n  api-keys: " + accessProfileClientKeys + "\n  profiles: " + block + "\n"
}

// flatProfilesConfig writes block as the flat access-profiles setting.
func flatProfilesConfig(block string) string {
	return "api-keys: " + accessProfileClientKeys + "\naccess-profiles: " + block + "\n"
}

var accessProfileLayouts = map[string]func(string) string{
	"nested": nestedProfilesConfig,
	"flat":   flatProfilesConfig,
}

// captureConfigLogs records standard logger entries at info level and above.
func captureConfigLogs(t *testing.T) *logtest.Hook {
	t.Helper()
	logger := log.StandardLogger()
	previousHooks := logger.ReplaceHooks(make(log.LevelHooks))
	previousLevel := logger.GetLevel()
	hook := logtest.NewLocal(logger)
	logger.SetLevel(log.InfoLevel)
	t.Cleanup(func() {
		logger.ReplaceHooks(previousHooks)
		logger.SetLevel(previousLevel)
	})
	return hook
}

func assertNoProfileSecrets(t *testing.T, text string) {
	t.Helper()
	for _, secret := range accessProfileSecrets {
		if strings.Contains(text, secret) {
			t.Fatalf("message %q quotes the value %q", text, secret)
		}
	}
}

func entriesContaining(hook *logtest.Hook, substr string) []*log.Entry {
	var out []*log.Entry
	for _, entry := range hook.AllEntries() {
		if strings.Contains(entry.Message, substr) {
			out = append(out, entry)
		}
	}
	return out
}

func TestAccessProfilesRejected(t *testing.T) {
	cases := []struct {
		name  string
		block string
		want  string
	}{
		{"null block", "~", "must not be null"},
		{"empty block", "{}", "at least one profile"},
		{"block not a mapping", "[gpt-secret-one]", "must be a mapping"},
		{"blank name", `{"  ": {models: [gpt-secret-one]}}`, "profile 1"},
		{"non-string name", `{123: {models: [gpt-secret-one]}}`, "profile 1"},
		{"names equal after folding", `{Codex: {models: [gpt-secret-one]}, " codex ": {models: [gpt-secret-two]}}`, "same name"},
		{"profile not a mapping", `{codex: [gpt-secret-one]}`, `"codex"`},
		{"profile null", `{codex: ~}`, `"codex"`},
		{"unknown field", `{codex: {models: [gpt-secret-one], sk-secret-beta: x}}`, "field 2"},
		{"api-keys scalar", `{codex: {api-keys: sk-secret-alpha, models: [gpt-secret-one]}}`, "api-keys"},
		{"models scalar", `{codex: {models: gpt-secret-one}}`, "models"},
		{"models null", `{codex: {models: ~}}`, "models"},
		{"api-keys blank entry", `{codex: {api-keys: [sk-secret-alpha, "  "]}}`, "entry 2"},
		{"api-keys non-string entry", `{codex: {api-keys: [sk-secret-alpha, true]}}`, "entry 2"},
		{"models blank entry", `{codex: {models: [gpt-secret-one, ""]}}`, "entry 2"},
		{"models non-string entry", `{codex: {models: [gpt-secret-one, {a: gpt-secret-two}]}}`, "entry 2"},
		{"default lists keys", `{DeFault: {api-keys: [sk-secret-alpha], models: [gpt-secret-one]}}`, "default"},
		{"key in two profiles", `{a: {api-keys: [sk-secret-alpha]}, b: {api-keys: [" sk-secret-alpha "]}}`, "more than one profile"},
	}
	for layout, build := range accessProfileLayouts {
		for _, tc := range cases {
			t.Run(layout+"/"+tc.name, func(t *testing.T) {
				_, err := ParseConfigBytes([]byte(build(tc.block)))
				if err == nil {
					t.Fatalf("ParseConfigBytes() accepted %s", tc.name)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %q does not contain %q", err, tc.want)
				}
				assertNoProfileSecrets(t, err.Error())
			})
		}
	}
}

func TestAccessProfilesRejectBothSpellings(t *testing.T) {
	raw := "api-keys: " + accessProfileClientKeys + "\n" +
		"access-profiles: {a: {models: [gpt-secret-one]}}\n" +
		"access:\n  profiles: {a: {models: [gpt-secret-one]}}\n"
	_, err := ParseConfigBytes([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("ParseConfigBytes() error = %v, want a both-spellings error", err)
	}
	assertNoProfileSecrets(t, err.Error())
}

func TestAccessProfilesRejectedOnOptionalLoad(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if errWrite := os.WriteFile(configPath, []byte(flatProfilesConfig("~")), 0o600); errWrite != nil {
		t.Fatalf("os.WriteFile() error = %v", errWrite)
	}
	if _, errLoad := LoadConfigOptional(configPath, true); errLoad == nil {
		t.Fatal("LoadConfigOptional(optional) accepted a null profiles block")
	}
}

func TestAccessProfilesValidLoads(t *testing.T) {
	cases := []struct {
		name  string
		block string
		want  map[string]AccessProfile
	}{
		{"empty model list", `{codex: {api-keys: [sk-secret-alpha], models: []}}`,
			map[string]AccessProfile{"codex": {APIKeys: []string{"sk-secret-alpha"}, Models: []string{}}}},
		{"default with empty model list", `{default: {models: []}}`,
			map[string]AccessProfile{"default": {Models: []string{}}}},
		{"unknown keys only", `{codex: {api-keys: [sk-unknown-one], models: [gpt-secret-one]}}`,
			map[string]AccessProfile{"codex": {APIKeys: []string{"sk-unknown-one"}, Models: []string{"gpt-secret-one"}}}},
		{"model list through alias", `{a: {api-keys: [sk-secret-alpha], models: &m [gpt-secret-one]}, b: {models: *m}}`,
			map[string]AccessProfile{
				"a": {APIKeys: []string{"sk-secret-alpha"}, Models: []string{"gpt-secret-one"}},
				"b": {Models: []string{"gpt-secret-one"}},
			}},
		{"name and key kept as written", `{" Codex ": {api-keys: [" sk-secret-alpha "], models: [GPT-Secret-One]}}`,
			map[string]AccessProfile{" Codex ": {APIKeys: []string{" sk-secret-alpha "}, Models: []string{"GPT-Secret-One"}}}},
	}
	for layout, build := range accessProfileLayouts {
		for _, tc := range cases {
			t.Run(layout+"/"+tc.name, func(t *testing.T) {
				cfg, err := ParseConfigBytes([]byte(build(tc.block)))
				if err != nil {
					t.Fatalf("ParseConfigBytes() error = %v", err)
				}
				if !reflect.DeepEqual(cfg.AccessProfiles, tc.want) {
					t.Fatalf("AccessProfiles = %#v, want %#v", cfg.AccessProfiles, tc.want)
				}
			})
		}
	}
}

func TestAccessProfilesThroughMergeKey(t *testing.T) {
	want := map[string]AccessProfile{"codex": {APIKeys: []string{"sk-secret-alpha"}, Models: []string{"gpt-secret-one"}}}
	raws := map[string]string{
		"nested": "access:\n  api-keys: " + accessProfileClientKeys + "\n  <<: {profiles: {codex: {api-keys: [sk-secret-alpha], models: [gpt-secret-one]}}}\n",
		"flat":   "api-keys: " + accessProfileClientKeys + "\n<<: {access-profiles: {codex: {api-keys: [sk-secret-alpha], models: [gpt-secret-one]}}}\n",
	}
	for layout, raw := range raws {
		t.Run(layout, func(t *testing.T) {
			cfg, err := ParseConfigBytes([]byte(raw))
			if err != nil {
				t.Fatalf("ParseConfigBytes() error = %v", err)
			}
			if !reflect.DeepEqual(cfg.AccessProfiles, want) {
				t.Fatalf("AccessProfiles = %#v, want %#v", cfg.AccessProfiles, want)
			}
		})
	}
}

func TestAccessProfilesMergedBothSpellingsRejected(t *testing.T) {
	raw := "api-keys: " + accessProfileClientKeys + "\n" +
		"access-profiles: {a: {models: [gpt-secret-one]}}\n" +
		"access:\n  <<: {profiles: {a: {models: [gpt-secret-one]}}}\n"
	if _, err := ParseConfigBytes([]byte(raw)); err == nil {
		t.Fatal("ParseConfigBytes() accepted both spellings supplied through a merge key")
	}
}

func TestAccessProfilesMissingBlock(t *testing.T) {
	hook := captureConfigLogs(t)
	for _, raw := range []string{"port: 8317\n", "access:\n  api-keys: [sk-secret-alpha]\n", "api-keys: [sk-secret-alpha]\n"} {
		cfg, err := ParseConfigBytes([]byte(raw))
		if err != nil {
			t.Fatalf("ParseConfigBytes(%q) error = %v", raw, err)
		}
		if cfg.AccessProfiles != nil {
			t.Fatalf("AccessProfiles = %#v, want nil", cfg.AccessProfiles)
		}
	}
	if entries := entriesContaining(hook, "access profile"); len(entries) != 0 {
		t.Fatalf("logged %q without profiles", entries[0].Message)
	}
}

func TestAccessProfilesUnknownKeyWarns(t *testing.T) {
	for layout, build := range accessProfileLayouts {
		t.Run(layout, func(t *testing.T) {
			hook := captureConfigLogs(t)
			raw := build(`{codex: {api-keys: [sk-secret-alpha, sk-secret-gamma-unknown], models: [gpt-secret-one]}}`)
			if _, err := ParseConfigBytes([]byte(raw)); err != nil {
				t.Fatalf("ParseConfigBytes() error = %v", err)
			}
			warnings := entriesContaining(hook, "not a client API key")
			if len(warnings) != 1 {
				t.Fatalf("got %d warnings, want 1: %v", len(warnings), hook.AllEntries())
			}
			entry := warnings[0]
			if entry.Level != log.WarnLevel || !strings.Contains(entry.Message, `"codex"`) || !strings.Contains(entry.Message, "entry 2") {
				t.Fatalf("warning = %q at %s, want profile and position", entry.Message, entry.Level)
			}
			if strings.Contains(entry.Message, "sk-secret-gamma-unknown") {
				t.Fatalf("warning %q quotes the key", entry.Message)
			}
			assertNoProfileSecrets(t, entry.Message)
		})
	}
}

func TestAccessUnknownSettingWarns(t *testing.T) {
	hook := captureConfigLogs(t)
	raw := "access:\n  api-keys: [sk-secret-alpha]\n  profile: {codex: {models: [gpt-secret-one]}}\n  sk-secret-misplaced: true\n"
	cfg, err := ParseConfigBytes([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfigBytes() error = %v", err)
	}
	if cfg.AccessProfiles != nil {
		t.Fatalf("AccessProfiles = %#v, want nil for a misspelled block", cfg.AccessProfiles)
	}
	warnings := entriesContaining(hook, "not a known setting")
	want := []string{
		"access: setting 2 is not a known setting and is ignored; known settings are api-keys and profiles",
		"access: setting 3 is not a known setting and is ignored; known settings are api-keys and profiles",
	}
	if len(warnings) != len(want) {
		t.Fatalf("warnings = %v, want %d", hook.AllEntries(), len(want))
	}
	for i, warning := range warnings {
		if warning.Level != log.WarnLevel || warning.Message != want[i] {
			t.Fatalf("warning %d = %q at %s, want %q", i, warning.Message, warning.Level, want[i])
		}
		if strings.Contains(warning.Message, "profile:") || strings.Contains(warning.Message, "access.profile") || strings.Contains(warning.Message, "misplaced") {
			t.Fatalf("warning %q prints the setting's name", warning.Message)
		}
		assertNoProfileSecrets(t, warning.Message)
	}
	if entries := entriesContaining(hook, "access profiles loaded"); len(entries) != 0 {
		t.Fatal("logged the visibility line for a misspelled block")
	}
}

func TestAccessProfilesVisibilityLine(t *testing.T) {
	cases := []struct {
		name  string
		block string
		want  string
	}{
		{"built-in default", `{codex: {api-keys: [sk-secret-alpha], models: [gpt-secret-one]}}`,
			"access profiles loaded: 1 profiles bind 1 of 2 client API keys; the default profile allows every model"},
		{"star default", `{codex: {api-keys: [sk-secret-alpha, sk-secret-beta]}, " DEFAULT ": {models: [gpt-secret-one, "**"]}}`,
			"access profiles loaded: 2 profiles bind 2 of 2 client API keys; the default profile allows every model"},
		{"closed default", `{codex: {api-keys: [sk-secret-alpha]}, default: {models: []}}`,
			"access profiles loaded: 2 profiles bind 1 of 2 client API keys; the default profile does not allow every model"},
	}
	for layout, build := range accessProfileLayouts {
		for _, tc := range cases {
			t.Run(layout+"/"+tc.name, func(t *testing.T) {
				hook := captureConfigLogs(t)
				if _, err := ParseConfigBytes([]byte(build(tc.block))); err != nil {
					t.Fatalf("ParseConfigBytes() error = %v", err)
				}
				lines := entriesContaining(hook, "access profiles loaded")
				if len(lines) != 1 {
					t.Fatalf("got %d visibility lines, want 1: %v", len(lines), hook.AllEntries())
				}
				if lines[0].Message != tc.want || lines[0].Level != log.InfoLevel {
					t.Fatalf("visibility line = %q at %s, want %q", lines[0].Message, lines[0].Level, tc.want)
				}
			})
		}
	}
}

func TestAccessProfilesLegacyFile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	raw := "port: 8317\napi-keys:\n  - sk-secret-alpha\n  - sk-secret-beta\naccess-profiles:\n  codex:\n    api-keys: [sk-secret-alpha]\n    models: [gpt-secret-one]\n  default:\n    models: []\n"
	if errWrite := os.WriteFile(configPath, []byte(raw), 0o600); errWrite != nil {
		t.Fatalf("os.WriteFile() error = %v", errWrite)
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	want := map[string]AccessProfile{
		"codex":   {APIKeys: []string{"sk-secret-alpha"}, Models: []string{"gpt-secret-one"}},
		"default": {Models: []string{}},
	}
	if !reflect.DeepEqual(cfg.AccessProfiles, want) {
		t.Fatalf("AccessProfiles = %#v, want %#v", cfg.AccessProfiles, want)
	}
	if !reflect.DeepEqual(cfg.APIKeys, []string{"sk-secret-alpha", "sk-secret-beta"}) {
		t.Fatalf("APIKeys = %#v", cfg.APIKeys)
	}
}

func TestAccessProfilesSaveRoundTrip(t *testing.T) {
	block := "{\" Codex \": {api-keys: [sk-secret-alpha], models: [GPT-Secret-One]}, default: {models: []}, open: {api-keys: [sk-secret-beta]}}"
	want := map[string]AccessProfile{
		" Codex ": {APIKeys: []string{"sk-secret-alpha"}, Models: []string{"GPT-Secret-One"}},
		"default": {Models: []string{}},
		"open":    {APIKeys: []string{"sk-secret-beta"}},
	}
	for layout, build := range accessProfileLayouts {
		t.Run(layout, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			if errWrite := os.WriteFile(configPath, []byte("port: 8317\n"+build(block)), 0o600); errWrite != nil {
				t.Fatalf("os.WriteFile() error = %v", errWrite)
			}
			first, err := LoadConfig(configPath)
			if err != nil {
				t.Fatalf("LoadConfig() error = %v", err)
			}
			if !equalAccessProfiles(first.AccessProfiles, want) {
				t.Fatalf("first load AccessProfiles = %#v, want %#v", first.AccessProfiles, want)
			}
			if errSave := SaveConfigPreserveComments(configPath, first); errSave != nil {
				t.Fatalf("SaveConfigPreserveComments() error = %v", errSave)
			}
			second, err := LoadConfig(configPath)
			if err != nil {
				saved, _ := os.ReadFile(configPath)
				t.Fatalf("LoadConfig() after save error = %v\n%s", err, saved)
			}
			if !equalAccessProfiles(second.AccessProfiles, first.AccessProfiles) {
				saved, _ := os.ReadFile(configPath)
				t.Fatalf("reloaded AccessProfiles = %#v, want %#v\n%s", second.AccessProfiles, first.AccessProfiles, saved)
			}
			if len(second.AccessProfiles["default"].Models) != 0 {
				t.Fatalf("default profile models = %#v, want empty", second.AccessProfiles["default"].Models)
			}
		})
	}
}

// equalAccessProfiles treats an absent list and an empty list as the same, as the
// contract does: both allow no model.
func equalAccessProfiles(a, b map[string]AccessProfile) bool {
	if len(a) != len(b) {
		return false
	}
	for name, profile := range a {
		other, ok := b[name]
		if !ok || !equalStringLists(profile.APIKeys, other.APIKeys) || !equalStringLists(profile.Models, other.Models) {
			return false
		}
	}
	return true
}

func equalStringLists(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func TestNoAccessProfilesDecodeUnchanged(t *testing.T) {
	raw := []byte("port: 8317\napi-keys: [sk-secret-alpha]\n")
	cfg, err := ParseConfigBytes(raw)
	if err != nil {
		t.Fatalf("ParseConfigBytes() error = %v", err)
	}
	if cfg.AccessProfiles != nil {
		t.Fatalf("AccessProfiles = %#v, want nil", cfg.AccessProfiles)
	}
	again, err := ParseConfigBytes(raw)
	if err != nil {
		t.Fatalf("ParseConfigBytes() error = %v", err)
	}
	if !reflect.DeepEqual(cfg, again) {
		t.Fatal("decoding the same config twice gave different results")
	}
}

func TestAccessProfilesLogOnLoadNotOnValidation(t *testing.T) {
	raw := "port: 8317\naccess:\n  api-keys: " + accessProfileClientKeys + "\n  extra: true\n" +
		"  profiles: {codex: {api-keys: [sk-secret-alpha, sk-secret-gamma-unknown], models: [gpt-secret-one]}}\n"
	lines := []string{"not a known setting", "not a client API key", "access profiles loaded"}
	expectEach := func(t *testing.T, hook *logtest.Hook, label string, want int) {
		t.Helper()
		for _, line := range lines {
			if got := len(entriesContaining(hook, line)); got != want {
				t.Errorf("%s: logged %q %d times, want %d: %v", label, line, got, want, hook.AllEntries())
			}
		}
	}

	hook := captureConfigLogs(t)
	if errVerify := VerifyConfigBytesForUpload([]byte(raw)); errVerify != nil {
		t.Fatalf("VerifyConfigBytesForUpload() error = %v", errVerify)
	}
	prepared, errPrepare := PrepareConfigBytesForUploadWithOptional([]byte(raw), false)
	if errPrepare != nil {
		t.Fatalf("PrepareConfigBytesForUploadWithOptional() error = %v", errPrepare)
	}
	if !IsPreparedConfigFromSeed([]byte(raw), prepared) {
		t.Fatal("IsPreparedConfigFromSeed() = false")
	}
	if _, _, errEnsure := EnsureServerIDInConfigBytes([]byte(raw)); errEnsure != nil {
		t.Fatalf("EnsureServerIDInConfigBytes() error = %v", errEnsure)
	}
	expectEach(t, hook, "validating bytes", 0)

	hook.Reset()
	if _, errParse := ParseConfigBytes([]byte(raw)); errParse != nil {
		t.Fatalf("ParseConfigBytes() error = %v", errParse)
	}
	expectEach(t, hook, "parsing bytes for use", 1)

	// The file has no server ID, so loading it rewrites the file.
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if errWrite := os.WriteFile(configPath, []byte(raw), 0o600); errWrite != nil {
		t.Fatalf("os.WriteFile() error = %v", errWrite)
	}
	hook.Reset()
	if _, errLoad := LoadConfig(configPath); errLoad != nil {
		t.Fatalf("LoadConfig() error = %v", errLoad)
	}
	rewritten, errRead := os.ReadFile(configPath)
	if errRead != nil {
		t.Fatalf("os.ReadFile() error = %v", errRead)
	}
	if string(rewritten) == raw {
		t.Fatal("LoadConfig() did not rewrite the file; the test no longer covers that path")
	}
	expectEach(t, hook, "loading a file that is rewritten", 1)

	hook.Reset()
	if _, errUpload := PrepareConfigFileForUploadWithOptional(configPath, false); errUpload != nil {
		t.Fatalf("PrepareConfigFileForUploadWithOptional() error = %v", errUpload)
	}
	expectEach(t, hook, "preparing a file for upload", 0)
}
