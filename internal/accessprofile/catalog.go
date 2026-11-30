package accessprofile

import (
	"errors"
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	claudemodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/claude/models"
)

// Catalog members FilterCatalog reads and rewrites beside the lists.
var catalogMembers = []string{"data", "models", "first_id", "last_id"}

// Entry members that name an entry, in the order they are tried.
var nameMembers = []string{"id", "slug", "name"}

// Codex entry members that name another model.
var codexReferenceMembers = []string{"upgrade", "auto_review_model_override"}

// catalogEntry is one entry of a catalog list, as read from the body.
type catalogEntry struct {
	list   string
	raw    string
	listed string
	public string
	named  bool
}

// FilterCatalog removes what p does not allow from a serialized catalog and returns
// the result. See the package comment for the rules. An unrestricted profile gets
// body back unchanged and unparsed. On error it returns no body, and the caller
// must answer with an error.
func FilterCatalog(p Profile, sourceFormat string, body []byte) ([]byte, error) {
	if p.Unrestricted() {
		return body, nil
	}
	if !ojson.ValidBytes(body) {
		return nil, errors.New("access profile: model catalog is not valid JSON")
	}
	root := ojson.ParseBytes(body)
	if !root.IsObject() {
		return nil, errors.New("access profile: model catalog is not a JSON object")
	}
	if errMembers := checkCatalogMembers(root); errMembers != nil {
		return nil, errMembers
	}

	var lists []string
	var entries []catalogEntry
	for _, list := range []string{"data", "models"} {
		value := root.Get(list)
		if !value.Exists() {
			continue
		}
		if !value.IsArray() {
			return nil, fmt.Errorf("access profile: model catalog %q is not an array", list)
		}
		lists = append(lists, list)
		value.ForEach(func(_, item ojson.Result) bool {
			entries = append(entries, readCatalogEntry(list, item, sourceFormat))
			return true
		})
	}
	if len(lists) == 0 {
		return nil, errors.New("access profile: model catalog has no data or models array")
	}

	nameCount := make(map[string]int, len(entries))
	for _, entry := range entries {
		if entry.named {
			nameCount[entry.public]++
		}
	}

	kept := make(map[string][]string, len(lists))
	var firstListed, lastListed string
	anyKept := false
	for _, entry := range entries {
		if !entry.named || nameCount[entry.public] > 1 || !p.Allows(entry.public) {
			continue
		}
		raw, errReferences := filterReferences(p, entry.raw)
		if errReferences != nil {
			return nil, errReferences
		}
		kept[entry.list] = append(kept[entry.list], raw)
		if !anyKept {
			firstListed = entry.listed
			anyKept = true
		}
		lastListed = entry.listed
	}

	doc := ojson.NewDoc(body)
	for _, list := range lists {
		if errSet := doc.SetRaw(list, "["+strings.Join(kept[list], ",")+"]"); errSet != nil {
			return nil, fmt.Errorf("access profile: rewrite model catalog %q: %w", list, errSet)
		}
	}
	for member, value := range map[string]string{"first_id": firstListed, "last_id": lastListed} {
		if !root.Get(member).Exists() {
			continue
		}
		if errSet := doc.Set(member, value); errSet != nil {
			return nil, fmt.Errorf("access profile: rewrite model catalog %q: %w", member, errSet)
		}
	}
	return doc.Bytes(), nil
}

// checkCatalogMembers rejects a catalog whose list or reference members are written
// more than once, or in another case, because readers would not agree on them.
func checkCatalogMembers(root ojson.Result) error {
	var errMember error
	seen := make(map[string]bool, len(catalogMembers))
	root.ForEach(func(key, _ ojson.Result) bool {
		name := key.String()
		folded := fold(name)
		for _, member := range catalogMembers {
			if folded != member {
				continue
			}
			if name != member || seen[member] {
				errMember = fmt.Errorf("access profile: model catalog member %q is ambiguous", member)
				return false
			}
			seen[member] = true
		}
		return true
	})
	return errMember
}

// readCatalogEntry reads an entry's listed and public names. An entry whose name
// cannot be determined is returned with named false.
func readCatalogEntry(list string, item ojson.Result, sourceFormat string) catalogEntry {
	entry := catalogEntry{list: list, raw: item.Raw}
	if !item.IsObject() {
		return entry
	}
	members := make(map[string][]ojson.Result, len(nameMembers))
	item.ForEach(func(key, value ojson.Result) bool {
		folded := fold(key.String())
		for _, member := range nameMembers {
			if folded == member {
				members[member] = append(members[member], value)
			}
		}
		return true
	})
	for _, member := range nameMembers {
		if len(members[member]) > 1 {
			return entry
		}
	}
	for _, member := range nameMembers {
		values := members[member]
		if len(values) == 0 {
			continue
		}
		if values[0].Type != ojson.String || values[0].String() == "" {
			return entry
		}
		entry.listed = values[0].String()
		entry.public = entry.listed
		switch {
		case sourceFormat == "gemini":
			entry.public = strings.TrimPrefix(entry.public, "models/")
		case sourceFormat == "claude" && member == "id":
			entry.public = claudemodels.ResolveClaudeModelIDPrefix(entry.public)
		}
		entry.named = entry.public != ""
		return entry
	}
	return entry
}

// filterReferences clears the members of a kept entry that name a model p does not
// allow. It returns raw unchanged when nothing needs clearing.
func filterReferences(p Profile, raw string) (string, error) {
	item := ojson.Parse(raw)
	var doc *ojson.Doc
	edit := func() *ojson.Doc {
		if doc == nil {
			doc = ojson.NewDocString(raw)
		}
		return doc
	}
	for _, member := range codexReferenceMembers {
		value := item.Get(member)
		if !value.Exists() || value.Type == ojson.Null || (value.Type == ojson.String && p.Allows(value.String())) {
			continue
		}
		if errSet := edit().SetRaw(member, "null"); errSet != nil {
			return "", fmt.Errorf("access profile: clear model reference %q: %w", member, errSet)
		}
	}
	const backgroundPath = `metadata.muse-code.background_agent_model`
	if value := item.Get(backgroundPath); value.Exists() && (value.Type != ojson.String || !p.Allows(value.String())) {
		if errDelete := edit().Delete(backgroundPath); errDelete != nil {
			return "", fmt.Errorf("access profile: remove background agent model: %w", errDelete)
		}
	}
	if doc == nil {
		return raw, nil
	}
	return doc.String(), nil
}
