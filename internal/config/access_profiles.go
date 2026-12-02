package config

import (
	"fmt"
	"slices"
	"strings"

	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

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
// that gives its position and lists the known settings. The warning does not
// print the setting's name, which could be a secret written in the wrong place.
// A misspelled "profiles" is such a setting.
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

const (
	accessProfilesFlatKey = "access-profiles"
	accessSectionKey      = "access"
	accessProfilesKey     = "profiles"
	accessAPIKeysKey      = "api-keys"
	accessProfileModels   = "models"
)

// accessSettings are the settings the server knows under access.
var accessSettings = []string{accessAPIKeysKey, accessProfilesKey}

// accessProfileEntry is one profile of the block as the decoder sees it.
type accessProfileEntry struct {
	name    string
	profile *yaml.Node
}

// accessProfilesBlock returns the profiles block of a document whose aliases, merge
// keys and key encodings are already resolved, or nil when it has none. It rejects a
// document that writes the block under both spellings.
func accessProfilesBlock(root *yaml.Node) (*yaml.Node, error) {
	flat := mappingValue(root, accessProfilesFlatKey)
	nested := mappingValue(mappingValue(root, accessSectionKey), accessProfilesKey)
	if flat != nil && nested != nil {
		return nil, fmt.Errorf("access profiles are written as both access.profiles and access-profiles; keep one")
	}
	if nested != nil {
		return nested, nil
	}
	return flat, nil
}

// mappingValue returns the value of a string key in a mapping, or nil.
func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if k := mapping.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func isYAMLString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && (node.ShortTag() == "!!str" || node.ShortTag() == "!!binary")
}

func isDefaultAccessProfileName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), DefaultAccessProfileName)
}

// validateAccessProfilesNode checks the "Errors" rules of AccessProfile on the
// config document before it is decoded. Messages name profiles and positions only.
// The startup validation rejects a broken profiles block even in optional mode.
func validateAccessProfilesNode(node *yaml.Node) error {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	block, err := accessProfilesBlock(expandConfigAliases(node))
	if err != nil || block == nil {
		return err
	}
	if block.ShortTag() == "!!null" {
		return fmt.Errorf("access profiles must not be null; remove the block to use no profiles")
	}
	if block.Kind != yaml.MappingNode {
		return fmt.Errorf("access profiles must be a mapping of profile names to profiles")
	}
	if len(block.Content) == 0 {
		return fmt.Errorf("access profiles must list at least one profile; remove the block to use no profiles")
	}
	var profiles []accessProfileEntry
	for i := 0; i+1 < len(block.Content); i += 2 {
		position := i/2 + 1
		key := block.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || strings.TrimSpace(key.Value) == "" {
			return fmt.Errorf("access profile %d: the name must be a string that is not blank", position)
		}
		for _, previous := range profiles {
			if strings.EqualFold(strings.TrimSpace(previous.name), strings.TrimSpace(key.Value)) {
				return fmt.Errorf("access profiles %q and %q have the same name", previous.name, key.Value)
			}
		}
		if errProfile := validateAccessProfileNode(key.Value, block.Content[i+1]); errProfile != nil {
			return errProfile
		}
		profiles = append(profiles, accessProfileEntry{name: key.Value, profile: block.Content[i+1]})
	}
	owners := make(map[string]string)
	for _, entry := range profiles {
		keys := mappingValue(entry.profile, accessAPIKeysKey)
		if keys == nil {
			continue
		}
		if isDefaultAccessProfileName(entry.name) && len(keys.Content) > 0 {
			return fmt.Errorf("access profile %q is the default profile and must not list api-keys", entry.name)
		}
		for index, item := range keys.Content {
			apiKey := strings.TrimSpace(configScalarString(item))
			if owner, ok := owners[apiKey]; ok && owner != entry.name {
				return fmt.Errorf("access profile %q api-keys entry %d is already listed by access profile %q; a key may be listed by no more than one profile", entry.name, index+1, owner)
			}
			owners[apiKey] = entry.name
		}
	}
	return nil
}

// validateAccessProfileNode checks that one profile holds only lists of strings.
func validateAccessProfileNode(name string, profile *yaml.Node) error {
	if profile.Kind != yaml.MappingNode {
		return fmt.Errorf("access profile %q must be a mapping with api-keys and models", name)
	}
	for i := 0; i+1 < len(profile.Content); i += 2 {
		field := profile.Content[i]
		if field.Kind != yaml.ScalarNode || (field.Value != accessAPIKeysKey && field.Value != accessProfileModels) {
			return fmt.Errorf("access profile %q field %d is not api-keys or models", name, i/2+1)
		}
		list := profile.Content[i+1]
		if list.Kind != yaml.SequenceNode {
			return fmt.Errorf("access profile %q %s must be a list of strings", name, field.Value)
		}
		for index, item := range list.Content {
			if !isYAMLString(item) || strings.TrimSpace(configScalarString(item)) == "" {
				return fmt.Errorf("access profile %q %s entry %d must be a string that is not blank", name, field.Value, index+1)
			}
		}
	}
	return nil
}

// logAccessProfiles logs the "Warnings" and "Visibility" lines of AccessProfile for
// a config document that passed validateAccessProfilesNode. clientKeys are the
// client API keys the document decoded to.
func logAccessProfiles(node *yaml.Node, clientKeys []string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	root := expandConfigAliases(node)
	if access := mappingValue(root, accessSectionKey); access != nil && access.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(access.Content); i += 2 {
			if !slices.Contains(accessSettings, access.Content[i].Value) {
				log.Warnf("access: setting %d is not a known setting and is ignored; known settings are %s", i/2+1, strings.Join(accessSettings, " and "))
			}
		}
	}
	block, err := accessProfilesBlock(root)
	if err != nil || block == nil || block.Kind != yaml.MappingNode {
		return
	}
	known := make(map[string]bool, len(clientKeys))
	for _, key := range clientKeys {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			known[trimmed] = true
		}
	}
	bound := make(map[string]bool)
	defaultAllowsAll := true
	for i := 0; i+1 < len(block.Content); i += 2 {
		name, profile := block.Content[i].Value, block.Content[i+1]
		if isDefaultAccessProfileName(name) {
			defaultAllowsAll = false
			if models := mappingValue(profile, accessProfileModels); models != nil {
				for _, item := range models.Content {
					if pattern := strings.TrimSpace(configScalarString(item)); strings.Trim(pattern, "*") == "" {
						defaultAllowsAll = true
					}
				}
			}
		}
		keys := mappingValue(profile, accessAPIKeysKey)
		if keys == nil {
			continue
		}
		for index, item := range keys.Content {
			apiKey := strings.TrimSpace(configScalarString(item))
			if !known[apiKey] {
				log.Warnf("access profile %q api-keys entry %d is not a client API key (access.api-keys) and is ignored", name, index+1)
				continue
			}
			bound[apiKey] = true
		}
	}
	defaultScope := "allows every model"
	if !defaultAllowsAll {
		defaultScope = "does not allow every model"
	}
	log.Infof("access profiles loaded: %d profiles bind %d of %d client API keys; the default profile %s", len(block.Content)/2, len(bound), len(known), defaultScope)
}
