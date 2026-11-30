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
// start with it, and a live reload keeps the previous config. The rules are checked
// on the config document before it is decoded, so a malformed block is reported by
// these rules and never by a decoder message. No message quotes an API key, a model
// pattern, or any other value from the block: it names the profile and the position
// of the entry.
//
//   - The block is written under one spelling only: access.profiles, or the flat
//     access-profiles, never both.
//   - The access section holds only settings the server knows.
//   - The block is a mapping from profile name to profile. A missing or null block
//     means no profiles.
//   - A profile name is a string that is not blank, and no two names are the same.
//   - A profile is a mapping that holds only api-keys and models.
//   - api-keys and models, where present, are sequences of strings that are not blank.
//   - The default profile does not list API keys.
//   - An API key is not listed by more than one profile.
//
// # Warnings
//
// An API key a profile lists that is not a client API key (access.api-keys) is
// ignored, with a warning that names the profile and the position of the entry.
// Removing a key from the client API keys therefore revokes it at once, whether or
// not a profile still lists it. A profile left with no client API key binds no
// caller.
//
// # Visibility
//
// When a config with profiles is loaded, the server logs how many profiles bind how
// many of the client API keys, and whether the default profile allows every model.
// A block misspelled outside the access section, such as a mistyped flat setting
// name, is not a known setting and is not detected. The line is logged only when
// profiles were loaded, so its absence shows that such a block was not read.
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
	// anywhere and more than once. A profile with the pattern "*" allows every
	// model. An absent or empty list allows no model.
	Models []string `yaml:"models" json:"models"`
}
