package config

// DefaultAccessProfileName is the reserved name of the access profile applied to
// every caller that no other profile binds, including unauthenticated callers.
// Any profile name equal to it after trimming and case folding is the default profile.
const DefaultAccessProfileName = "default"

// AccessProfile lists the public model names its callers may see in model catalogs.
//
// A profile is selected by the client API key that authenticated the request. Every
// caller has exactly one profile: the one that names its key, or the default profile.
// The built-in default profile allows every model, so a config without profiles
// behaves exactly as a config written before profiles existed.
//
// Validity rules. A config that breaks any of them is rejected as a whole: the
// server refuses to start with it, and a live reload keeps the previous config.
//
//   - A profile name must not be blank.
//   - At most one profile may be the default profile.
//   - The default profile must not list API keys.
//   - Every other profile must list at least one API key.
//   - An API key listed by a profile must also be a client API key (access.api-keys).
//   - An API key must not be listed by more than one profile.
//   - API key and model pattern entries must not be blank.
//
// Error messages identify an API key by its profile and position, never by its value.
type AccessProfile struct {
	// APIKeys are the client API keys bound to this profile. Entries are trimmed
	// and compared exactly, the same way client API keys are.
	APIKeys []string `yaml:"api-keys,omitempty" json:"api-keys,omitempty"`

	// Models are the patterns of public model names this profile allows. A pattern
	// is compared against the full public model name, credential prefix included
	// (for example "team/gpt-5"), ignoring case. '*' matches any run of characters,
	// including none, and may appear anywhere and more than once. An absent or
	// empty list allows no model.
	Models []string `yaml:"models" json:"models"`
}
