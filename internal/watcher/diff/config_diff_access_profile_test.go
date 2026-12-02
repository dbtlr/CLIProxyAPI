package diff

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func accessProfileDiffConfig(key, pattern string) *config.Config {
	return &config.Config{SDKConfig: sdkconfig.SDKConfig{
		AccessProfiles: map[string]config.AccessProfile{
			"team": {APIKeys: []string{key}, Models: []string{pattern}},
		},
	}}
}

func TestBuildConfigChangeDetailsRedactsAccessProfiles(t *testing.T) {
	oldCfg := accessProfileDiffConfig("sk-old-secret-key", "gpt-*")
	newCfg := accessProfileDiffConfig("sk-new-secret-key", "claude-*")

	changes := BuildConfigChangeDetails(oldCfg, newCfg)
	var profileLines []string
	for _, change := range changes {
		if strings.Contains(change, "access-profiles") {
			profileLines = append(profileLines, change)
		}
		for _, secret := range []string{"sk-old-secret-key", "sk-new-secret-key", "gpt-*", "claude-*"} {
			if strings.Contains(change, secret) {
				t.Errorf("change %q leaks %q", change, secret)
			}
		}
	}
	if len(profileLines) != 1 || profileLines[0] != "access-profiles: updated (redacted)" {
		t.Errorf("access profile lines = %q, want exactly the redacted line", profileLines)
	}

	unchanged := BuildConfigChangeDetails(oldCfg, accessProfileDiffConfig("sk-old-secret-key", "gpt-*"))
	for _, change := range unchanged {
		if strings.Contains(change, "access-profiles") {
			t.Errorf("unchanged profiles reported %q", change)
		}
	}
}
