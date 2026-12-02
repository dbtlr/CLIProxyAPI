# Access profiles

Access profiles limit which models a client API key can see in model lists and
request. They are configured under `access.profiles` in `config.yaml`.

- A request for a model outside the caller's profile is answered as an unknown
  model.
- A caller whose profile does not allow every model is refused on the realtime,
  live and MuseCode relay routes, which cannot check a model name. It is also
  refused on Codex alpha search when the request names no model.
- Every caller has exactly one profile: the one that names its key, or `default`.
  The built-in `default` allows every model, so leaving the block out changes
  nothing.

The full contract, including what a profile does not guarantee, is in the package
documentation of [`internal/accessprofile`](../../internal/accessprofile/doc.go).

## Configuration

```yaml
access:
  api-keys:
    - "your-api-key-1"
    - "your-api-key-2"
    - "your-api-key-3"

  # - A profile's api-keys name keys from access.api-keys above. A key may belong to
  #   only one profile. A key named here that is not in access.api-keys is ignored
  #   with a warning, so removing a key above always revokes it.
  # - models are patterns matched against the full public model name, including any
  #   credential prefix, ignoring case. "*" matches any run of characters, and the
  #   pattern "*" alone allows every model. An empty models list allows no model.
  # - "default" is reserved. It takes models but no api-keys, and applies to every
  #   key that no other profile names, and to unauthenticated callers.
  # - A malformed profiles block rejects the whole config: the server will not start
  #   with it, and a live reload keeps the previous config. That covers a key in two
  #   profiles, "default" with api-keys, an unknown field in a profile, and a
  #   profiles block that is present but empty.
  # - The server logs one line when profiles are loaded. If you configured profiles
  #   and that line is missing, the block was not read: check its spelling.
  profiles:
    codex:
      api-keys:
        - "your-api-key-1"
      models:
        - "gpt-*"
    claude-code:
      api-keys:
        - "your-api-key-2"
      models:
        - "claude-*"
        - "team/*"            # every model behind the "team" credential prefix
    default:
      models:
        - "gpt-*"             # keys in no other profile, such as your-api-key-3
```
