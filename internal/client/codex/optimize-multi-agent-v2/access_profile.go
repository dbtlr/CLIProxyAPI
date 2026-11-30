package multiagentv2

import "github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"

// codexSpawnAgentModelsForProfile narrows the shared spawn_agent model list to the
// models profile allows. It never changes the shared slice, and it renders the
// Markdown again from the narrowed list so the text cannot name a hidden model. An
// unrestricted profile gets the shared list and Markdown themselves.
func codexSpawnAgentModelsForProfile(profile accessprofile.Profile, models []codexSpawnAgentModel, markdown string) ([]codexSpawnAgentModel, string) {
	if profile.Unrestricted() {
		return models, markdown
	}
	allowed := make([]codexSpawnAgentModel, 0, len(models))
	for _, model := range models {
		if profile.Allows(model.id) {
			allowed = append(allowed, model)
		}
	}
	return allowed, formatCodexSpawnAgentModels(allowed)
}
