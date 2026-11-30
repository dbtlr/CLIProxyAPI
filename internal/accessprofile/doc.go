// Package accessprofile resolves which access profile a caller has and applies it
// to model catalogs.
//
// # What a profile guarantees
//
// A caller whose profile does not allow a model does not learn that model's name
// from a catalog the server builds. The model has no entry in a model list. A request
// for its detail is answered exactly as a request for a model that does not exist.
// No entry the caller does receive, and no field beside the list, holds a value
// equal to its name.
//
// A caller whose profile allows every model receives each catalog byte for byte as
// it would have been produced without this package.
//
// # What it does not guarantee
//
//   - Refusing a request for a model outside the caller's profile is a separate check
//     and is not part of this package.
//   - Free text is not searched. A description that mentions another model in a
//     sentence is returned as written.
//   - Response headers are not filtered. A plugin that puts model names in headers
//     discloses them.
//   - In the Gemini format a name is listed with a "models/" prefix. A credential
//     prefix that is itself named "models" cannot be told apart from it.
//
// # The caller
//
//	type Caller struct {
//		APIKey string // the key that authenticated the request, or empty
//		Native bool   // true when the built-in client API key list authenticated it
//	}
//
//	func CallerFromContext(ctx context.Context) Caller
//
// CallerFromContext reads the caller from a request context. A request that was not
// authenticated yields the zero Caller.
//
// # Resolving a profile
//
//	func For(cfg *config.SDKConfig) *Set
//	func (s *Set) Profile(caller Caller) Profile
//	func (p Profile) Unrestricted() bool
//	func (p Profile) Allows(model string) bool
//
// For returns the profiles of one config snapshot. It derives them from the snapshot
// it is given and keeps no process-wide current value, so two servers in one process
// do not share profiles and a reload takes effect when callers pass the new snapshot.
// For assumes the snapshot passed config validation.
//
// Profile maps a caller to its profile, by the first rule that applies:
//
//  1. The snapshot has no profiles: the built-in default, which allows every model.
//  2. The caller has no API key, or is not native: the default profile.
//  3. A profile lists the caller's key: that profile.
//  4. The key is one of the snapshot's client API keys: the default profile.
//  5. Otherwise: a profile that allows no model.
//
// Rule 5 covers a reload. Authentication and catalog building may briefly read
// different config snapshots, so a key can be accepted by one and unknown to the
// other. Such a caller is allowed nothing until both agree, which is never wider
// than either snapshot intends.
//
// Unrestricted reports whether the profile allows every model: it has the pattern
// "*". The built-in default is unrestricted.
//
// Allows reports whether the profile allows a public model name. The name is compared
// in full, credential prefix included, ignoring case and surrounding space. Allows
// does not interpret thinking suffixes or any encoded form of a name: the caller
// passes the name as catalogs list it.
//
// # Filtering a catalog
//
//	func FilterCatalog(p Profile, sourceFormat string, body []byte) ([]byte, error)
//
// FilterCatalog removes what p does not allow from a serialized catalog and returns
// the result. If p is unrestricted it returns body unchanged and does not parse it.
// Otherwise:
//
//   - Entries are read from the top-level "data" and "models" arrays, and keep their
//     order.
//   - An entry's listed name is its "id", else its "slug", else its "name". Its public
//     name is the listed name with a leading "models/" removed. When sourceFormat is
//     "claude", an "id" in the encoded listing form is decoded the way a request for
//     that id is decoded, and the decoded name is the public name.
//   - An entry is removed when its public name cannot be determined, when p does not
//     allow it, or when another entry in the same catalog has the same public name.
//     Two entries with one name cannot be told apart, so neither is shown.
//   - Inside an entry that is kept, an object member or array element whose value is
//     a string equal, ignoring case, to the listed or public name of a removed entry
//     is removed.
//   - Beside the list, "first_id" and "last_id" are set to the listed name of the
//     first and last kept entry, or to an empty string when none is kept. Any other
//     top-level string equal to the listed or public name of a removed entry is set
//     to an empty string.
//   - If body is not a JSON object, or holds neither array, FilterCatalog returns an
//     error and no body. The caller must answer with an error, never with the
//     unfiltered catalog.
//
// # Where it applies
//
// Every surface that tells a client which models exist applies the caller's profile:
// the shared model list writer, after any plugin has rewritten the catalog and before
// a single model's detail is selected from it; the Gemini model detail handler, which
// does not use that writer; and the model list injected into Codex requests for
// spawning agents, which is filtered per caller after its shared cache, in both its
// entries and its rendered text.
package accessprofile
