// Package accessprofile resolves which access profile a caller has and applies it
// to model catalogs.
//
// # What a profile guarantees
//
// A caller whose profile does not allow a model never learns that model's name from
// a model catalog: not from a list, not from a model detail response, and not from a
// field derived from the list such as a first or last identifier.
//
// A caller whose profile allows every model receives each catalog byte for byte as
// it would have been produced without this package.
//
// This package filters catalogs only. Refusing a request for a model outside the
// caller's profile is a separate check and is not part of this package's guarantee.
//
// # Resolving a profile
//
//	func For(cfg *config.SDKConfig) *Set
//	func (s *Set) Profile(apiKey string) Profile
//	func (p Profile) Name() string
//	func (p Profile) Unrestricted() bool
//	func (p Profile) Allows(model string) bool
//
// For returns the profiles of one config snapshot. It derives them from the snapshot
// it is given and keeps no process-wide current value, so two servers in one process
// do not share profiles and a reload takes effect when callers pass the new snapshot.
// A nil snapshot, or one without profiles, yields a Set whose default profile allows
// every model. For assumes the snapshot passed config validation.
//
// Profile maps a client API key to its profile. An empty key, a key bound to no
// profile, and a key that is not a client API key all get the default profile.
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
// FilterCatalog removes the entries p does not allow from a serialized catalog and
// returns the result.
//
//   - If p is unrestricted it returns body unchanged.
//   - Entries are read from the top-level "data" and "models" arrays.
//   - An entry's public model name is its "id", else its "slug", else its "name" with
//     a leading "models/" removed. When sourceFormat is "claude", an "id" in the
//     encoded listing form is decoded to the public name before it is compared.
//   - An entry whose name cannot be determined is removed.
//   - A top-level field that repeats a model name from the list is recomputed from
//     the filtered list, or removed when it has no value left to hold.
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
