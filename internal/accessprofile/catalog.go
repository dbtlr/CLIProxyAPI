package accessprofile

import (
	"errors"
	"fmt"
	"strconv"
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

// Entry members that hold a reference or lead to one, and the members on the path
// to the MuseCode background agent model below them.
var (
	entryReferenceMembers = append([]string{"metadata"}, codexReferenceMembers...)
	metadataMembers       = []string{"muse-code"}
	museCodeMembers       = []string{"background_agent_model"}
)

// catalogEntry is one entry of a catalog list, as read from the body.
type catalogEntry struct {
	list      string
	index     int
	item      ojson.Result
	listed    string
	public    string
	named     bool
	ambiguous bool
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
	if member := ambiguousMember(root, catalogMembers); member != "" {
		return nil, fmt.Errorf("access profile: model catalog member %q is ambiguous", member)
	}

	var entries []catalogEntry
	for _, list := range []string{"data", "models"} {
		value := root.Get(list)
		if !value.Exists() {
			continue
		}
		if !value.IsArray() {
			return nil, fmt.Errorf("access profile: model catalog %q is not an array", list)
		}
		index := 0
		value.ForEach(func(_, item ojson.Result) bool {
			entries = append(entries, readCatalogEntry(list, index, item, sourceFormat))
			index++
			return true
		})
	}
	if !root.Get("data").Exists() && !root.Get("models").Exists() {
		return nil, errors.New("access profile: model catalog has no data or models array")
	}

	nameCount := make(map[string]int, len(entries))
	for _, entry := range entries {
		if entry.named {
			nameCount[entry.public]++
		}
	}

	keep := make([]bool, len(entries))
	var firstListed, lastListed string
	for i, entry := range entries {
		keep[i] = entry.named && !entry.ambiguous && nameCount[entry.public] == 1 && p.Allows(entry.public)
		if !keep[i] {
			continue
		}
		if firstListed == "" {
			firstListed = entry.listed
		}
		lastListed = entry.listed
	}

	// Edit from the last entry to the first, so an entry's index still holds when it
	// is edited.
	doc := ojson.NewDoc(body)
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		path := entry.list + "." + strconv.Itoa(entry.index)
		if !keep[i] {
			if errDelete := doc.Delete(path); errDelete != nil {
				return nil, fmt.Errorf("access profile: remove model catalog entry %s: %w", path, errDelete)
			}
			continue
		}
		if errReferences := filterReferences(p, doc, path, entry.item); errReferences != nil {
			return nil, errReferences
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

// ambiguousMember returns the first of members that object holds more than once, or
// under a name that differs only by case, because readers would not agree on it.
// It returns "" when there is none or object is not an object.
func ambiguousMember(object ojson.Result, members []string) string {
	if !object.IsObject() {
		return ""
	}
	ambiguous := ""
	seen := make(map[string]bool, len(members))
	object.ForEach(func(key, _ ojson.Result) bool {
		name := key.String()
		folded := fold(name)
		for _, member := range members {
			if folded != member {
				continue
			}
			if name != member || seen[member] {
				ambiguous = member
				return false
			}
			seen[member] = true
		}
		return true
	})
	return ambiguous
}

// readCatalogEntry reads an entry's listed and public names. An entry whose name
// cannot be determined is returned with named false. An entry whose reference
// members, or members on the path to them, are ambiguous is marked ambiguous.
func readCatalogEntry(list string, index int, item ojson.Result, sourceFormat string) catalogEntry {
	entry := catalogEntry{list: list, index: index, item: item}
	if !item.IsObject() {
		return entry
	}
	metadata := item.Get("metadata")
	entry.ambiguous = ambiguousMember(item, entryReferenceMembers) != "" ||
		ambiguousMember(metadata, metadataMembers) != "" ||
		ambiguousMember(metadata.Get("muse-code"), museCodeMembers) != ""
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

// filterReferences clears, in doc, the members of the kept entry item at path that
// name a model p does not allow.
func filterReferences(p Profile, doc *ojson.Doc, path string, item ojson.Result) error {
	for _, member := range codexReferenceMembers {
		value := item.Get(member)
		if !value.Exists() || value.Type == ojson.Null || (value.Type == ojson.String && p.Allows(value.String())) {
			continue
		}
		if errSet := doc.SetRaw(path+"."+member, "null"); errSet != nil {
			return fmt.Errorf("access profile: clear model reference %q: %w", member, errSet)
		}
	}
	const backgroundPath = `metadata.muse-code.background_agent_model`
	if value := item.Get(backgroundPath); value.Exists() && (value.Type != ojson.String || !p.Allows(value.String())) {
		if errDelete := doc.Delete(path + "." + backgroundPath); errDelete != nil {
			return fmt.Errorf("access profile: remove background agent model: %w", errDelete)
		}
	}
	return nil
}
