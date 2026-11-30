package accessprofile

import (
	"context"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// MetadataKey is the authentication metadata key that carries the patterns of the
// profile the built-in client API key check selected, as a JSON array of strings.
const MetadataKey = "access-profile-models"

// Profile is the set of public model name patterns one caller may see. The zero
// Profile allows no model.
type Profile struct {
	// patterns are trimmed, case folded and never blank.
	patterns []string
}

// unrestrictedProfile is the built-in default used when a snapshot defines none.
var unrestrictedProfile = Profile{patterns: []string{"*"}}

// Set holds the profiles of one config snapshot.
type Set struct {
	defaultProfile Profile
	byKey          map[string]Profile
}

// For returns the profiles of the config snapshot cfg. It keeps no state beyond the
// returned Set, and it resolves a snapshot that breaks a rule towards less access.
func For(cfg *config.SDKConfig) *Set {
	set := &Set{defaultProfile: unrestrictedProfile}
	if cfg == nil || len(cfg.AccessProfiles) == 0 {
		return set
	}

	clientKeys := make(map[string]bool, len(cfg.APIKeys))
	for _, key := range cfg.APIKeys {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			clientKeys[trimmed] = true
		}
	}

	// A name shared by more than one profile after folding is ambiguous.
	nameCount := make(map[string]int, len(cfg.AccessProfiles))
	for name := range cfg.AccessProfiles {
		nameCount[foldName(name)]++
	}

	type owner struct {
		profile Profile
		owners  int
	}
	owners := make(map[string]*owner)
	defaultName := foldName(config.DefaultAccessProfileName)
	for name, entry := range cfg.AccessProfiles {
		folded := foldName(name)
		profile := profileFromPatterns(entry.Models)
		// A blank or duplicated name resolves each key it lists to no model.
		if folded == "" || nameCount[folded] > 1 {
			profile = Profile{}
		}
		if folded == defaultName {
			set.defaultProfile = profile
		}
		listed := make(map[string]bool, len(entry.APIKeys))
		for _, key := range entry.APIKeys {
			trimmed := strings.TrimSpace(key)
			if !clientKeys[trimmed] || listed[trimmed] {
				continue
			}
			listed[trimmed] = true
			if existing := owners[trimmed]; existing != nil {
				existing.owners++
				continue
			}
			owners[trimmed] = &owner{profile: profile, owners: 1}
		}
	}

	set.byKey = make(map[string]Profile, len(owners))
	for key, entry := range owners {
		if entry.owners > 1 {
			set.byKey[key] = Profile{}
			continue
		}
		set.byKey[key] = entry.profile
	}
	return set
}

// ForKey returns the profile of a client API key. An empty key, and a key no
// profile lists, get the default profile.
func (s *Set) ForKey(apiKey string) Profile {
	if s == nil {
		return unrestrictedProfile
	}
	if key := strings.TrimSpace(apiKey); key != "" {
		if profile, ok := s.byKey[key]; ok {
			return profile
		}
	}
	return s.defaultProfile
}

// FromRequest returns the profile for the request carried by ctx. See the package
// comment for the three rules it applies.
func FromRequest(ctx context.Context, cfg *config.SDKConfig) Profile {
	if ctx == nil {
		ctx = context.Background()
	}
	if !isBuiltInCheck(usage.AccessProviderFromContext(ctx)) {
		return For(cfg).ForKey("")
	}
	if attached, ok := attachedProfile(ctx); ok {
		return attached
	}
	return For(cfg).ForKey(usage.APIKeyFromContext(ctx))
}

// Unrestricted reports whether the profile has a pattern made only of '*'.
func (p Profile) Unrestricted() bool {
	for _, pattern := range p.patterns {
		if strings.Trim(pattern, "*") == "" {
			return true
		}
	}
	return false
}

// Allows reports whether the profile allows a public model name, compared in full
// and ignoring case and surrounding space.
func (p Profile) Allows(model string) bool {
	if p.Unrestricted() {
		return true
	}
	name := fold(strings.TrimSpace(model))
	for _, pattern := range p.patterns {
		if modelconfig.MatchExcludedModelPattern(pattern, name) {
			return true
		}
	}
	return false
}

// MetadataValue returns the profile's patterns as the JSON array of strings stored
// under MetadataKey.
func (p Profile) MetadataValue() string {
	patterns := p.patterns
	if patterns == nil {
		patterns = []string{}
	}
	encoded, err := json.Marshal(patterns)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// profileFromPatterns normalizes patterns and drops blank ones.
func profileFromPatterns(patterns []string) Profile {
	normalized := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			normalized = append(normalized, fold(trimmed))
		}
	}
	return Profile{patterns: normalized}
}

// isBuiltInCheck reports whether provider is the name the access manager reports
// for the built-in client API key check.
func isBuiltInCheck(provider string) bool {
	return strings.TrimSpace(provider) == sdkaccess.DefaultAccessProviderName
}

// attachedProfile returns the profile the built-in check attached to the
// authentication metadata held by the gin context in ctx. Metadata under
// MetadataKey that does not decode yields a profile that allows no model.
func attachedProfile(ctx context.Context) (Profile, bool) {
	ginCtx, ok := ctx.Value("gin").(*gin.Context)
	if !ok || ginCtx == nil {
		return Profile{}, false
	}
	raw, exists := ginCtx.Get("accessMetadata")
	if !exists {
		return Profile{}, false
	}
	metadata, ok := raw.(map[string]string)
	if !ok {
		return Profile{}, false
	}
	value, ok := metadata[MetadataKey]
	if !ok {
		return Profile{}, false
	}
	var patterns []string
	if errDecode := json.Unmarshal([]byte(value), &patterns); errDecode != nil {
		return Profile{}, true
	}
	return profileFromPatterns(patterns), true
}

// fold case folds s. Upper casing first maps characters such as the long s to the
// same letter strings.EqualFold treats them as.
func fold(s string) string {
	return strings.ToLower(strings.ToUpper(s))
}

func foldName(name string) string {
	return fold(strings.TrimSpace(name))
}
