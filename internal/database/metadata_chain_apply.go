package database

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"reflect"
	"slices"
)

type ChainBookMatch struct {
	BookID   string
	Metadata BookScrapedMetadata
	Bindings []BookSourceBinding
	Covers   []BookCoverCandidate
}

type ChainSeriesMatch struct {
	Metadata          ScrapedMetadata
	Bindings          []SeriesSourceBinding
	Covers            []SeriesCoverCandidate
	Books             []ChainBookMatch
	Replace           bool
	MarkUnmatched     bool
	ExpectedSubjectID *int64
}

// ApplyMetadataChain commits a series projection, its aligned books, and sparse
// source data together. Imported candidates survive when a source goes away.
func (s *Store) ApplyMetadataChain(ctx context.Context, series Series, match ChainSeriesMatch) (SeriesMetadata, []string, error) {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return SeriesMetadata{}, nil, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if err := deferSeriesBooksMetadataTx(ctx, tx, series.ID); err != nil {
		return SeriesMetadata{}, nil, err
	}
	if match.Replace {
		ctx = context.WithValue(ctx, rematchLegacyKey{}, true)
	}
	current, booksChanged, err := s.applyScrapedMetadataTx(ctx, tx, series, match.Metadata, true, match.Replace, match.ExpectedSubjectID, match.MarkUnmatched)
	if err != nil {
		return SeriesMetadata{}, nil, err
	}
	if err := s.ReplaceSeriesSourceBindingsTx(ctx, tx, series.ID, match.Bindings); err != nil {
		return SeriesMetadata{}, nil, err
	}
	var refs []string
	for _, candidate := range match.Covers {
		if err := collectReplacedCover(ctx, tx, "series", series.ID, candidate.SourceID, candidate.CoverRef, &refs); err != nil {
			return SeriesMetadata{}, nil, err
		}
	}
	if match.Replace {
		if _, err := tx.ExecContext(ctx, "DELETE FROM series_cover_candidates WHERE series_id=? AND cover_kind<>'imported_file' AND "+automaticSeriesCoverCandidates, series.ID); err != nil {
			return SeriesMetadata{}, nil, err
		}
	}
	if len(match.Covers) > 0 {
		if err := upsertSeriesCoverCandidatesTx(ctx, tx, match.Covers); err != nil {
			return SeriesMetadata{}, nil, err
		}
	}
	if err := applyChainBooks(ctx, tx, &current, match, &refs); err != nil {
		return SeriesMetadata{}, nil, err
	}
	if err := recomputeSeriesBooksMetadataTx(ctx, tx, series.ID); err != nil {
		return SeriesMetadata{}, nil, err
	}
	if err := mtx.Commit(); err != nil {
		return SeriesMetadata{}, nil, err
	}
	if booksChanged || len(match.Books) > 0 || match.Replace {
		s.NotifyBookSearchDirty()
	}
	return current, refs, nil
}

func collectReplacedCover(ctx context.Context, tx *sql.Tx, entity, id, sourceID, newRef string, refs *[]string) error {
	var old string
	err := tx.QueryRowContext(ctx, "SELECT cover_ref FROM "+entity+"_cover_candidates WHERE "+entity+"_id=? AND source_id=? AND cover_kind='imported_file' AND cover_ref<>?", id, sourceID, newRef).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		*refs = append(*refs, old)
	}
	return err
}

