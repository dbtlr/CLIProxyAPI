package configaccess

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// accessProfiles holds the access profiles of the snapshot that supplied a provider's
// keys, or a nil set when that snapshot has none.
type accessProfiles struct {
	profiles *accessprofile.Set
}

// withAccessProfiles attaches the access profiles of cfg to p when cfg has any.
func withAccessProfiles(p *provider, cfg *sdkconfig.SDKConfig) *provider {
	if len(cfg.AccessProfiles) > 0 {
		p.profiles = accessprofile.For(cfg)
	}
	return p
}

// withProfileMetadata adds the profile of key to the authentication metadata when the
// provider's snapshot has profiles, and returns metadata unchanged otherwise.
func (a accessProfiles) withProfileMetadata(key string, metadata map[string]string) map[string]string {
	if a.profiles != nil {
		metadata[accessprofile.MetadataKey] = a.profiles.ForKey(key).MetadataValue()
	}
	return metadata
}
