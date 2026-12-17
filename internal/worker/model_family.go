package worker

import "strings"

// FamilyModels returns the IDs of catalog that belong to a model family given
// without a version, such as astra: those whose model name, after any
// provider prefix, ends in "-<family>". Only Codex resolves a family to its
// newest version itself; for other runtimes the start names these IDs in its
// error. A name with a digit or separator is no family and matches nothing.
func FamilyModels(family string, catalog []string) []string {
	if family == "" || strings.IndexFunc(family, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) >= 0 {
		return nil
	}
	var matches []string
	for _, id := range catalog {
		name := id[strings.LastIndex(id, "/")+1:]
		if strings.HasSuffix(strings.ToLower(name), "-"+strings.ToLower(family)) {
			matches = append(matches, id)
		}
	}
	return matches
}
