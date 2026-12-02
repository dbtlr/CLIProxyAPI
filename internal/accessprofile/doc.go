// Package accessprofile resolves which access profile a caller has, applies it to
// model catalogs, and defines the request check that refuses a model outside it.
//
// # What a profile guarantees
//
// A caller whose profile does not allow a model does not get that model from a
// catalog the server builds. The model has no entry in a model list. A request for
// its detail is answered exactly as a request for a model that does not exist. The
// fields listed under "References" never name it.
//
// A caller whose profile does not allow a model cannot have the server call that
// model on its behalf, through any route a client API key can reach. The section
// "Refusing a request" says how, and lists what stays outside this guarantee.
//
// A caller whose profile is unrestricted receives each catalog byte for byte as it
// would have been produced without this package, and every request is handled as
// it would have been without the request check.
//
// # What it does not guarantee
//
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
//
// # Refusing a request
//
// The request check compares the model names a request selects with the caller's
// profile using Allows, and refuses the request when the profile does not allow one
// of them. A caller whose profile is unrestricted is never checked.
//
// The first name is the routed name: the model name the server routes the request
// on, which is the name a catalog lists for that model.
//
//   - It is the name after the route's own mapping of the requested name. An image
//     request without a model is checked as "gpt-image-2", a video request without a
//     model as the route's default, a Sora video name as "grok-imagine-video", a
//     speech request without a model, "tts-1" and the other speech aliases as
//     "grok-tts", and a Claude listing id as the name it decodes to. Every other name
//     is checked as the route passes it on. A route that accepts several names for
//     one model allows each of them exactly when the profile allows the model they
//     map to.
//   - A thinking suffix such as "(high)" is removed, unless the server routes the
//     request on a model registered under the full suffixed name, in which case the
//     full name is checked. A credential prefix is kept, unless the route's own
//     mapping removes it.
//   - On /v1beta/interactions, an "agent" name is checked as a model name. No catalog
//     lists agents, so a restricted caller can use an agent only when a pattern in its
//     profile names it.
//   - "auto" is checked on the model the server resolves it to, using the same
//     resolution the request is then routed on. "auto" is never resolved a second
//     time for the check. Where the server routes a request without resolving "auto",
//     the name is checked as written, so the request is allowed only when a pattern
//     in the profile matches the literal "auto".
//
// The other names are those the request body names in members the server forwards
// upstream, each checked exactly as written, thinking suffix included, because the
// server forwards them as written:
//
//   - each string in a top-level "models" array;
//   - the "model" of each entry of a top-level "fallbacks" array;
//   - the "model" of each tool in a top-level "tools" array, and in a "tools" array
//     of any entry of a top-level "input" array.
//
// The request body is the body as the server passes it to execution. On a Responses
// WebSocket that includes the input the server merges in from earlier turns, and a
// steering turn's body is the turn's own payload.
//
// For a restricted caller, a JSON request body in which the top-level "model", the
// top-level "agent", one of the members listed above, or a member on the path to one
// of them appears more than once, or under a name that differs only by case, is
// refused. The server reads and rewrites only the first of duplicate members, so a
// later one could reach the upstream unchecked. The same holds for a multipart form
// the server forwards upstream, such as an image edit, whose "model" field appears
// more than once or under a name that differs only by case, and for one that has a
// file part named "model", ignoring case, even as its only "model" field: the server
// writes "model" as a value and forwards the file part beside it. The video create
// form is not forwarded: the server builds a JSON body from fixed fields of it.
//
// The check runs before any upstream or plugin executor is invoked, before a model
// router plugin's decision is acted on, and before a response is committed. It only
// reads the request: payload translation and payload configuration run afterwards,
// unchanged.
//
// A refused request does not reveal whether the model exists. It is answered exactly
// as the route answers a model it does not serve, except where a case below says
// otherwise:
//
//   - A route that reaches routing with the name answers with the error shared
//     routing returns for an unknown model, serialized as that route serializes it
//     today: status 400, and in the OpenAI format type "invalid_request_error", code
//     "model_not_found" and param "model". Its message is "unknown provider for
//     model " followed by the name the route passes to routing, as written: suffix
//     kept and "auto" unresolved. A refused interactions agent gets this answer too,
//     although an agent that is allowed never reaches that error.
//   - A route that validates the model itself first, such as images, videos and
//     speech, answers a refused name as it would if the server did not serve that
//     model: with its own unsupported-model answer where its validation depends on
//     what the server serves, and otherwise, as for an alias such as "tts-1" that it
//     always accepts and maps, with the routing error above.
//   - A turn on an open Responses WebSocket gets the error event that connection
//     sends for an unknown model.
//   - Codex alpha search, which does not use shared routing, answers a refused named
//     model with status 400 and the OpenAI-format body above.
//   - Copilot /v1/decisions answers a refused name with the routing error above,
//     although it answers a model no Copilot account serves with its own 404. Every
//     refused name gets the same answer, so the difference shows only that a name is
//     outside the caller's profile, not whether the model exists.
//
// A refusal is logged with the requested name, what was refused, and the route: the
// method and path of the HTTP request, or for a request from a plugin through the
// host model functions "plugin host", followed by the path the plugin gives when it
// gives one. The client API key is never logged.
//
// Where the check applies:
//
//   - Every request that reaches the shared execute functions of the API handlers,
//     streaming and not, including count_tokens, image, video and speech generation,
//     the Gemini generate routes, /v1beta/interactions, and requests from a plugin
//     through the host model functions. A plugin request that carries no client API
//     key, including one from a plugin route served without the key check, gets the
//     default profile. Retrieving a video job, or its content, runs no model and is
//     not checked.
//   - A Responses WebSocket turn that is not sent through those functions. With Codex
//     response steering, later turns on a connection skip them and cannot change the
//     model. Each such turn is checked on the routed name of the turn that opened the
//     upstream stream it continues, and its payload on the other names and duplicate
//     members as a request body is, against the profile of the turn's own
//     authentication. A reload that removes the model refuses the next turn.
//   - A response.steer frame on such a connection, for a restricted caller: one that
//     has a top-level "model" member is refused unless that member is a string that,
//     with a thinking suffix treated as for the routed name, is allowed by both the
//     profile the connection was authenticated with and the caller's profile in the
//     current config. The current profile is
//     resolved as rules 2 and 3 of FromRequest resolve it: for the built-in key
//     check, the profile of the connection's key; for any other access provider or
//     none, the default profile. The caller is restricted when either profile is
//     restricted, so a reload that restricts the key applies to the next frame. The
//     refusal names the frame's own model as written, and a model that is not a
//     string by its JSON text, such as null.
//   - Codex alpha search, which calls upstream directly. A named model is checked on
//     its routed name. A request that names no model, or whose "model" member appears
//     more than once or under a name that differs only by case, is refused for a
//     restricted caller with the route response below.
//
// Some routes call a model in a way the check cannot see. A restricted caller is
// refused on each of them, and an unrestricted caller is served as before:
//
//   - Every route under /v1/live and /v1/realtime, including
//     /v1/realtime/client_secrets and /v1/realtime/sessions, whose token lets a
//     client call a model without a client API key.
//   - The MuseCode relay routes /muse-code/search, /muse-code/browser_open and
//     /muse-code/config. The MuseCode model list stays available and is filtered.
//
// The route response is HTTP 403 with the JSON body
// {"error":{"message":"this endpoint is not available for this API key","type":
// "permission_error","code":"access_profile_denied"}}. It does not depend on the
// model requested.
//
// The request check does not cover:
//
//   - Renaming after the check. A model router plugin's target model, alias pools,
//     alias mappings, payload configuration and plugin interceptors can change the
//     model that is called. These are operator configuration.
//   - Models an executor adds or substitutes after the check without the caller
//     naming them: a fallback the Claude executor inserts when the caller sent none,
//     and a provider's own model id for the checked model at the requested thinking
//     level, such as an Antigravity thinking variant. The models a Copilot Fusion
//     tier such as "copilot/fusion-max" plans or falls back to are chosen from the
//     account's Copilot catalog the same way: a profile that allows a Fusion tier
//     allows every model that tier can choose.
//   - Models a request implies without naming them in a member listed above: the
//     model behind a hosted tool such as image generation when the tool names none,
//     and the model bound to upstream state such as previous_response_id or cached
//     content.
//   - Routes reached only with the management password, including the credential
//     verify and API-call tools.
//   - Home mode, and routes that a program embedding the server registers itself.
package accessprofile
