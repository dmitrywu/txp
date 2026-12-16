// Package textfind provides Unicode-aware literal search with byte offsets for
// editor selection. Unlike indexing a lowercased string, offsets always refer
// to the original text, including characters whose case mapping changes width.
package textfind

import "regexp"

type Match struct{ Start, End int }

func All(text, query string) []Match {
	if query == "" {
		return nil
	}
	re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
	indices := re.FindAllStringIndex(text, -1)
	out := make([]Match, len(indices))
	for i, pair := range indices {
		out[i] = Match{pair[0], pair[1]}
	}
	return out
}
