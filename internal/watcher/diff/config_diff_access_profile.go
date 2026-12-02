package diff

import (
	"reflect"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// appendAccessProfileChanges reports a change to the access profiles without their
// contents, which name client API keys.
func appendAccessProfileChanges(changes []string, oldCfg, newCfg *config.Config) []string {
	if !reflect.DeepEqual(oldCfg.AccessProfiles, newCfg.AccessProfiles) {
		changes = append(changes, "access-profiles: updated (redacted)")
	}
	return changes
}
