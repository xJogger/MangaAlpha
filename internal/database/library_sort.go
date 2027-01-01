package database

import (
	"cmp"
	"context"
	"slices"

	"github.com/xJogger/fake-komga-115/internal/natsort"
)

// sortLibrariesNaturally sorts libraries in-place while preserving the canonical
// visibility and hierarchy grouping:
//  1. Enabled libraries before disabled libraries;
//  2. Top-level libraries before union sub-member libraries (UnionParentID == "");
//  3. Natural order by Name (so "1", "2", "10", "14" sort numerically rather than "1", "10", "14", "2");
//  4. Deterministic tie-breaker by ID.
func sortLibrariesNaturally(libs []Library) {
	slices.SortStableFunc(libs, func(a, b Library) int {
		if a.Enabled != b.Enabled {
			if a.Enabled {
				return -1
			}
			return 1
		}
		aMember := a.UnionParentID != ""
		bMember := b.UnionParentID != ""
		if aMember != bMember {
			if !aMember {
				return -1
			}
			return 1
		}
		if natsort.Less(a.Name, b.Name) {
			return -1
		}
		if natsort.Less(b.Name, a.Name) {
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func (s *Store) finalizeLibraryList(ctx context.Context, out []Library) ([]Library, error) {
	sortLibrariesNaturally(out)
	if err := s.populateUnionLayers(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}