func applyChainBooks(ctx context.Context, tx *sql.Tx, series *SeriesMetadata, match ChainSeriesMatch, refs *[]string) error {
	seriesID := series.SeriesID
	if len(match.Books) == 0 && !match.Replace {
		return nil
	}
	//nolint:gosec // G202: bookMetadataColumns is an internal constant column projection
	books, err := tx.QueryContext(ctx, "SELECT "+qualifyMetadataColumns("m", bookMetadataColumns)+" FROM books b CROSS JOIN book_metadata m ON m.book_id=b.id WHERE b.series_id=?", seriesID)
	if err != nil {
		return err
	}
	defer books.Close()
	existing := make(map[string]BookMetadata)
	for books.Next() {
		meta, err := scanBookMetadata(books)
		if err != nil {
			return err
		}
		existing[meta.BookID] = meta
	}
	err = books.Err()
	_ = books.Close()
	if err != nil {
		return err
	}

	if match.Replace {
		for _, query := range []string{
			`DELETE FROM book_source_bindings WHERE match_origin NOT IN ('manual','agent') AND book_id IN (
   SELECT b.id FROM books b LEFT JOIN book_metadata m ON m.book_id=b.id WHERE b.series_id=? AND coalesce(m.match_origin,'') NOT IN ('manual','agent','manual_unmatched'))`,
			`DELETE FROM book_cover_candidates WHERE cover_kind<>'imported_file' AND source_id NOT IN ('manual','agent') AND book_id IN (
   SELECT b.id FROM books b LEFT JOIN book_metadata m ON m.book_id=b.id WHERE b.series_id=? AND coalesce(m.match_origin,'') NOT IN ('manual','agent','manual_unmatched'))`,
		} {
			if _, err := tx.ExecContext(ctx, query, seriesID); err != nil {
				return err
			}
		}
	}
	stmt, err := tx.PrepareContext(ctx, upsertBookMetadataSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := nowText()
	var bindings []BookSourceBinding
	var covers []BookCoverCandidate
	automated, _ := ctx.Value(automaticMetadataKey{}).(bool)
	for _, book := range match.Books {
		current, ok := existing[book.BookID]
		if !ok {
			current = BookMetadata{BookID: book.BookID}
		}
		legacy := automated && current.MatchOrigin == "" && (current.BgmSubjectID > 0 || current.ExtEntryID != "")
		if ProtectedBookMatch(current.MatchOrigin) || (legacy && !match.Replace) ||
			(series.NSFWLock && !series.IsNSFW && book.Metadata.BgmIsNSFW) {
			for _, c := range book.Covers {
				if c.CoverKind == CoverKindImportedFile {
					*refs = append(*refs, c.CoverRef)
				}
			}
			continue
		}
		delete(existing, book.BookID)
		original := current
		incoming := book.Metadata
		if match.Replace && !legacy && ok {
			resetBookMatchFields(&current)
			if original.ExtEntryID == "" && !original.BgmIsNSFW && incoming.Title == "" && incoming.ExtEntryID == "" && (incoming.BgmSubjectID > 0 ||
				slices.ContainsFunc(book.Covers, func(c BookCoverCandidate) bool { return c.CoverKind == CoverKindBangumi })) {
				// A Bangumi-only rematch has no title to replace the current title.
				current.Title = original.Title
			}
			if original.protectsTitleOverride() {
				incoming.Title = ""
			}
		}
		if legacy {
			incoming.MatchOrigin = ""
		}
		applyBookScrapedFields(&current, incoming, legacy)
		if current.NumberSort != nil && (math.IsNaN(*current.NumberSort) || math.IsInf(*current.NumberSort, 0)) {
			return errors.New("book number sort must be finite")
		}
		if !ok || !reflect.DeepEqual(original, current) {
			if err := upsertChainBookMetadataTx(ctx, tx, stmt, series, current, now); err != nil {
				return err
			}
		}
		bindings = append(bindings, book.Bindings...)
		for _, candidate := range book.Covers {
			if err := collectReplacedCover(ctx, tx, "book", book.BookID, candidate.SourceID, candidate.CoverRef, refs); err != nil {
				return err
			}
		}
		covers = append(covers, book.Covers...)
	}
	if match.Replace {
		for _, current := range existing {
			if current.ExtEntryID == "" || current.MatchOrigin == "" || ProtectedBookMatch(current.MatchOrigin) {
				continue
			}
			if current.BgmSubjectID > 0 {
				resetUnlocked(&current.Title, current.protectsTitleOverride())
				current.ExtSourceID, current.ExtEntryID, current.ExtCoverURL, current.ExtCoverPath = "", "", "", ""
			} else {
				resetBookMatchFields(&current)
			}
			if err := execBookMetadataUpsert(ctx, stmt, current, now); err != nil {
				return err
			}
		}
	}
	if len(bindings) > 0 {
		if err := upsertBookSourceBindingsTx(ctx, tx, bindings); err != nil {
			return err
		}
	}
	if len(covers) > 0 {
		return upsertBookCoverCandidatesTx(ctx, tx, covers)
	}
	return nil
}

func upsertChainBookMetadataTx(ctx context.Context, tx *sql.Tx, stmt *sql.Stmt, series *SeriesMetadata, current BookMetadata, now string) error {
	if err := execBookMetadataUpsert(ctx, stmt, current, now); err != nil {
		return err
	}
	if !current.BgmIsNSFW || series.IsNSFW {
		return nil
	}
	if err := enforceParentSeriesNSFWForBookTx(ctx, tx, series.SeriesID, now); err != nil {
		return err
	}
	series.IsNSFW = true
	return nil
}

func resetUnlocked[T any](field *T, locked bool) {
	if !locked {
		var zero T
		*field = zero
	}
}

func resetSeriesMatchFields(m *SeriesMetadata) {
	resetUnlocked(&m.Title, m.TitleLock)
	resetUnlocked(&m.TitleSort, m.TitleSortLock)
	resetUnlocked(&m.Summary, m.SummaryLock)
	resetUnlocked(&m.Status, m.StatusLock)
	resetUnlocked(&m.Publisher, m.PublisherLock)
	resetSeriesReadingDirection(m)
	resetUnlocked(&m.Language, m.LanguageLock)
	resetUnlocked(&m.ReleaseDate, m.ReleaseDateLock)
	resetUnlocked(&m.TotalBookCount, m.TotalBookCountLock)
	resetUnlocked(&m.AgeRating, m.AgeRatingLock)
	resetUnlocked(&m.Genres, m.GenresLock)
	resetUnlocked(&m.Tags, m.TagsLock)
	resetUnlocked(&m.Authors, m.AuthorsLock)
	resetUnlocked(&m.Links, m.LinksLock)
	resetUnlocked(&m.SharingLabels, m.SharingLabelsLock)
	resetUnlocked(&m.AlternateTitles, m.AlternateTitlesLock)
}

func resetSeriesReadingDirection(m *SeriesMetadata) {
	resetUnlocked(&m.ReadingDirection, m.ReadingDirLock)
	resetUnlocked(&m.readingDirectionInferred, m.ReadingDirLock)
}

func resetBookMatchFields(m *BookMetadata) {
	resetUnlocked(&m.Title, m.protectsTitleOverride())
	resetUnlocked(&m.Summary, m.SummaryLock)
	resetUnlocked(&m.Number, m.NumberLock)
	resetUnlocked(&m.NumberSort, m.NumberSortLock)
	resetUnlocked(&m.ReleaseDate, m.ReleaseDateLock)
	resetUnlocked(&m.ISBN, m.ISBNLock)
	resetUnlocked(&m.Authors, m.AuthorsLock)
	resetUnlocked(&m.Tags, m.TagsLock)
	resetUnlocked(&m.Links, m.LinksLock)
	if !m.AuthorsLock {
		m.explicitEmpty &^= bookAuthorsOverride
	}
	if !m.TagsLock {
		m.explicitEmpty &^= bookTagsOverride
	}
	if !m.LinksLock {
		m.explicitEmpty &^= bookLinksOverride
	}
	m.ExtSourceID, m.ExtEntryID, m.ExtCoverURL, m.ExtCoverPath = "", "", "", ""
}
