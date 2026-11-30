package config

// DefaultAccessProfileName is the reserved name of the access profile applied to
// every caller that no other profile binds, including unauthenticated callers.
const DefaultAccessProfileName = "default"

// AccessProfile lists the public model names its callers may see in model catalogs.
//
// A profile is selected by the client API key that authenticated the request. Every
// caller has exactly one profile: the one that names its key, or the default profile.
// The built-in default profile allows every model, so a config without profiles
// behaves exactly as a config written before profiles existed.
//
// # Names
//
// Profile names are trimmed and case folded before use, so "Codex" and "codex" are
// the same name and "Default" is the default profile.
//
// # Errors
//
// A config that breaks any rule below is rejected as a whole: the server refuses to
// start with it, and a live reload keeps the previous config.
//
// The rules are checked on the config document as the decoder sees it, after YAML
// aliases, merge keys and key encodings are resolved, and before the document is
// decoded into settings. A malformed block is therefore reported by these rules and
// not by a decoder message. No message from these rules quotes an API key, a model
// pattern, or any other value from the block: it names the profile and the position
// of the entry. A document that is not valid YAML is reported by the loader before
// these rules run.
//
//   - The block is written under one spelling only: access.profiles, or the flat
//     access-profiles, never both.
//   - A block that is present is a mapping with at least one profile. A missing block
//     means no profiles. A block that is null or empty is an error, so a block whose
//     profiles were all commented out cannot silently remove every restriction.
//   - A profile name is a string that is not blank, and no two names are the same.
//   - A profile is a mapping that holds only api-keys and models.
//   - api-keys and models, where present, are sequences of strings that are not blank.
//   - The default profile does not list API keys.
//   - An API key is not listed by more than one profile.
//
// # Warnings
//
// These are logged, and the config still loads.
//
// An API key a profile lists that is not a client API key (access.api-keys) is
// ignored, with a warning that names the profile and the position of the entry.
// Removing a key from the client API keys therefore revokes it at once, whether or
// not a profile still lists it. A profile left with no client API key binds no
// caller.
//
// A setting under access that the server does not know is ignored, with a warning
// that names the setting. A misspelled "profiles" is such a setting.
//
// # Visibility
//
// When a config with profiles is loaded, the server logs how many profiles bind how
// many of the client API keys, and whether the default profile allows every model.
// The line is logged only when profiles were loaded, so its absence shows that a
// misspelled block was not read. A flat setting name mistyped outside the access
// section is not a known setting and produces no warning. The line reports what the
// config binds. Profiles take effect only for callers the built-in client API key
// check authenticates, so it does not show whether another access provider is
// authenticating requests instead.
//
// # Saving
//
// Loading a config, saving it, and loading it again yields the same profiles,
// including a default profile with an empty model list.
type AccessProfile struct {
	// APIKeys are the client API keys bound to this profile. Entries are trimmed
	// and compared exactly, the same way client API keys are. A key repeated within
	// one profile counts once.
	APIKeys []string `yaml:"api-keys,omitempty" json:"api-keys,omitempty"`

	// Models are the patterns of public model names this profile allows. Patterns
	// are trimmed and case folded. A pattern is compared against the full public
	// model name, credential prefix included (for example "team/gpt-5"), ignoring
	// case. '*' matches any run of characters, including none, and may appear
	// anywhere and more than once. A pattern made only of '*' characters allows
	// every model. An absent or empty list allows no model.
	Models []string `yaml:"models" json:"models"`
}
