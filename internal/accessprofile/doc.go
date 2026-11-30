// Package accessprofile resolves which access profile a caller has and applies it
// to model catalogs.
//
// # What a profile guarantees
//
// A caller whose profile does not allow a model does not get that model from a
// catalog the server builds. The model has no entry in a model list. A request for
// its detail is answered exactly as a request for a model that does not exist. The
// fields listed under "References" never name it.
//
// A caller whose profile is unrestricted receives each catalog byte for byte as it
// would have been produced without this package.
//
// # What it does not guarantee
//
//   - Refusing a request for a model outside the caller's profile is a separate check
//     and is not part of this package.
//   - Only the fields listed under "References" are examined for the names of other
//     models. Every other field of a kept entry, and every field beside the list, is
//     returned as written, including text that mentions a model and fields a plugin
//     adds.
//   - Response headers are not filtered.
//   - In the Gemini format a name is listed with a "models/" prefix, which is removed
//     before the name is compared. A model behind a credential prefix that is itself
//     named "models" is therefore compared without that prefix.
//   - In the Claude format a model whose name does not start with "claude-" is listed
//     under an encoded id. A model whose own name has the form of such an id is
//     treated as the model that id decodes to, the same way a request for it is.
//
// # Resolving a profile
//
//	func For(cfg *config.SDKConfig) *Set
//	func (s *Set) ForKey(apiKey string) Profile
//	func FromRequest(ctx context.Context, cfg *config.SDKConfig) Profile
//	func (p Profile) Unrestricted() bool
//	func (p Profile) Allows(model string) bool
//
// For returns the profiles of one config snapshot. It derives them from the snapshot
// it is given and keeps no process-wide current value.
//
// For does not assume the snapshot passed config validation, because a program that
// embeds the server can build one in code. Where the snapshot breaks a rule, For
// resolves towards less access: a key listed by more than one profile, a key listed
// by a profile whose name is blank, and a key listed by a profile whose name is the
// same as another's after trimming and case folding, resolve to a profile that allows
// no model. A profile entry naming a key that is not one of the snapshot's client API
// keys is ignored.
//
// ForKey maps a client API key to its profile within the snapshot. An empty key, and
// a key no profile lists, get the default profile. When the snapshot has no profile
// named default, the default is the built-in one, which is unrestricted.
//
// Unrestricted reports whether the profile has a pattern made only of '*'
// characters. Such a profile allows every model.
//
// Allows reports whether the profile allows a public model name. The name is compared
// in full, credential prefix included, ignoring case and surrounding space. Allows
// does not interpret thinking suffixes or any encoded form of a name: the caller
// passes the public name.
//
// # Authentication selects the profile
//
// When the config snapshot has profiles, the built-in client API key check resolves
// the caller's profile with ForKey on the same snapshot that accepted the key, and
// attaches the profile's patterns to the authentication result's metadata under
// MetadataKey. Authentication and profile therefore always come from one snapshot,
// including while a reload is being applied. When the snapshot has no profiles the
// check attaches nothing, so authentication metadata is exactly what it was before
// profiles existed.
//
// FromRequest returns the profile for a request:
//
//  1. The built-in key check authenticated it and attached a profile: that profile.
//  2. The built-in key check authenticated it and attached none: the result of
//     For(cfg).ForKey for the request's key.
//  3. Otherwise, for a request that was not authenticated or that another access
//     provider authenticated: the default profile of cfg.
//
// MetadataKey is "access-profile-models". Its value is the profile's patterns as a
// JSON array of strings. Metadata under MetadataKey is honored only for the built-in
// key check: another access provider cannot select a profile by setting it. The
// metadata is visible to plugins that receive authentication metadata.
//
// The built-in key check is identified by the provider name the access manager
// reports for it. A plugin cannot use that name. A program that embeds the server
// and registers its own provider under that name is trusted as the built-in check.
//
// The built-in key check is registered once for the whole process. Servers embedded
// in one process therefore share client API keys, as they did before profiles
// existed, and share the profiles attached with them.
//
// Profiles bind callers only where the built-in key check authenticates them. Where
// another access provider authenticates every request, every caller gets the default
// profile.
//
// Rule 2 reads cfg, which during a reload may be older or newer than the snapshot
// that accepted the key. A path that authenticates with the built-in key check should
// carry the attached profile so that rule 1 applies. On a connection that
// authenticates each turn, the profile is the one attached by the most recent
// successful authentication, and a turn that is not authenticated again keeps it.
//
// # Filtering a catalog
//
//	func FilterCatalog(p Profile, sourceFormat string, body []byte) ([]byte, error)
//
// FilterCatalog removes what p does not allow from a serialized catalog and returns
// the result. If p is unrestricted it returns body unchanged and does not parse it.
// Otherwise:
//
//   - body must be a JSON object. "data" and "models", where present, must be arrays,
//     and at least one must be present. If not, FilterCatalog returns an error and no
//     body. The caller must answer with an error, never with the unfiltered catalog.
//     A body that holds "data", "models", "first_id" or "last_id" more than once,
//     or under a name that differs only by case, is an error too.
//   - Entries are read from those arrays and keep their order.
//   - An entry's listed name is its "id", else its "slug", else its "name". Its public
//     name is the listed name, except that when sourceFormat is "gemini" a leading
//     "models/" is removed, and when sourceFormat is "claude" an "id" in the encoded
//     listing form is decoded the way a request for that id is decoded.
//   - An entry is removed when its public name cannot be determined, when p does not
//     allow it, or when another entry in the same catalog has the same public name.
//     Two entries with one name cannot be told apart, so neither is shown.
//   - An entry that has more than one member whose name, ignoring case, is the same
//     one of "id", "slug" or "name" is removed, because readers that ignore case
//     would not agree on its name.
//   - "first_id" and "last_id", where present beside the list, are set to the listed
//     name of the first and last kept entry, or to an empty string when none is kept.
//
// # References
//
// Some catalogs name one model inside another model's entry. In a kept entry:
//
//   - MuseCode: the member "background_agent_model" of "metadata"."muse-code" is
//     removed unless it is a string naming a model p allows. The builder leaves the
//     member out when it has no model to name.
//   - Codex: "upgrade" and "auto_review_model_override" are set to null unless the
//     value is a string naming a model p allows. A value of any other shape is set to
//     null too, because its shape is not known here, so a restricted caller may lose
//     an upgrade hint for a model it is allowed to use.
//
// An entry in which one of these members, or a member on the path to it, appears
// more than once or under a name that differs only by case is removed.
//
// # Where it applies
//
// Every surface that tells a client which models exist applies the caller's profile:
//
//   - The shared model list writer applies it after any plugin has rewritten the
//     catalog and before a single model's detail is selected from it.
//   - A handler that writes a catalog or a model's detail without that writer applies
//     it itself. Today these are the two Gemini model detail handlers, the path the
//     MuseCode model list takes when no shared writer is set, and the exported
//     Responses model list handler, which no route in this repository mounts.
//   - The model list injected into Codex requests for spawning agents is filtered per
//     caller after its shared cache, in both its entries and its rendered text.
package accessprofile
