package local

import "strings"

// WorkerColumns is a set of worker table column ids, such as the columns the
// user turned off in F9. It is a string so that TUISettings stays comparable
// and the settings file holds it as "branch,context". Parse a value once with
// ParseWorkerColumns; every method keeps the canonical form: ids trimmed,
// without empty entries or duplicates, separated by single commas.
type WorkerColumns string

// ParseWorkerColumns reads a comma-separated list of ids.
func ParseWorkerColumns(list string) WorkerColumns {
	var set WorkerColumns
	for _, id := range strings.Split(list, ",") {
		set = set.with(strings.TrimSpace(id))
	}

	return set
}

func (set WorkerColumns) String() string { return string(set) }

// IDs lists the ids in the order they were added.
func (set WorkerColumns) IDs() []string {
	if set == "" {
		return nil
	}

	return strings.Split(string(set), ",")
}

// Has is whether id is in the set.
func (set WorkerColumns) Has(id string) bool {
	return id != "" && strings.Contains(","+string(set)+",", ","+id+",")
}

// Toggle adds id when it is missing and removes it when it is there.
func (set WorkerColumns) Toggle(id string) WorkerColumns {
	if set.Has(id) {
		return set.without(id)
	}

	return set.with(id)
}

// Merge applies a change on top of the set: the ids revised added to original
// are added, and the ids revised removed from it are removed. Ids both
// values share, and ids only the set holds, stay as they are.
func (set WorkerColumns) Merge(original, revised WorkerColumns) WorkerColumns {
	for _, id := range revised.IDs() {
		if !original.Has(id) {
			set = set.with(id)
		}
	}
	for _, id := range original.IDs() {
		if !revised.Has(id) {
			set = set.without(id)
		}
	}

	return set
}

func (set WorkerColumns) with(id string) WorkerColumns {
	if id == "" || set.Has(id) {
		return set
	}
	if set == "" {
		return WorkerColumns(id)
	}

	return set + "," + WorkerColumns(id)
}

func (set WorkerColumns) without(id string) WorkerColumns {
	var kept WorkerColumns
	for _, other := range set.IDs() {
		if other != id {
			kept = kept.with(other)
		}
	}

	return kept
}
