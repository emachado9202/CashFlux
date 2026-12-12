// SPDX-License-Identifier: MIT

package categorytree

import "github.com/monstercameron/CashFlux/internal/domain"

// ParentCandidates returns the categories that may become the parent of the
// category selfID: those of kind, minus selfID and everything nested beneath
// it, since choosing any of those would make the tree loop. An empty selfID
// (a category not created yet) excludes nothing. The result is never nil, so
// a picker reads an empty list as "nothing to offer" rather than "offer all".
func ParentCandidates(cats []domain.Category, selfID string, kind domain.CategoryKind) []domain.Category {
	excluded := Descendants(cats, selfID)
	out := make([]domain.Category, 0, len(cats))
	for _, c := range cats {
		if c.Kind == kind && !excluded[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// MergeTargets returns the categories that the data of sourceID may move to:
// every category of the source's kind except the source itself, because
// moving spending into an income category (or the reverse) would change what
// the money means. While no source is chosen yet (sourceID not found, such as
// an empty id), every category is a target. The result is never nil.
func MergeTargets(cats []domain.Category, sourceID string) []domain.Category {
	var source *domain.Category
	for i := range cats {
		if cats[i].ID == sourceID {
			source = &cats[i]
			break
		}
	}
	out := make([]domain.Category, 0, len(cats))
	for _, c := range cats {
		if c.ID == sourceID || (source != nil && c.Kind != source.Kind) {
			continue
		}
		out = append(out, c)
	}
	return out
}
