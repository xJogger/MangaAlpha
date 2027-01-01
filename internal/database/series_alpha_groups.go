// Single-query alphabetical-group aggregation reusing SeriesQuery visibility,
// FTS/selective drivers, and WHERE filters without deep OFFSET pagination.
// INVARIANT(§1.3, §2.8, §2.9)

package database

import (
	"context"
	"strings"
)

const (
	seriesAlphaCharExpr  = `lower(substr(trim(coalesce(nullif(trim(sm.title_sort),''), nullif(trim(sm.title),''), s.name)), 1, 1))`
	seriesAlphaGroupExpr = `CASE WHEN ` + seriesAlphaCharExpr + ` BETWEEN 'a' AND 'z' THEN ` + seriesAlphaCharExpr + ` ELSE '#' END`
)

// SeriesAlphabeticalGroups aggregates visible series matching q into 27 initial-character
// buckets ("#" and "a".."z") in a single SQL GROUP BY query, preserving SeriesPage visibility,
// NSFW boundaries, selective/FTS drivers, and CJK suffix search fallback.
func (s *Store) SeriesAlphabeticalGroups(ctx context.Context, q SeriesQuery) (map[string]int, error) {
	counts, total, err := s.querySeriesAlphabeticalGroups(ctx, q)
	if err != nil || total > 0 || strings.TrimSpace(q.Search) == "" {
		return counts, err
	}
	for _, cand := range buildCJKSuffixFallbackQueries(q.Search) {
		attempt := q
		attempt.Search = cand
		fbCounts, fbTotal, fbErr := s.querySeriesAlphabeticalGroups(ctx, attempt)
		if fbErr != nil {
			return nil, fbErr
		}
		if fbTotal > 0 {
			return fbCounts, nil
		}
	}
	return counts, nil
}

func (s *Store) querySeriesAlphabeticalGroups(ctx context.Context, q SeriesQuery) (map[string]int, int, error) {
	counts := make(map[string]int, 27)
	if q.Empty {
		return counts, 0, nil
	}
	nsfwPolicy := s.resolveSeriesNSFWPolicy(ctx, q.NSFWMode, q.IncludeHidden, q.ExcludeTags, q.ExcludeGenres)
	if nsfwPolicy.emptyResult {
		return counts, 0, nil
	}
	q.NSFWMode = nsfwPolicy.mode

	enabledLibs, empty, err := s.resolveSeriesAlphaLibraries(ctx, q)
	if err != nil || empty {
		return counts, 0, err
	}

	needSeriesFTS := seriesQueryNeedsFTS(q)
	if needSeriesFTS {
		if err := s.requireSearchFTSFresh(ctx, "s"); err != nil {
			return nil, 0, err
		}
	}

	userID := UserIDFromContext(ctx)
	source, sourceArgs, filterQ := prepareSeriesAlphaDriver(q, enabledLibs, userID)
	where, args, filterEmpty := buildSeriesFilters(filterQ, enabledLibs, userID)
	if filterEmpty {
		return counts, 0, nil
	}

	var qb strings.Builder
	qb.WriteString(`SELECT `)
	qb.WriteString(seriesAlphaGroupExpr)
	qb.WriteString(` AS grp, COUNT(*)`)
	qb.WriteString(source)
	qb.WriteString(` LEFT JOIN series_metadata sm ON sm.series_id=s.id`)
	qb.WriteString(where)
	qb.WriteString(` GROUP BY grp`)
	query := qb.String()
	queryArgs := append(sourceArgs, args...)

	rows, err := s.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		if needSeriesFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return nil, 0, err
	}
	defer rows.Close()

	total := 0
	for rows.Next() {
		var grp string
		var cnt int
		if err := rows.Scan(&grp, &cnt); err != nil {
			return nil, 0, err
		}
		if cnt > 0 {
			counts[grp] += cnt
			total += cnt
		}
	}
	if err := rows.Err(); err != nil {
		if needSeriesFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return nil, 0, err
	}
	return counts, total, nil
}

func (s *Store) resolveSeriesAlphaLibraries(ctx context.Context, q SeriesQuery) ([]string, bool, error) {
	if q.IncludeHidden {
		return nil, false, nil
	}
	enabledLibs, err := s.catalogLibraryIDs(ctx, q.LibraryIDs)
	if err != nil {
		return nil, false, err
	}
	_, empty := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
	return enabledLibs, empty, nil
}

func prepareSeriesAlphaDriver(q SeriesQuery, enabledLibs []string, userID string) (string, []any, SeriesQuery) {
	filterQ := q
	if strings.TrimSpace(q.Search) != "" {
		searchLibs := cleanStringSliceCaseSensitive(q.LibraryIDs)
		if !q.IncludeHidden {
			searchLibs, _ = intersectLibraryIDs(q.LibraryIDs, enabledLibs)
		}
		if candSQL, candArgs, ok := buildSeriesSearchCandidateSQL(q.Search, searchLibs); ok {
			filterQ.Search = ""
			return " FROM (" + candSQL + ") _drv CROSS JOIN series s ON s.id=_drv.series_id", candArgs, filterQ
		}
	}
	if drvSQL, drvArgs, drvKind := selectiveSeriesDriver(q, userID); drvSQL != "" {
		stripSeriesDriverFilter(&filterQ, drvKind)
		return " FROM (" + drvSQL + ") _drv CROSS JOIN series s ON s.id=_drv.series_id", drvArgs, filterQ
	}
	return " FROM series s", nil, filterQ
}

func stripSeriesDriverFilter(filterQ *SeriesQuery, drvKind string) {
	switch drvKind {
	case "collection":
		filterQ.CollectionIDs = nil
	case "publisher":
		filterQ.Publishers = nil
	case "author":
		filterQ.Authors = nil
	case "tag":
		filterQ.Tags = nil
	case "genre":
		filterQ.Genres = nil
	case "tag_all":
		if cleaned := cleanFoldedDistinctValues(filterQ.IncludeAllTags); len(cleaned) > 1 {
			filterQ.IncludeAllTags = cleaned[1:]
		} else {
			filterQ.IncludeAllTags = nil
		}
	case "genre_all":
		if cleaned := cleanFoldedDistinctValues(filterQ.IncludeAllGenres); len(cleaned) > 1 {
			filterQ.IncludeAllGenres = cleaned[1:]
		} else {
			filterQ.IncludeAllGenres = nil
		}
	}
}
