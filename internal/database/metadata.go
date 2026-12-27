package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

type ScrapedMetadata struct {
	SubjectID         int64
	ExtSourceID       string
	ExtEntryID        string
	ExtCoverURL       string
	ExtCoverPath      string
	MatchOrigin       string
	Confidence        float64
	CoverURL          string
	Score             *float64
	Rank              int
	Status            string
	Title             string
	TitleSort         string
	TitleSourceID     string
	TitleFromGallery  bool
	Summary           string
	Publisher         string
	Language          string
	ReadingDirection  string
	AgeRating         *int
	SharingLabels     []string
	TotalBookCount    *int
	TotalEpisodeCount *int
	ReleaseDate       string
	Genres            []string
	Tags              []string
	Authors           []Author
	AlternateTitles   []AlternateTitle
	Links             []Link
	IsNSFW            bool

	ReadingDirectionInferred bool
}

type SeriesMetadataPatch struct {
	ExtSourceID         *string           `json:"extSourceId"`
	ExtEntryID          *string           `json:"extEntryId"`
	ExtCoverURL         *string           `json:"extCoverUrl"`
	MatchOrigin         *string           `json:"matchOrigin"`
	Status              *string           `json:"status"`
	StatusLock          *bool             `json:"statusLock"`
	Title               *string           `json:"title"`
	TitleLock           *bool             `json:"titleLock"`
	TitleSort           *string           `json:"titleSort"`
	TitleSortLock       *bool             `json:"titleSortLock"`
	Summary             *string           `json:"summary"`
	SummaryLock         *bool             `json:"summaryLock"`
	ReadingDirection    *string           `json:"readingDirection"`
	ReadingDirLock      *bool             `json:"readingDirectionLock"`
	Publisher           *string           `json:"publisher"`
	PublisherLock       *bool             `json:"publisherLock"`
	AgeRating           *int              `json:"ageRating"`
	ClearAgeRating      bool              `json:"clearAgeRating"`
	AgeRatingLock       *bool             `json:"ageRatingLock"`
	Language            *string           `json:"language"`
	LanguageLock        *bool             `json:"languageLock"`
	TotalBookCount      *int              `json:"totalBookCount"`
	ClearTotalBookCount bool              `json:"clearTotalBookCount"`
	TotalBookCountLock  *bool             `json:"totalBookCountLock"`
	ReleaseDate         *string           `json:"releaseDate"`
	ReleaseDateLock     *bool             `json:"releaseDateLock"`
	Genres              *[]string         `json:"genres"`
	GenresLock          *bool             `json:"genresLock"`
	Tags                *[]string         `json:"tags"`
	TagsLock            *bool             `json:"tagsLock"`
	Authors             *[]Author         `json:"authors"`
	AuthorsLock         *bool             `json:"authorsLock"`
	AlternateTitles     *[]AlternateTitle `json:"alternateTitles"`
	AlternateTitlesLock *bool             `json:"alternateTitlesLock"`
	Links               *[]WebLink        `json:"links"`
	LinksLock           *bool             `json:"linksLock"`
	SharingLabels       *[]string         `json:"sharingLabels"`
	SharingLabelsLock   *bool             `json:"sharingLabelsLock"`
	CoverSource         *string           `json:"coverSource"`
	IsNSFW              *bool             `json:"isNsfw"`
	NSFWLock            *bool             `json:"nsfwLock"`
}

func defaultSeriesMetadata(series Series) SeriesMetadata {
	return SeriesMetadata{
		SeriesID:         series.ID,
		ScrapeStatus:     ScrapeStatusNone,
		ScrapeCandidates: []ScrapeCandidateSummary{},
		CoverSource:      CoverSourceAuto,
		Status:           "ONGOING",
		Title:            series.Name,
		TitleSort:        series.Name,
		ReadingDirection: "",
		Genres:           []string{},
		Tags:             []string{},
		Authors:          []Author{},
		AlternateTitles:  []AlternateTitle{},
		Links:            []WebLink{},
		SharingLabels:    []string{},
		UpdatedAt:        series.UpdatedAt,
	}
}

const seriesMetadataColumns = `
series_id,bgm_subject_id,ext_source_id,ext_entry_id,ext_cover_url,ext_cover_path,match_origin,
scrape_status,scrape_confidence,scrape_synced_at,scrape_candidates_json,
cover_source,bgm_cover_url,bgm_cover_path,bgm_score,bgm_rank,
status,status_lock,title,title_lock,title_sort,title_sort_lock,
summary,summary_lock,reading_direction,reading_direction_lock,
publisher,publisher_lock,age_rating,age_rating_lock,
language,language_lock,total_book_count,total_book_count_lock,total_episode_count,
release_date,release_date_lock,
genres_json,genres_lock,tags_json,tags_lock,
authors_json,authors_lock,alternate_titles_json,alternate_titles_lock,
links_json,links_lock,sharing_labels_json,sharing_labels_lock,is_nsfw,nsfw_lock,updated_at,reading_direction_inferred,title_source_projection`

func scanSeriesMetadataRow(scanner interface{ Scan(...any) error }) (SeriesMetadata, error) {
	m, err := scanRawSeriesMetadataRow(scanner)
	if err == nil && m.Status == "" {
		m.Status = "ONGOING"
	}
	return m, err
}

func scanRawSeriesMetadataRow(scanner interface{ Scan(...any) error }) (SeriesMetadata, error) {
	var (
		m                    SeriesMetadata
		bgmID                sql.NullInt64
		syncedAt             sql.NullString
		scrapeCandidatesJSON string
		bgmScore             sql.NullFloat64
		bgmRank              sql.NullInt64
		ageRating            sql.NullInt64
		totalBooks           sql.NullInt64
		totalEpisodes        sql.NullInt64
		statusLock           int
		titleLock            int
		titleSortLock        int
		summaryLock          int
		readingDirLock       int
		publisherLock        int
		ageRatingLock        int
		languageLock         int
		totalBookCountLock   int
		releaseDateLock      int
		genresJSON           string
		genresLock           int
		tagsJSON             string
		tagsLock             int
		authorsJSON          string
		authorsLock          int
		altTitlesJSON        string
		altTitlesLock        int
		linksJSON            string
		linksLock            int
		sharingJSON          string
		sharingLock          int
		isNSFW               int
		nsfwLock             int
		updatedAt            string
	)
	err := scanner.Scan(
		&m.SeriesID, &bgmID, &m.ExtSourceID, &m.ExtEntryID, &m.ExtCoverURL, &m.ExtCoverPath, &m.MatchOrigin,
		&m.ScrapeStatus, &m.ScrapeConfidence, &syncedAt, &scrapeCandidatesJSON,
		&m.CoverSource, &m.BgmCoverURL, &m.BgmCoverPath, &bgmScore, &bgmRank,
		&m.Status, &statusLock, &m.Title, &titleLock, &m.TitleSort, &titleSortLock,
		&m.Summary, &summaryLock, &m.ReadingDirection, &readingDirLock,
		&m.Publisher, &publisherLock, &ageRating, &ageRatingLock,
		&m.Language, &languageLock, &totalBooks, &totalBookCountLock, &totalEpisodes,
		&m.ReleaseDate, &releaseDateLock,
		&genresJSON, &genresLock, &tagsJSON, &tagsLock,
		&authorsJSON, &authorsLock, &altTitlesJSON, &altTitlesLock,
		&linksJSON, &linksLock, &sharingJSON, &sharingLock, &isNSFW, &nsfwLock, &updatedAt, &m.readingDirectionInferred, &m.titleSourceProjection,
	)
	if err != nil {
		return SeriesMetadata{}, err
	}
	if bgmID.Valid && bgmID.Int64 > 0 {
		val := bgmID.Int64
		m.BgmSubjectID = &val
	}
	if syncedAt.Valid && syncedAt.String != "" {
		val := syncedAt.String
		m.ScrapeSyncedAt = &val
	}
	if bgmRank.Valid && bgmRank.Int64 > 0 {
		rank := int(bgmRank.Int64)
		m.BgmRank = &rank
	}
	if bgmScore.Valid {
		val := bgmScore.Float64
		m.BgmScore = &val
	}
	if ageRating.Valid {
		val := int(ageRating.Int64)
		m.AgeRating = &val
	}
	if totalBooks.Valid {
		val := int(totalBooks.Int64)
		m.TotalBookCount = &val
	}
	if totalEpisodes.Valid {
		v := int(totalEpisodes.Int64)
		m.TotalEpisodeCount = &v
	}
	m.StatusLock = statusLock != 0
	m.TitleLock = titleLock != 0
	m.TitleSortLock = titleSortLock != 0
	m.SummaryLock = summaryLock != 0
	m.ReadingDirLock = readingDirLock != 0
	m.PublisherLock = publisherLock != 0
	m.AgeRatingLock = ageRatingLock != 0
	m.LanguageLock = languageLock != 0
	m.TotalBookCountLock = totalBookCountLock != 0
	m.ReleaseDateLock = releaseDateLock != 0
	m.GenresLock = genresLock != 0
	m.TagsLock = tagsLock != 0
	m.AuthorsLock = authorsLock != 0
	m.AlternateTitlesLock = altTitlesLock != 0
	m.LinksLock = linksLock != 0
	m.SharingLabelsLock = sharingLock != 0
	m.IsNSFW = isNSFW != 0
	m.NSFWLock = nsfwLock != 0

	_ = json.Unmarshal([]byte(genresJSON), &m.Genres)
	if m.Genres == nil {
		m.Genres = []string{}
	}
	_ = json.Unmarshal([]byte(tagsJSON), &m.Tags)
	if m.Tags == nil {
		m.Tags = []string{}
	}
	_ = json.Unmarshal([]byte(authorsJSON), &m.Authors)
	if m.Authors == nil {
		m.Authors = []Author{}
	}
	_ = json.Unmarshal([]byte(altTitlesJSON), &m.AlternateTitles)
	if m.AlternateTitles == nil {
		m.AlternateTitles = []AlternateTitle{}
	}
	_ = json.Unmarshal([]byte(linksJSON), &m.Links)
	if m.Links == nil {
		m.Links = []WebLink{}
	}
	_ = json.Unmarshal([]byte(sharingJSON), &m.SharingLabels)
	if m.SharingLabels == nil {
		m.SharingLabels = []string{}
	}
	_ = json.Unmarshal([]byte(scrapeCandidatesJSON), &m.ScrapeCandidates)
	m.ScrapeCandidates = cleanScrapeCandidates(m.ScrapeCandidates)
	if m.CoverSource == "" {
		m.CoverSource = CoverSourceAuto
	}
	m.UpdatedAt = parseTime(updatedAt)
	return m, nil
}

func (s *Store) SeriesMetadataByID(ctx context.Context, series Series) (SeriesMetadata, error) {
	return readSeriesMetadata(ctx, s.db, series)
}

func readSeriesMetadata(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, series Series) (SeriesMetadata, error) {
	item, err := scanSeriesMetadataRow(db.QueryRowContext(ctx,
		`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id=?`, series.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return defaultSeriesMetadata(series), nil
	}
	if err != nil {
		return SeriesMetadata{}, err
	}
	if strings.TrimSpace(item.Title) == "" {
		item.Title = series.Name
	}
	if strings.TrimSpace(item.TitleSort) == "" {
		item.TitleSort = item.Title
	}
	return item, nil
}

func (s *Store) SeriesMetadatas(
	ctx context.Context,
	seriesList []Series,
) (map[string]SeriesMetadata, error) {
	out := make(map[string]SeriesMetadata, len(seriesList))
	if len(seriesList) == 0 {
		return out, nil
	}
	byID := make(map[string]Series, len(seriesList))
	ids := make([]string, 0, len(seriesList))
	for _, item := range seriesList {
		if _, exists := byID[item.ID]; exists {
			continue
		}
		byID[item.ID] = item
		out[item.ID] = defaultSeriesMetadata(item)
		ids = append(ids, item.ID)
	}
	for _, chunk := range chunkStrings(ids, sqlInChunkSize) {
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}
		query := ExpandInPlaceholders(`SELECT `+seriesMetadataColumns+
			` FROM series_metadata WHERE series_id IN (?...)`, len(args))
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				meta, err := scanSeriesMetadataRow(rows)
				if err != nil {
					return err
				}
				series := byID[meta.SeriesID]
				if strings.TrimSpace(meta.Title) == "" {
					meta.Title = series.Name
				}
				if strings.TrimSpace(meta.TitleSort) == "" {
					meta.TitleSort = meta.Title
				}
				out[meta.SeriesID] = meta
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// UpsertSeriesScrapedMetadata applies a scraped projection while respecting field locks.
func (s *Store) UpsertSeriesScrapedMetadata(ctx context.Context, series Series, incoming ScrapedMetadata) (SeriesMetadata, error) {
	return s.ApplyScrapedMetadata(ctx, series, incoming)
}

func (s *Store) ApplyScrapedMetadata(
	ctx context.Context,
	series Series,
	incoming ScrapedMetadata,
) (SeriesMetadata, error) {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return SeriesMetadata{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	_, booksChanged, err := s.applyScrapedMetadataTx(ctx, tx, series, incoming, false, false, nil, false)
	if err != nil {
		return SeriesMetadata{}, err
	}
	if err := mtx.Commit(); err != nil {
		return SeriesMetadata{}, err
	}
	if booksChanged {
		s.NotifyBookSearchDirty()
	}
	return s.SeriesMetadataByID(ctx, series)
}

func (s *Store) applyScrapedMetadataTx(ctx context.Context, tx *sql.Tx, series Series, incoming ScrapedMetadata, chain, replace bool, expectedSubjectID *int64, markUnmatched bool) (SeriesMetadata, bool, error) {
	scan := scanSeriesMetadataRow
	if chain {
		scan = scanRawSeriesMetadataRow
	}
	current, err := scan(tx.QueryRowContext(ctx,
		`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id=?`, series.ID))
	if errors.Is(err, sql.ErrNoRows) {
		current = defaultSeriesMetadata(series)
		if chain {
			current.Title, current.TitleSort, current.Status = "", "", ""
		}
	} else if err != nil {
		return SeriesMetadata{}, false, err
	}
	prevSubjectID := int64(0)
	if current.BgmSubjectID != nil {
		prevSubjectID = *current.BgmSubjectID
	}
	if expectedSubjectID != nil && *expectedSubjectID != prevSubjectID {
		return SeriesMetadata{}, false, ErrMetadataChanged
	}
	extSourceID := strings.TrimSpace(incoming.ExtSourceID)
	extEntryID := strings.TrimSpace(incoming.ExtEntryID)
	extCoverURL := strings.TrimSpace(incoming.ExtCoverURL)
	extCoverPath := strings.TrimSpace(incoming.ExtCoverPath)
	matchOrigin := strings.TrimSpace(incoming.MatchOrigin)

	automated, _ := ctx.Value(automaticMetadataKey{}).(bool)
	legacy := automated && chain && current.MatchOrigin == "" && (prevSubjectID > 0 || current.ExtEntryID != "")
	if legacy {
		matchOrigin = ""
		if current.ExtEntryID != "" {
			extSourceID, extEntryID, extCoverURL = current.ExtSourceID, current.ExtEntryID, current.ExtCoverURL
			if strings.HasPrefix(strings.ToLower(extCoverURL), "sqlite-blob://") {
				extCoverURL = ""
			}
		}
	}
	externalOnly := extSourceID != "" && incoming.SubjectID == 0
	rebindSubject := !chain && incoming.SubjectID > 0 && prevSubjectID != incoming.SubjectID &&
		(prevSubjectID > 0 || current.ExtEntryID != "")
	if !externalOnly {
		subj := incoming.SubjectID
		current.BgmSubjectID = &subj
	}
	if extSourceID != "" {
		if current.ExtSourceID != extSourceID || current.ExtEntryID != extEntryID || current.ExtCoverURL != extCoverURL {
			current.ExtCoverPath = ""
		}
		current.ExtSourceID, current.ExtEntryID, current.ExtCoverURL = extSourceID, extEntryID, extCoverURL
	} else if incoming.SubjectID > 0 || replace {
		current.ExtSourceID, current.ExtEntryID, current.ExtCoverURL, current.ExtCoverPath = "", "", "", ""
	}
	var booksChanged bool
	wasNSFW := current.IsNSFW
	if !externalOnly && prevSubjectID != incoming.SubjectID {
		current.BgmCoverURL, current.BgmCoverPath = "", ""
		current.TotalEpisodeCount = nil
		if prevSubjectID > 0 {
			booksChanged, err = clearSparseSeriesBangumiBinding(ctx, tx, series.ID)
			if err != nil {
				return SeriesMetadata{}, false, err
			}
		}
	}
	if extCoverPath != "" {
		current.ExtCoverPath = extCoverPath
	}
	if matchOrigin != "" {
		current.MatchOrigin = matchOrigin
	}
	current.ScrapeStatus = ScrapeStatusMatched
	if markUnmatched {
		if legacy {
			return SeriesMetadata{}, false, ErrMetadataChanged
		}
		current.ScrapeStatus = ScrapeStatusUnmatched
		current.MatchOrigin = ""
	}
	current.ScrapeCandidates = nil
	current.ScrapeConfidence = incoming.Confidence
	now := nowText()
	current.ScrapeSyncedAt = &now
	if !externalOnly {
		if incoming.CoverURL != "" && (!legacy || current.BgmCoverURL == "") {
			if current.BgmCoverURL != incoming.CoverURL {
				current.BgmCoverPath = ""
			}
			current.BgmCoverURL = incoming.CoverURL
		}
		if !legacy || current.BgmScore == nil {
			current.BgmScore = incoming.Score
		}
		if !legacy || current.BgmRank == nil {
			current.BgmRank = nil
			if incoming.Rank > 0 {
				current.BgmRank = &incoming.Rank
			}
		}
	}
	if !current.TitleSortLock && incoming.TitleSort == "" &&
		(current.TitleSort == "" || current.TitleSort == current.Title) {
		incoming.TitleSort = incoming.Title
	}
	if replace && !legacy {
		resetSeriesMatchFields(&current)
		if !current.TitleLock {
			current.titleSourceProjection = ""
		}
	} else if rebindSubject {
		resetSeriesReadingDirection(&current)
	}
	titleApplied := strings.TrimSpace(incoming.Title) != "" && !current.TitleLock &&
		(!legacy || strings.TrimSpace(current.Title) == "")
	if incoming.TitleFromGallery && !titleApplied && current.Title != "" {
		if incoming.Title != "" && incoming.Title != current.Title {
			incoming.AlternateTitles = append(incoming.AlternateTitles, AlternateTitle{Title: incoming.Title})
		}
		incoming.TitleSort = current.Title
	}
	applySeriesFields(&current, incoming, legacy)
	if titleApplied {
		current.titleSourceProjection = ""
		if owner := incoming.TitleSourceID; owner != "" {
			current.titleSourceProjection = owner + "\n" + current.Title
		} else if incoming.SubjectID > 0 {
			current.titleSourceProjection = "bangumi\n" + current.Title
		}
	}

	if !current.NSFWLock {
		current.IsNSFW = incoming.IsNSFW || ((legacy || externalOnly && prevSubjectID > 0) && current.IsNSFW)
		if !current.IsNSFW {
			current.IsNSFW, err = queryUnionHasNSFWSource(ctx, tx, series.ID)
			if err != nil {
				return SeriesMetadata{}, false, err
			}
		}
	}
	// Legitimate series-level safe projection demotes earlier automatic adult volume
	// projections before writing series_metadata so the single storage-layer
	// child->parent NSFW invariant holds without leaking R18 volumes.
	if cleared, err := clearAutomaticNSFWBooksForScrapeTx(ctx, tx, series.ID, wasNSFW, externalOnly, prevSubjectID, incoming, &current); err != nil {
		return SeriesMetadata{}, false, err
	} else {
		booksChanged = booksChanged || cleared
	}
	if err := saveSeriesMetadataTx(ctx, tx, &current, now); err != nil {
		return SeriesMetadata{}, false, err
	}
	return current, booksChanged, nil
}

// SeriesComicInfoBackfill contains series-level fields extracted during an
// authorized archive read. An NSFW indication can only raise the classification.
type SeriesComicInfoBackfill struct {
	Status           string
	Title            string
	TitleSort        string
	Summary          string
	Publisher        string
	Language         string
	ReleaseDate      string
	TotalBookCount   *int
	AgeRating        *int
	ReadingDirection string
	Genres           []string
	Tags             []string
	Authors          []Author
	Links            []Link
	SharingLabels    []string
	AlternateTitles  []AlternateTitle
	IsNSFW           bool
}

func (s *Store) BackfillSeriesMetadataFromComicInfo(ctx context.Context, seriesID string, patch SeriesComicInfoBackfill) error {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	current, err := scanRawSeriesMetadataRow(tx.QueryRowContext(ctx,
		`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id=?`, seriesID))
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM series WHERE id=?`, seriesID).Scan(&current.SeriesID); err != nil {
			return err
		}
		current.ScrapeStatus, current.CoverSource = ScrapeStatusNone, CoverSourceAuto
	} else if err != nil {
		return err
	}

	fields := ScrapedMetadata{
		Status: patch.Status, Title: patch.Title, TitleSort: patch.TitleSort, Summary: patch.Summary,
		Publisher: patch.Publisher, Language: patch.Language, ReleaseDate: patch.ReleaseDate,
		TotalBookCount: patch.TotalBookCount, AgeRating: patch.AgeRating, ReadingDirection: patch.ReadingDirection,
		Genres: patch.Genres, Tags: patch.Tags, Authors: patch.Authors, Links: patch.Links,
		SharingLabels: patch.SharingLabels, AlternateTitles: patch.AlternateTitles,
	}
	previousTitle := current.Title
	changed := applySeriesFields(&current, fields, true)
	if current.Title != previousTitle {
		current.titleSourceProjection = ""
	}
	if patch.IsNSFW && !current.IsNSFW && !current.NSFWLock && current.BgmSubjectID == nil && current.ExtEntryID == "" {
		current.IsNSFW, changed = true, true
	}
	if !changed {
		return nil
	}
	if err := saveSeriesMetadataTx(ctx, tx, &current, nowText()); err != nil {
		return err
	}
	return mtx.Commit()
}

func applySeriesFields(m *SeriesMetadata, incoming ScrapedMetadata, onlyEmpty bool) bool {
	changed := false
	for _, field := range []struct {
		dst    *string
		value  string
		locked bool
	}{
		{&m.Status, incoming.Status, m.StatusLock},
		{&m.Title, incoming.Title, m.TitleLock},
		{&m.TitleSort, incoming.TitleSort, m.TitleSortLock},
		{&m.Summary, incoming.Summary, m.SummaryLock},
		{&m.Publisher, incoming.Publisher, m.PublisherLock},
		{&m.Language, incoming.Language, m.LanguageLock},
		{&m.ReleaseDate, incoming.ReleaseDate, m.ReleaseDateLock},
	} {
		value := strings.TrimSpace(field.value)
		if value == "" || field.locked || (onlyEmpty && strings.TrimSpace(*field.dst) != "") {
			continue
		}
		if field.dst == &m.Status {
			value = normalizeSeriesStatus(value)
		}
		*field.dst, changed = value, true
	}
	direction := normalizeReadingDirection(incoming.ReadingDirection)
	if direction != "" && !m.ReadingDirLock &&
		(strings.TrimSpace(m.ReadingDirection) == "" ||
			!incoming.ReadingDirectionInferred && (!onlyEmpty || m.readingDirectionInferred)) &&
		(m.ReadingDirection != direction || m.readingDirectionInferred != incoming.ReadingDirectionInferred) {
		m.ReadingDirection, m.readingDirectionInferred, changed = direction, incoming.ReadingDirectionInferred, true
	}
	if incoming.TotalBookCount != nil && !m.TotalBookCountLock && (!onlyEmpty || m.TotalBookCount == nil) {
		m.TotalBookCount, changed = incoming.TotalBookCount, true
	}
	if incoming.SubjectID > 0 && incoming.TotalEpisodeCount != nil && *incoming.TotalEpisodeCount > 0 && (!onlyEmpty || m.TotalEpisodeCount == nil) {
		m.TotalEpisodeCount, changed = incoming.TotalEpisodeCount, true
	}
	if incoming.AgeRating != nil && !m.AgeRatingLock && (!onlyEmpty || m.AgeRating == nil) {
		m.AgeRating, changed = incoming.AgeRating, true
	}
	genres := applySeriesList(&m.Genres, incoming.Genres, m.GenresLock, onlyEmpty, cleanStringSlice)
	tags := applySeriesList(&m.Tags, incoming.Tags, m.TagsLock, onlyEmpty, cleanStringSlice)
	authors := applySeriesList(&m.Authors, incoming.Authors, m.AuthorsLock, onlyEmpty, cleanAuthors)
	titles := applySeriesList(&m.AlternateTitles, incoming.AlternateTitles, m.AlternateTitlesLock, onlyEmpty, cleanAlternateTitles)
	links := applySeriesList(&m.Links, incoming.Links, m.LinksLock, onlyEmpty, cleanWebLinks)
	labels := applySeriesList(&m.SharingLabels, incoming.SharingLabels, m.SharingLabelsLock, onlyEmpty, cleanStringSlice)
	return changed || genres || tags || authors || titles || links || labels
}

func applySeriesList[T any](dst *[]T, values []T, locked, onlyEmpty bool, clean func([]T) []T) bool {
	if values == nil || locked || (onlyEmpty && (len(*dst) != 0 || len(values) == 0)) {
		return false
	}
	*dst = clean(values)
	return true
}

func queryUnionHasNSFWSource(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, seriesID string) (bool, error) {
	var hasNSFWSource bool
	err := db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1
  FROM union_series_sources uss
  JOIN series_metadata ssm ON ssm.series_id=uss.source_series_id
  WHERE uss.union_series_id=? AND ssm.is_nsfw=1
) OR EXISTS (
  SELECT 1
  FROM union_series_sources uss
  JOIN books b ON b.series_id=uss.source_series_id
  JOIN book_metadata bm ON bm.book_id=b.id
  WHERE uss.union_series_id=? AND bm.bgm_is_nsfw=1
)`, seriesID, seriesID).Scan(&hasNSFWSource)
	return hasNSFWSource, err
}

func (s *Store) MarkSeriesScrapeStatus(
	ctx context.Context,
	series Series,
	status string,
	confidence float64,
) error {
	return s.MarkSeriesScrapeStatusWithNSFW(ctx, series, status, confidence, false)
}

func (s *Store) MarkSeriesScrapeStatusWithNSFW(
	ctx context.Context,
	series Series,
	status string,
	confidence float64,
	inferredNSFW bool,
) error {
	current, err := s.SeriesMetadataByID(ctx, series)
	if err != nil {
		return err
	}
	now := nowText()
	current.ScrapeStatus = status
	current.ScrapeConfidence = confidence
	current.ScrapeSyncedAt = &now
	if status != ScrapeStatusAmbiguous {
		current.ScrapeCandidates = nil
	}
	if !current.NSFWLock && inferredNSFW {
		current.IsNSFW = true
	}
	return s.saveSeriesMetadata(ctx, current, now)
}

func (s *Store) MarkSeriesAmbiguous(
	ctx context.Context,
	series Series,
	confidence float64,
	inferredNSFW bool,
	candidates []ScrapeCandidateSummary,
) error {
	current, err := s.SeriesMetadataByID(ctx, series)
	if err != nil {
		return err
	}
	// Never overwrite an already bound or manual/agent-origin series with ambiguous.
	if (current.BgmSubjectID != nil && *current.BgmSubjectID > 0) ||
		strings.TrimSpace(current.ExtEntryID) != "" ||
		current.MatchOrigin == "manual" || current.MatchOrigin == "agent" {
		return nil
	}
	now := nowText()
	current.ScrapeStatus = ScrapeStatusAmbiguous
	current.ScrapeConfidence = confidence
	current.ScrapeSyncedAt = &now
	current.ScrapeCandidates = cleanScrapeCandidates(candidates)
	if !current.NSFWLock && inferredNSFW {
		current.IsNSFW = true
	}
	return s.saveSeriesMetadata(ctx, current, now)
}

func (s *Store) ClearSeriesBangumiBinding(ctx context.Context, series Series) (SeriesMetadata, error) {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return SeriesMetadata{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	current, err := scanSeriesMetadataRow(tx.QueryRowContext(ctx,
		`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id=?`, series.ID))
	if errors.Is(err, sql.ErrNoRows) {
		current = defaultSeriesMetadata(series)
	} else if err != nil {
		return SeriesMetadata{}, err
	}
	current.BgmSubjectID = nil
	current.TotalEpisodeCount = nil
	current.ScrapeStatus = ScrapeStatusNone
	current.ScrapeConfidence = 0
	current.ScrapeCandidates = nil
	current.BgmCoverURL = ""
	current.BgmCoverPath = ""
	current.BgmScore = nil
	current.BgmRank = nil
	if current.ExtSourceID == "" {
		current.MatchOrigin = ""
	}
	if !current.NSFWLock {
		current.IsNSFW, err = queryUnionHasNSFWSource(ctx, tx, series.ID)
		if err != nil {
			return SeriesMetadata{}, err
		}
	}
	if !current.TitleLock {
		current.Title = series.Name
		current.titleSourceProjection = ""
	}
	if !current.TitleSortLock {
		current.TitleSort = series.Name
	}
	booksChanged, err := clearSparseSeriesBangumiBinding(ctx, tx, series.ID)
	if err != nil {
		return SeriesMetadata{}, err
	}
	if err := saveSeriesMetadataTx(ctx, tx, &current, nowText()); err != nil {
		return SeriesMetadata{}, err
	}
	if err := mtx.Commit(); err != nil {
		return SeriesMetadata{}, err
	}
	if booksChanged {
		s.NotifyBookSearchDirty()
	}
	return s.SeriesMetadataByID(ctx, series)
}

func (s *Store) PatchSeriesMetadata(
	ctx context.Context,
	series Series,
	patch SeriesMetadataPatch,
) (SeriesMetadata, error) {
	return s.patchSeriesMetadata(ctx, series, patch, nil)
}

type OneShotBookMetadataPatch struct {
	BookID string `json:"bookId"`
	BookMetadataPatch
}

var ErrInvalidOneShotBook = errors.New("bookId must identify the sole book of an effective one-shot series")

// PatchOneShotMetadata applies the series and sole book edits in one transaction.
func (s *Store) PatchOneShotMetadata(ctx context.Context, series Series, patch SeriesMetadataPatch, bookPatch OneShotBookMetadataPatch) (SeriesMetadata, error) {
	return s.patchSeriesMetadata(ctx, series, patch, &bookPatch)
}

func (s *Store) patchSeriesMetadata(
	ctx context.Context, series Series, patch SeriesMetadataPatch, bookPatch *OneShotBookMetadataPatch,
) (SeriesMetadata, error) {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return SeriesMetadata{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if bookPatch != nil {
		if err := validateOneShotBookPatch(ctx, tx, series.ID, bookPatch.BookID); err != nil {
			return SeriesMetadata{}, err
		}
	}
	current, err := readSeriesMetadata(ctx, tx, series)
	if err != nil {
		return SeriesMetadata{}, err
	}
	if patch.ExtSourceID != nil {
		nextSource := strings.TrimSpace(*patch.ExtSourceID)
		if current.ExtSourceID != nextSource {
			current.ExtCoverPath = ""
		}
		current.ExtSourceID = nextSource
	}
	if patch.ExtEntryID != nil {
		nextEntry := strings.TrimSpace(*patch.ExtEntryID)
		if current.ExtEntryID != nextEntry {
			current.ExtCoverPath = ""
		}
		current.ExtEntryID = nextEntry
	}
	if patch.ExtCoverURL != nil {
		nextURL := strings.TrimSpace(*patch.ExtCoverURL)
		if current.ExtCoverURL != nextURL {
			current.ExtCoverPath = ""
		}
		current.ExtCoverURL = nextURL
	}
	if patch.MatchOrigin != nil {
		current.MatchOrigin = strings.TrimSpace(*patch.MatchOrigin)
	}
	if patch.Status != nil {
		current.Status = normalizeSeriesStatus(*patch.Status)
	}
	if patch.StatusLock != nil {
		current.StatusLock = *patch.StatusLock
	}
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title == "" {
			title = series.Name
		}
		current.Title = title
		current.titleSourceProjection = ""
	}
	if patch.TitleLock != nil {
		current.TitleLock = *patch.TitleLock
	}
	if patch.TitleSort != nil {
		sortTitle := strings.TrimSpace(*patch.TitleSort)
		if sortTitle == "" {
			sortTitle = current.Title
		}
		current.TitleSort = sortTitle
	}
	if patch.TitleSortLock != nil {
		current.TitleSortLock = *patch.TitleSortLock
	}
	if patch.Summary != nil {
		current.Summary = strings.TrimSpace(*patch.Summary)
	}
	if patch.SummaryLock != nil {
		current.SummaryLock = *patch.SummaryLock
	}
	if patch.ReadingDirection != nil {
		current.ReadingDirection = normalizeReadingDirection(*patch.ReadingDirection)
		current.readingDirectionInferred = false
	}
	if patch.ReadingDirLock != nil {
		current.ReadingDirLock = *patch.ReadingDirLock
	}
	if patch.Publisher != nil {
		current.Publisher = strings.TrimSpace(*patch.Publisher)
	}
	if patch.PublisherLock != nil {
		current.PublisherLock = *patch.PublisherLock
	}
	if patch.ClearAgeRating {
		current.AgeRating = nil
	} else if patch.AgeRating != nil {
		if *patch.AgeRating < 0 {
			current.AgeRating = nil
		} else {
			v := *patch.AgeRating
			current.AgeRating = &v
		}
	}
	if patch.AgeRatingLock != nil {
		current.AgeRatingLock = *patch.AgeRatingLock
	}
	if patch.Language != nil {
		current.Language = strings.TrimSpace(*patch.Language)
	}
	if patch.LanguageLock != nil {
		current.LanguageLock = *patch.LanguageLock
	}
	if patch.ClearTotalBookCount {
		current.TotalBookCount = nil
	} else if patch.TotalBookCount != nil {
		if *patch.TotalBookCount <= 0 {
			current.TotalBookCount = nil
		} else {
			v := *patch.TotalBookCount
			current.TotalBookCount = &v
		}
	}
	if patch.TotalBookCountLock != nil {
		current.TotalBookCountLock = *patch.TotalBookCountLock
	}
	if patch.ReleaseDate != nil {
		current.ReleaseDate = strings.TrimSpace(*patch.ReleaseDate)
	}
	if patch.ReleaseDateLock != nil {
		current.ReleaseDateLock = *patch.ReleaseDateLock
	}
	if patch.Genres != nil {
		current.Genres = cleanStringSlice(*patch.Genres)
	}
	if patch.GenresLock != nil {
		current.GenresLock = *patch.GenresLock
	}
	if patch.Tags != nil {
		current.Tags = cleanStringSlice(*patch.Tags)
	}
	if patch.TagsLock != nil {
		current.TagsLock = *patch.TagsLock
	}
	if patch.Authors != nil {
		current.Authors = cleanAuthors(*patch.Authors)
	}
	if patch.AuthorsLock != nil {
		current.AuthorsLock = *patch.AuthorsLock
	}
	if patch.AlternateTitles != nil {
		current.AlternateTitles = cleanAlternateTitles(*patch.AlternateTitles)
	}
	if patch.AlternateTitlesLock != nil {
		current.AlternateTitlesLock = *patch.AlternateTitlesLock
	}
	if patch.Links != nil {
		current.Links = cleanWebLinks(*patch.Links)
	}
	if patch.LinksLock != nil {
		current.LinksLock = *patch.LinksLock
	}
	if patch.SharingLabels != nil {
		current.SharingLabels = cleanStringSlice(*patch.SharingLabels)
	}
	if patch.SharingLabelsLock != nil {
		current.SharingLabelsLock = *patch.SharingLabelsLock
	}
	if patch.IsNSFW != nil {
		current.IsNSFW = *patch.IsNSFW
	}
	if patch.NSFWLock != nil {
		current.NSFWLock = *patch.NSFWLock
	}
	if patch.CoverSource != nil {
		switch strings.ToLower(strings.TrimSpace(*patch.CoverSource)) {
		case CoverSourceBangumi:
			current.CoverSource = CoverSourceBangumi
		case CoverSourceBook:
			current.CoverSource = CoverSourceBook
		case "external", "ext":
			current.CoverSource = "external"
		default:
			current.CoverSource = CoverSourceAuto
		}
	}
	var booksChanged bool
	if !current.IsNSFW && (patch.IsNSFW != nil || (patch.NSFWLock != nil && *patch.NSFWLock)) {
		booksChanged, err = clearAutomaticNSFWBooksIfSafeTx(ctx, tx, series.ID)
		if err != nil {
			return SeriesMetadata{}, err
		}
	}
	if err := saveSeriesMetadataTx(ctx, tx, &current, nowText()); err != nil {
		return SeriesMetadata{}, err
	}
	if bookPatch != nil {
		changed, err := updateBookMetadataTx(ctx, tx, bookPatch.BookID, applyBookMetadataPatch(bookPatch.BookMetadataPatch))
		if err != nil {
			return SeriesMetadata{}, err
		}
		booksChanged = booksChanged || changed
	}
	saved, err := readSeriesMetadata(ctx, tx, series)
	if err != nil {
		return SeriesMetadata{}, err
	}
	if err := mtx.Commit(); err != nil {
		return SeriesMetadata{}, err
	}
	if booksChanged {
		s.NotifyBookSearchDirty()
	}
	return saved, nil
}

func validateOneShotBookPatch(ctx context.Context, tx *sql.Tx, seriesID, bookID string) error {
	var libraryID, providerType string
	var nsfw, valid bool
	err := tx.QueryRowContext(ctx, `
SELECT s.library_id,coalesce(l.provider_type,''),coalesce(m.is_nsfw,0),`+effectiveOneShotSQL+`
 AND EXISTS (SELECT 1 FROM books WHERE series_id=s.id AND id=?)
 AND NOT EXISTS (SELECT 1 FROM books WHERE series_id=s.id AND id<>?)
FROM series s JOIN libraries l ON l.id=s.library_id AND l.enabled=1
LEFT JOIN series_metadata m ON m.series_id=s.id
WHERE s.id=? AND NOT EXISTS (SELECT 1 FROM union_layers WHERE member_library_id=l.id)`, bookID, bookID, seriesID).
		Scan(&libraryID, &providerType, &nsfw, &valid)
	if err != nil {
		return err
	}
	if scope, ok := UserScopeFromContext(ctx); ok && (!scope.AllowsLibraryWithProvider(libraryID, providerType) || (nsfw && !scope.EffectiveShowNSFW())) {
		return sql.ErrNoRows
	}
	if !valid {
		return ErrInvalidOneShotBook
	}
	return nil
}

func (s *Store) SetSeriesBgmCoverPath(ctx context.Context, seriesID string, subjectID int64, fileName string) error {
	fileName = strings.TrimSpace(fileName)
	_, err := s.db.ExecContext(ctx,
		`UPDATE series_metadata SET bgm_cover_path=?,updated_at=?
WHERE series_id=? AND bgm_subject_id=? AND bgm_cover_path<>?`,
		fileName, nowText(), seriesID, subjectID, fileName)
	return err
}

func (s *Store) SetSeriesExtCoverPath(ctx context.Context, seriesID, filePath string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE series_metadata SET ext_cover_path=?,updated_at=? WHERE series_id=?`,
		strings.TrimSpace(filePath), nowText(), seriesID)
	return err
}

func (s *Store) SaveSeriesMetadata(ctx context.Context, m SeriesMetadata) error {
	m.titleSourceProjection = ""
	if m.CoverSource == "" {
		m.CoverSource = CoverSourceAuto
	}
	if m.Status == "" {
		m.Status = "ONGOING"
	}
	m.ReadingDirection = normalizeReadingDirection(m.ReadingDirection)
	if m.ReadingDirection == "" {
		m.readingDirectionInferred = false
	}
	if m.ScrapeStatus == "" {
		m.ScrapeStatus = ScrapeStatusNone
	}
	return s.saveSeriesMetadata(ctx, m, nowText())
}

func (s *Store) ClearSeriesExternalBinding(ctx context.Context, series Series) (SeriesMetadata, error) {
	metadata, _, err := s.ClearSeriesExternalBindingWithCoverRefs(ctx, series)
	return metadata, err
}

// ClearSeriesExternalBindingWithCoverRefs returns distinct imported references
// removed from this series. Use IsImportedCoverRefReferenced before reclaiming a file.
func (s *Store) ClearSeriesExternalBindingWithCoverRefs(ctx context.Context, series Series) (SeriesMetadata, []string, error) {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return SeriesMetadata{}, nil, err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	current, err := scanSeriesMetadataRow(tx.QueryRowContext(ctx,
		`SELECT `+seriesMetadataColumns+` FROM series_metadata WHERE series_id=?`, series.ID))
	if errors.Is(err, sql.ErrNoRows) {
		current = defaultSeriesMetadata(series)
	} else if err != nil {
		return SeriesMetadata{}, nil, err
	}
	if strings.TrimSpace(current.Title) == "" {
		current.Title = series.Name
		current.titleSourceProjection = ""
	}
	if strings.TrimSpace(current.TitleSort) == "" {
		current.TitleSort = current.Title
	}

	prevExtSourceID := strings.TrimSpace(current.ExtSourceID)
	current.ExtSourceID = ""
	current.ExtEntryID = ""
	current.ExtCoverURL = ""
	current.ExtCoverPath = ""
	booksChanged, err := resetExternalOnlySeriesFieldsTx(ctx, tx, series, &current)
	if err != nil {
		return SeriesMetadata{}, nil, err
	}
	now := nowText()
	if err := saveSeriesMetadataTx(ctx, tx, &current, now); err != nil {
		return SeriesMetadata{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE book_metadata
SET ext_source_id='',
    ext_entry_id='',
    ext_cover_url='',
    ext_cover_path='',
    cover_source=CASE WHEN cover_source='ext' THEN 'auto' ELSE cover_source END,
    match_origin=CASE WHEN bgm_subject_id<=0 AND match_origin<>'manual_unmatched' THEN '' ELSE match_origin END,
    updated_at=?
WHERE book_id IN (SELECT id FROM books WHERE series_id=?)
  AND match_origin NOT IN ('manual','agent')
  AND ext_source_id<>'bangumi'
  AND ext_source_id NOT IN (SELECT id FROM metadata_sources WHERE kind='bangumi_archive')
  AND NOT EXISTS (SELECT 1 FROM book_source_bindings sb WHERE sb.book_id=book_metadata.book_id
   AND sb.source_id=book_metadata.ext_source_id AND sb.match_origin IN ('manual','agent'))
  AND ((ext_source_id<>'' AND ext_source_id=?) OR ext_cover_url GLOB 'sqlite-blob://*' OR EXISTS (
   SELECT 1 FROM book_source_bindings sb WHERE sb.book_id=book_metadata.book_id AND sb.source_id=book_metadata.ext_source_id
  ))`, now, series.ID, prevExtSourceID); err != nil {
		return SeriesMetadata{}, nil, err
	}
	refs, err := clearSparseSeriesExternalBinding(ctx, tx, series.ID)
	if err != nil {
		return SeriesMetadata{}, nil, err
	}
	if err := mtx.Commit(); err != nil {
		return SeriesMetadata{}, nil, err
	}
	if booksChanged {
		s.NotifyBookSearchDirty()
	}
	metadata, err := s.SeriesMetadataByID(ctx, series)
	return metadata, refs, err
}

type automaticMetadataKey struct{}

// WithAutomaticMetadata protects a batch write from changes to visibility,
// manual bindings, and field locks that arrive while a match is in flight.
func WithAutomaticMetadata(ctx context.Context) context.Context {
	return context.WithValue(ctx, automaticMetadataKey{}, true)
}

type rematchLegacyKey struct{}

var ErrMetadataChanged = errors.New("series metadata changed during automatic scraping")

func (s *Store) saveSeriesMetadata(ctx context.Context, m SeriesMetadata, now string) error {
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	if err := saveSeriesMetadataTx(ctx, tx, &m, now); err != nil {
		return err
	}
	return mtx.Commit()
}

func clearAutomaticNSFWBooksForScrapeTx(
	ctx context.Context,
	tx *sql.Tx,
	seriesID string,
	wasNSFW, externalOnly bool,
	prevSubjectID int64,
	incoming ScrapedMetadata,
	current *SeriesMetadata,
) (bool, error) {
	if current == nil || current.IsNSFW {
		return false, nil
	}
	sameOrExternalDemote := wasNSFW && (externalOnly || prevSubjectID == incoming.SubjectID)
	freshSafeBind := !externalOnly && prevSubjectID == 0 && incoming.SubjectID > 0 && !incoming.IsNSFW
	if !sameOrExternalDemote && !freshSafeBind {
		return false, nil
	}
	return clearAutomaticNSFWBooksIfSafeTx(ctx, tx, seriesID)
}

// clearAutomaticNSFWBooksIfSafeTx demotes automatic R18 volume bindings before a
// legitimate series-level safe write, skipping demotion whenever any protected
// manual/agent R18 volume binding would keep the series NSFW or reject the lock.
func clearAutomaticNSFWBooksIfSafeTx(ctx context.Context, tx *sql.Tx, seriesID string) (bool, error) {
	hasProtected, err := seriesHasProtectedNSFWBookTx(ctx, tx, seriesID)
	if err != nil || hasProtected {
		return false, err
	}
	return clearAutomaticSeriesBookBangumi(ctx, tx, seriesID, true)
}

func resetExternalOnlySeriesFieldsTx(ctx context.Context, tx *sql.Tx, series Series, current *SeriesMetadata) (bool, error) {
	if current.BgmSubjectID != nil && *current.BgmSubjectID > 0 {
		return false, nil
	}
	current.ScrapeStatus = ScrapeStatusNone
	current.ScrapeConfidence = 0
	current.ScrapeCandidates = nil
	current.MatchOrigin = ""
	if !current.NSFWLock {
		hasNSFW, err := queryUnionHasNSFWSource(ctx, tx, series.ID)
		if err != nil {
			return false, err
		}
		current.IsNSFW = hasNSFW
	}
	if !current.TitleLock {
		current.Title = series.Name
		current.titleSourceProjection = ""
	}
	if !current.TitleSortLock {
		current.TitleSort = series.Name
	}
	if current.IsNSFW {
		return false, nil
	}
	return clearAutomaticNSFWBooksIfSafeTx(ctx, tx, series.ID)
}

func saveSeriesMetadataTx(ctx context.Context, tx *sql.Tx, m *SeriesMetadata, now string) error {
	if automated, _ := ctx.Value(automaticMetadataKey{}).(bool); automated {
		var origin, updatedAt, extEntryID string
		var bgmID int64
		err := tx.QueryRowContext(ctx, `
SELECT coalesce(sm.match_origin,''),coalesce(sm.updated_at,''),
       coalesce(sm.bgm_subject_id,0),coalesce(sm.ext_entry_id,'')
FROM series s JOIN libraries l ON l.id=s.library_id
LEFT JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.id=? AND l.enabled=1 AND NOT EXISTS (
 SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id
)`, m.SeriesID).Scan(&origin, &updatedAt, &bgmID, &extEntryID)
		allowLegacy, _ := ctx.Value(rematchLegacyKey{}).(bool)
		if errors.Is(err, sql.ErrNoRows) || origin == "manual" || origin == "agent" ||
			(!allowLegacy && origin == "" && (bgmID > 0 || extEntryID != "")) ||
			err == nil && updatedAt != "" && !parseTime(updatedAt).Equal(m.UpdatedAt) {
			return ErrMetadataChanged
		}
		if err != nil {
			return err
		}
	}

	return upsertSeriesMetadataAndTaxonomyTx(ctx, tx, m, now)
}

func upsertSeriesMetadataAndTaxonomyTx(ctx context.Context, tx *sql.Tx, m *SeriesMetadata, now string) error {
	if err := enforceSeriesNSFWForExistingBooksTx(ctx, tx, m); err != nil {
		return err
	}
	if m.CoverSource == "" {
		m.CoverSource = CoverSourceAuto
	}
	if m.Status == "" {
		m.Status = "ONGOING"
	}
	if m.ScrapeStatus == "" {
		m.ScrapeStatus = ScrapeStatusNone
	}
	genres := cleanStringSlice(m.Genres)
	tags := cleanStringSlice(m.Tags)
	authors := cleanAuthors(m.Authors)
	genresJSON, _ := json.Marshal(genres)
	tagsJSON, _ := json.Marshal(tags)
	authorsJSON, _ := json.Marshal(authors)
	altTitlesJSON, _ := json.Marshal(cleanAlternateTitles(m.AlternateTitles))
	linksJSON, _ := json.Marshal(cleanWebLinks(m.Links))
	sharingJSON, _ := json.Marshal(cleanStringSlice(m.SharingLabels))
	scrapeCandidatesJSON, _ := json.Marshal(cleanScrapeCandidates(m.ScrapeCandidates))

	var oldGenres, oldTags, oldAuthors string
	err := tx.QueryRowContext(ctx, `
SELECT genres_json,tags_json,authors_json FROM series_metadata WHERE series_id=?`, m.SeriesID).
		Scan(&oldGenres, &oldTags, &oldAuthors)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if equivalentMetadataJSON(oldGenres, genres, cleanStringSlice) {
		genresJSON = []byte(oldGenres)
	}
	if equivalentMetadataJSON(oldTags, tags, cleanStringSlice) {
		tagsJSON = []byte(oldTags)
	}
	if equivalentMetadataJSON(oldAuthors, authors, cleanAuthors) {
		authorsJSON = []byte(oldAuthors)
	}

	//nolint:gosec // G202: seriesMetadataColumns and seriesMetadataChangedSQL are package-static column lists
	res, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(
 `+seriesMetadataColumns+`
) VALUES(
 ?,?,?,?,?,?,?,
 ?,?,?,?,
 ?,?,?,?,?,
 ?,?,?,?,?,?,
 ?,?,?,?,
 ?,?,?,?,
 ?,?,?,?,?,
 ?,?,
 ?,?,?,?,
 ?,?,?,?,
 ?,?,?,?,?,?,?,?,?
)
ON CONFLICT(series_id) DO UPDATE SET
 bgm_subject_id=excluded.bgm_subject_id,
 ext_source_id=excluded.ext_source_id,
 ext_entry_id=excluded.ext_entry_id,
 ext_cover_url=excluded.ext_cover_url,
 ext_cover_path=excluded.ext_cover_path,
 match_origin=excluded.match_origin,
 scrape_status=excluded.scrape_status,
 scrape_confidence=excluded.scrape_confidence,
 scrape_synced_at=excluded.scrape_synced_at,
 scrape_candidates_json=excluded.scrape_candidates_json,
 cover_source=excluded.cover_source,
 bgm_cover_url=excluded.bgm_cover_url,
 bgm_cover_path=excluded.bgm_cover_path,
 bgm_score=excluded.bgm_score,
 bgm_rank=excluded.bgm_rank,
 status=excluded.status,status_lock=excluded.status_lock,
 title=excluded.title,title_lock=excluded.title_lock,
 title_sort=excluded.title_sort,title_sort_lock=excluded.title_sort_lock,
 summary=excluded.summary,summary_lock=excluded.summary_lock,
 reading_direction=excluded.reading_direction,reading_direction_lock=excluded.reading_direction_lock,
 publisher=excluded.publisher,publisher_lock=excluded.publisher_lock,
 age_rating=excluded.age_rating,age_rating_lock=excluded.age_rating_lock,
 language=excluded.language,language_lock=excluded.language_lock,
 total_book_count=excluded.total_book_count,total_book_count_lock=excluded.total_book_count_lock,
 total_episode_count=excluded.total_episode_count,
 release_date=excluded.release_date,release_date_lock=excluded.release_date_lock,
 genres_json=excluded.genres_json,genres_lock=excluded.genres_lock,
 tags_json=excluded.tags_json,tags_lock=excluded.tags_lock,
 authors_json=excluded.authors_json,authors_lock=excluded.authors_lock,
 alternate_titles_json=excluded.alternate_titles_json,alternate_titles_lock=excluded.alternate_titles_lock,
 links_json=excluded.links_json,links_lock=excluded.links_lock,
 sharing_labels_json=excluded.sharing_labels_json,sharing_labels_lock=excluded.sharing_labels_lock,
 is_nsfw=excluded.is_nsfw,nsfw_lock=excluded.nsfw_lock,
 updated_at=excluded.updated_at,reading_direction_inferred=excluded.reading_direction_inferred,
 title_source_projection=excluded.title_source_projection
WHERE `+seriesMetadataChangedSQL,
		m.SeriesID, nullableInt64Ptr(m.BgmSubjectID),
		strings.TrimSpace(m.ExtSourceID), strings.TrimSpace(m.ExtEntryID),
		strings.TrimSpace(m.ExtCoverURL), strings.TrimSpace(m.ExtCoverPath), strings.TrimSpace(m.MatchOrigin),
		m.ScrapeStatus, m.ScrapeConfidence, nullableStringPtr(m.ScrapeSyncedAt), string(scrapeCandidatesJSON),
		m.CoverSource, m.BgmCoverURL, m.BgmCoverPath, nullableFloat64Ptr(m.BgmScore), nullableIntPtr(m.BgmRank),
		m.Status, boolInt(m.StatusLock), m.Title, boolInt(m.TitleLock), m.TitleSort, boolInt(m.TitleSortLock),
		m.Summary, boolInt(m.SummaryLock), m.ReadingDirection, boolInt(m.ReadingDirLock),
		m.Publisher, boolInt(m.PublisherLock), nullableIntPtr(m.AgeRating), boolInt(m.AgeRatingLock),
		m.Language, boolInt(m.LanguageLock), nullableIntPtr(m.TotalBookCount), boolInt(m.TotalBookCountLock), nullableIntPtr(m.TotalEpisodeCount),
		m.ReleaseDate, boolInt(m.ReleaseDateLock),
		string(genresJSON), boolInt(m.GenresLock), string(tagsJSON), boolInt(m.TagsLock),
		string(authorsJSON), boolInt(m.AuthorsLock), string(altTitlesJSON), boolInt(m.AlternateTitlesLock),
		string(linksJSON), boolInt(m.LinksLock), string(sharingJSON), boolInt(m.SharingLabelsLock),
		boolInt(m.IsNSFW), boolInt(m.NSFWLock), now, boolInt(m.readingDirectionInferred), m.titleSourceProjection,
	)
	if err != nil {
		return err
	}

	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	for _, item := range []struct {
		table, columns, values, matches, previous, current string
	}{
		{"series_genres", "genre", "j.value", "genre=j.value", oldGenres, string(genresJSON)},
		{"series_tags", "tag", "j.value", "tag=j.value", oldTags, string(tagsJSON)},
		{"series_authors", "name,role", "j.value->>'name',j.value->>'role'",
			"name=j.value->>'name' AND role=j.value->>'role'", oldAuthors, string(authorsJSON)},
	} {
		if item.previous == item.current {
			continue
		}
		//nolint:gosec // G202: table/matches come from the inline static literal slice above
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+item.table+" WHERE series_id=? AND NOT EXISTS ("+
			"SELECT 1 FROM json_each(?) j WHERE "+item.matches+")", m.SeriesID, item.current); err != nil {
			return err
		}
		//nolint:gosec // G202: table/columns/values come from the inline static literal slice above
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO "+item.table+"(series_id,"+item.columns+") "+
			"SELECT ?,"+item.values+" FROM json_each(?) j", m.SeriesID, item.current); err != nil {
			return err
		}
	}
	return nil
}

var seriesMetadataChangedSQL = func() string {
	columns := make([]string, 0)
	for _, col := range strings.Split(seriesMetadataColumns, ",") {
		col = strings.TrimSpace(col)
		switch col {
		case "series_id", "updated_at", "scrape_synced_at":
			continue
		}
		columns = append(columns, col)
	}
	return metadataTupleDiff("series_metadata", "excluded", strings.Join(columns, ","))
}()

func metadataTupleDiff(left, right, columns string) string {
	return "(" + left + "." + strings.ReplaceAll(columns, ",", ","+left+".") + ") IS NOT (" +
		right + "." + strings.ReplaceAll(columns, ",", ","+right+".") + ")"
}

func metadataSetsEqual[T comparable](before, after []T) bool {
	if len(before) != len(after) {
		return false
	}
	set := make(map[T]struct{}, len(before))
	for _, value := range before {
		set[value] = struct{}{}
	}
	for _, value := range after {
		if _, exists := set[value]; !exists {
			return false
		}
	}
	return true
}

func preserveMetadataSet[T comparable](before, after []T, clean func([]T) []T) []T {
	after = clean(after)
	if metadataSetsEqual(clean(before), after) {
		return before
	}
	return after
}

func equivalentMetadataJSON[T comparable](raw string, values []T, clean func([]T) []T) bool {
	var before []T
	return json.Unmarshal([]byte(raw), &before) == nil && metadataSetsEqual(clean(before), values)
}

const (
	taxonomyGenreLimit            = 500
	taxonomyTagLimit              = 1000
	taxonomyPublisherLimit        = 1000
	taxonomyAuthorsTopLimit       = 500
	taxonomyAuthorsUnpagedLimit   = 2000
	narrowTaxonomySeriesThreshold = 5000
)

// asciiLower folds only ASCII A-Z to a-z so Go-side taxonomy merging and deduplication
// matches SQLite COLLATE NOCASE exactly (unlike strings.EqualFold / Unicode case folding).
func asciiLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

func compareASCIINocase(a, b string) int {
	la, lb := asciiLower(a), asciiLower(b)
	if la != lb {
		return strings.Compare(la, lb)
	}
	return strings.Compare(a, b)
}

func mergeASCIINocaseTags(a, b []string, limit int) []string {
	if limit <= 0 {
		return []string{}
	}
	out := make([]string, 0, min(len(a)+len(b), limit))
	lastFold := ""
	appendUniqueTag := func(val string) {
		val = strings.TrimSpace(val)
		if val == "" || len(out) >= limit {
			return
		}
		fold := asciiLower(val)
		if len(out) > 0 && fold == lastFold {
			return
		}
		out = append(out, val)
		lastFold = fold
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) && len(out) < limit {
		la, lb := asciiLower(a[i]), asciiLower(b[j])
		switch {
		case la < lb:
			appendUniqueTag(a[i])
			i++
		case lb < la:
			appendUniqueTag(b[j])
			j++
		default:
			if a[i] <= b[j] {
				appendUniqueTag(a[i])
			} else {
				appendUniqueTag(b[j])
			}
			i++
			j++
		}
	}
	for ; i < len(a) && len(out) < limit; i++ {
		appendUniqueTag(a[i])
	}
	for ; j < len(b) && len(out) < limit; j++ {
		appendUniqueTag(b[j])
	}
	return out
}

func taxonomyCacheKey(prefix string, requestedLibs, resolvedLibs []string) string {
	if len(requestedLibs) == 0 {
		return prefix
	}
	sorted := slices.Clone(resolvedLibs)
	slices.Sort(sorted)
	encoded, _ := json.Marshal(sorted)
	return prefix + ":" + string(encoded)
}

func (s *Store) resolveTaxonomyLibraries(ctx context.Context, libraryIDs []string) ([]string, bool, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return nil, false, err
	}
	libs, empty := intersectLibraryIDs(libraryIDs, enabledLibs)
	return libs, empty, nil
}

func (s *Store) isNarrowLibrarySubset(ctx context.Context, requestedLibs, resolvedLibs []string) (bool, error) {
	if len(requestedLibs) == 0 || len(resolvedLibs) == 0 {
		return false, nil
	}
	args := make([]any, 0, len(resolvedLibs)+1)
	for _, id := range resolvedLibs {
		args = append(args, id)
	}
	args = append(args, narrowTaxonomySeriesThreshold+1)
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM (SELECT 1 FROM series WHERE library_id IN `+Placeholders(len(resolvedLibs))+` LIMIT ?)`,
		args...,
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count <= narrowTaxonomySeriesThreshold, nil
}

func (s *Store) Genres(ctx context.Context, libraryIDs []string) ([]string, error) {
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, libraryIDs)
	if err != nil || empty {
		return []string{}, err
	}
	key := taxonomyCacheKey("taxonomy:genre", libraryIDs, libs)
	return shelfCached(ctx, s, key, false, func(ctx context.Context) ([]string, error) {
		return s.queryDistinctTaxonomyColumn(ctx, "series_genres", "genre", "idx_series_genres_genre", libraryIDs, libs, taxonomyGenreLimit)
	})
}

func (s *Store) Tags(ctx context.Context, libraryIDs []string) ([]string, error) {
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, libraryIDs)
	if err != nil || empty {
		return []string{}, err
	}
	key := taxonomyCacheKey("taxonomy:tag", libraryIDs, libs)
	return shelfCached(ctx, s, key, false, func(ctx context.Context) ([]string, error) {
		// Split series_tags and series_book_tags into two bounded, index-ordered early-stop queries
		// and merge in Go using pure ASCII case-folding (matching SQLite COLLATE NOCASE) instead of
		// an unbounded UNION ALL DISTINCT materialization that times out on 100k+ series catalogs. INVARIANT(§5.14)
		narrow, err := s.isNarrowLibrarySubset(ctx, libraryIDs, libs)
		if err != nil {
			return nil, err
		}
		seriesTags, err := s.queryDistinctTaxonomyColumnWithMode(ctx, "series_tags", "tag", "idx_series_tags_tag", libs, narrow, taxonomyTagLimit)
		if err != nil {
			return nil, err
		}
		bookTags, err := s.queryDistinctTaxonomyColumnWithMode(ctx, "series_book_tags", "tag", "idx_series_book_tags_nocase", libs, narrow, taxonomyTagLimit)
		if err != nil {
			return nil, err
		}
		return mergeASCIINocaseTags(seriesTags, bookTags, taxonomyTagLimit), nil
	})
}

// BookTags returns sorted, ASCII-case-deduplicated book-level tags visible to the caller.
// Supports global / library_id (backed by materialized series_book_tags + pinned shelf cache),
// series_id (primary-key point lookup with SeriesByID authorization + NSFW isolation),
// and readlist_id (visible member books' book_metadata.tags_json).
func (s *Store) BookTags(ctx context.Context, libraryIDs []string, seriesID, readListID string) ([]string, error) {
	seriesID = strings.TrimSpace(seriesID)
	readListID = strings.TrimSpace(readListID)
	if readListID != "" {
		return s.queryReadListBookTags(ctx, readListID, libraryIDs, seriesID)
	}
	if seriesID != "" {
		return s.querySeriesBookTags(ctx, seriesID, libraryIDs)
	}
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, libraryIDs)
	if err != nil || empty {
		return []string{}, err
	}
	key := taxonomyCacheKey("taxonomy:book_tag", libraryIDs, libs)
	return shelfCached(ctx, s, key, false, func(ctx context.Context) ([]string, error) {
		return s.queryDistinctTaxonomyColumn(ctx, "series_book_tags", "tag", "idx_series_book_tags_nocase", libraryIDs, libs, taxonomyTagLimit)
	})
}

func (s *Store) querySeriesBookTags(ctx context.Context, seriesID string, libraryIDs []string) ([]string, error) {
	series, err := s.SeriesByID(ctx, seriesID)
	if errors.Is(err, sql.ErrNoRows) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(libraryIDs) > 0 {
		reqLibs := cleanStringSliceCaseSensitive(libraryIDs)
		if !slices.Contains(reqLibs, series.LibraryID) {
			return []string{}, nil
		}
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tag
FROM series_book_tags
WHERE series_id=? AND tag<>''
ORDER BY tag COLLATE NOCASE ASC
LIMIT ?`, series.ID, taxonomyTagLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	raw := make([]string, 0)
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		raw = append(raw, tag)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return mergeASCIINocaseTags(raw, nil, taxonomyTagLimit), nil
}

func (s *Store) queryReadListBookTags(ctx context.Context, readListID string, libraryIDs []string, seriesID string) ([]string, error) {
	rl, err := s.ReadListByID(ctx, readListID)
	if errors.Is(err, sql.ErrNoRows) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, libraryIDs)
	if err != nil || empty {
		return []string{}, err
	}
	resolvedSeriesID := ""
	if seriesID != "" {
		series, err := s.SeriesByID(ctx, seriesID)
		if errors.Is(err, sql.ErrNoRows) {
			return []string{}, nil
		}
		if err != nil {
			return nil, err
		}
		resolvedSeriesID = series.ID
	}
	args := make([]any, 0, len(libs)+2)
	args = append(args, rl.ID)
	for _, id := range libs {
		args = append(args, id)
	}
	query := ExpandInPlaceholders(`
SELECT bm.tags_json
FROM readlist_books rb
JOIN books b ON b.id=rb.book_id
JOIN book_metadata bm ON bm.book_id=b.id
WHERE rb.readlist_id=? AND b.library_id IN (?...) AND bm.tags_json<>'' AND bm.tags_json<>'[]'`, len(libs))
	if resolvedSeriesID != "" {
		query += ` AND b.series_id=?`
		args = append(args, resolvedSeriesID)
	}
	if !s.ShowNSFW(ctx) {
		query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=b.series_id AND sm.is_nsfw=1)`
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make([]string, 0)
	for rows.Next() {
		var rawJSON string
		if err := rows.Scan(&rawJSON); err != nil {
			return nil, err
		}
		var tags []string
		if err := json.Unmarshal([]byte(rawJSON), &tags); err != nil {
			continue
		}
		for _, tag := range tags {
			if trimmed := strings.TrimSpace(tag); trimmed != "" {
				all = append(all, trimmed)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return []string{}, nil
	}
	slices.SortFunc(all, compareASCIINocase)
	return mergeASCIINocaseTags(all, nil, taxonomyTagLimit), nil
}

func (s *Store) Publishers(ctx context.Context, libraryIDs []string) ([]string, error) {
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, libraryIDs)
	if err != nil || empty {
		return []string{}, err
	}
	key := taxonomyCacheKey("taxonomy:publisher", libraryIDs, libs)
	return shelfCached(ctx, s, key, false, func(ctx context.Context) ([]string, error) {
		return s.queryPublishers(ctx, libraryIDs, libs)
	})
}

type AuthorQuery struct {
	LibraryIDs    []string
	CollectionIDs []string
	ReadListIDs   []string
	Search        string
	Role          string
	Page          int
	Size          int
	Unpaged       bool
}

type scrapeSummaryResult struct {
	matched, unmatched, ambiguous, total int64
}

func (s *Store) queryPublishers(ctx context.Context, requestedLibs, libs []string) ([]string, error) {
	if len(libs) == 0 {
		return []string{}, nil
	}
	narrow, err := s.isNarrowLibrarySubset(ctx, requestedLibs, libs)
	if err != nil {
		return nil, err
	}
	var query string
	args := make([]any, 0, len(libs)+1)
	for _, id := range libs {
		args = append(args, id)
	}
	args = append(args, taxonomyPublisherLimit)
	nsfwClause := ""
	if !s.ShowNSFW(ctx) {
		nsfwClause = ` AND sm.is_nsfw=0`
	}
	if narrow {
		query = `
SELECT sm.publisher
FROM series s
CROSS JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.library_id IN ` + Placeholders(len(libs)) + ` AND sm.publisher<>''` + nsfwClause + `
GROUP BY sm.publisher COLLATE NOCASE
ORDER BY sm.publisher COLLATE NOCASE ASC
LIMIT ?`
	} else {
		query = `
SELECT sm.publisher
FROM series_metadata sm INDEXED BY idx_series_metadata_pub_nsfw_series
CROSS JOIN series s ON s.id=sm.series_id
WHERE sm.publisher COLLATE NOCASE > ''` + nsfwClause + ` AND s.library_id IN ` + Placeholders(len(libs)) + `
GROUP BY sm.publisher COLLATE NOCASE
ORDER BY sm.publisher COLLATE NOCASE ASC
LIMIT ?`
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var val string
		if err := rows.Scan(&val); err != nil {
			return nil, err
		}
		out = append(out, val)
	}
	return out, rows.Err()
}

func (s *Store) Authors(
	ctx context.Context,
	libraryIDs []string,
	search, role string,
) ([]Author, error) {
	search = strings.TrimSpace(search)
	role = strings.TrimSpace(role)
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, libraryIDs)
	if err != nil || empty {
		return []Author{}, err
	}
	if search == "" && role == "" {
		key := taxonomyCacheKey("taxonomy:authors", libraryIDs, libs)
		return shelfCached(ctx, s, key, false, func(ctx context.Context) ([]Author, error) {
			return s.queryAuthorsTop(ctx, libraryIDs, libs, "", "", taxonomyAuthorsTopLimit)
		})
	}
	return s.queryAuthorsTop(ctx, libraryIDs, libs, search, role, taxonomyAuthorsTopLimit)
}

func (s *Store) queryAuthorsTop(
	ctx context.Context,
	requestedLibs, libs []string,
	search, role string,
	limit int,
) ([]Author, error) {
	if len(libs) == 0 {
		return []Author{}, nil
	}
	showNSFW := s.ShowNSFW(ctx)
	if search == "" {
		narrow, err := s.isNarrowLibrarySubset(ctx, requestedLibs, libs)
		if err != nil {
			return nil, err
		}
		clauses := make([]string, 0, 4)
		args := make([]any, 0, len(libs)+2)
		if narrow {
			clauses = append(clauses, `s.library_id IN `+Placeholders(len(libs)))
			for _, id := range libs {
				args = append(args, id)
			}
			if !showNSFW {
				clauses = append(clauses, `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`)
			}
			clauses = append(clauses, `sa.name<>''`)
			if role != "" {
				clauses = append(clauses, `sa.role=? COLLATE NOCASE`)
				args = append(args, strings.ToLower(role))
			}
			args = append(args, limit)
			query := `
SELECT sa.name, sa.role
FROM series s
CROSS JOIN series_authors sa ON sa.series_id=s.id
WHERE ` + strings.Join(clauses, " AND ") + `
GROUP BY sa.name COLLATE NOCASE, sa.role
ORDER BY sa.name COLLATE NOCASE ASC, sa.role ASC
LIMIT ?`
			return s.scanAuthorsQuery(ctx, query, args...)
		}
		clauses = append(clauses, `sa.name COLLATE NOCASE > ''`)
		clauses = append(clauses, `s.library_id IN `+Placeholders(len(libs)))
		for _, id := range libs {
			args = append(args, id)
		}
		if !showNSFW {
			clauses = append(clauses, `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`)
		}
		if role != "" {
			clauses = append(clauses, `sa.role=? COLLATE NOCASE`)
			args = append(args, strings.ToLower(role))
		}
		args = append(args, limit)
		// Drive from series_authors in idx_series_authors_name order so LIMIT stops early.
		query := `
SELECT sa.name, sa.role
FROM series_authors sa INDEXED BY idx_series_authors_name
CROSS JOIN series s ON s.id=sa.series_id
WHERE ` + strings.Join(clauses, " AND ") + `
GROUP BY sa.name COLLATE NOCASE, sa.role
ORDER BY sa.name COLLATE NOCASE ASC, sa.role ASC
LIMIT ?`
		return s.scanAuthorsQuery(ctx, query, args...)
	}

	clauses := []string{
		`sa.name<>''`,
		`s.library_id IN ` + Placeholders(len(libs)),
	}
	args := make([]any, 0, len(libs)+3)
	for _, id := range libs {
		args = append(args, id)
	}
	if !showNSFW {
		clauses = append(clauses, `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`)
	}
	folded := cjk.SearchKey(search)
	phrase := safeFTSQueryPhrase(search)
	if folded == "" || phrase == "" {
		return []Author{}, nil
	}
	if err := s.requireSearchFTSFresh(ctx, "s"); err != nil {
		return nil, err
	}
	fromClause := `FROM series s JOIN series_authors sa ON sa.series_id=s.id`
	clauses = append(clauses, `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)) AND cjk_contains(sa.name, ?)`)
	args = append(args, "authors_fts : "+phrase, folded)
	if role != "" {
		clauses = append(clauses, `sa.role=? COLLATE NOCASE`)
		args = append(args, strings.ToLower(role))
	}
	query := `
SELECT DISTINCT sa.name, sa.role
` + fromClause + `
WHERE ` + strings.Join(clauses, " AND ") + `
ORDER BY sa.name COLLATE NOCASE ASC, sa.role ASC
LIMIT ?`
	args = append(args, limit)
	out, err := s.scanAuthorsQuery(ctx, query, args...)
	if err != nil {
		return nil, s.handleSearchFTSQueryError(true, false, err)
	}
	return out, nil
}

func (s *Store) scanAuthorsQuery(ctx context.Context, query string, args ...any) ([]Author, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Author, 0)
	for rows.Next() {
		var item Author
		if err := rows.Scan(&item.Name, &item.Role); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) AuthorsPage(ctx context.Context, q AuthorQuery) ([]Author, int64, error) {
	if q.Page < 0 {
		q.Page = 0
	}
	if !q.Unpaged {
		q.Size = ClampSeriesPageSize(q.Size)
	}
	libs, empty, err := s.resolveTaxonomyLibraries(ctx, q.LibraryIDs)
	if err != nil || empty {
		return []Author{}, 0, err
	}
	search := strings.TrimSpace(q.Search)
	role := strings.TrimSpace(q.Role)
	if q.Unpaged && search == "" && len(q.CollectionIDs) == 0 && len(q.ReadListIDs) == 0 {
		if role == "" {
			key := taxonomyCacheKey("taxonomy:authors:v2", q.LibraryIDs, libs)
			items, err := shelfCached(ctx, s, key, false, func(ctx context.Context) ([]Author, error) {
				return s.queryAuthorsTop(ctx, q.LibraryIDs, libs, "", "", taxonomyAuthorsUnpagedLimit)
			})
			return items, int64(len(items)), err
		}
		items, err := s.queryAuthorsTop(ctx, q.LibraryIDs, libs, "", role, taxonomyAuthorsUnpagedLimit)
		return items, int64(len(items)), err
	}

	clauses := []string{
		`sa.name<>''`,
		`s.library_id IN ` + Placeholders(len(libs)),
	}
	args := make([]any, 0, len(libs)+4)
	for _, id := range libs {
		args = append(args, id)
	}
	if !s.ShowNSFW(ctx) {
		clauses = append(clauses, `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`)
	}
	userID := UserIDFromContext(ctx)
	if len(q.CollectionIDs) > 0 {
		cids := cleanStringSliceCaseSensitive(q.CollectionIDs)
		clauses = append(clauses, `s.id IN (SELECT cs.series_id FROM collection_series cs JOIN collections c ON c.id=cs.collection_id WHERE c.user_id=? AND cs.collection_id IN `+Placeholders(len(cids))+`)`)
		args = append(args, userID)
		for _, id := range cids {
			args = append(args, id)
		}
	}
	if len(q.ReadListIDs) > 0 {
		rids := cleanStringSliceCaseSensitive(q.ReadListIDs)
		clauses = append(clauses, `s.id IN (SELECT b.series_id FROM readlist_books rb JOIN readlists r ON r.id=rb.readlist_id JOIN books b ON b.id=rb.book_id WHERE r.user_id=? AND rb.readlist_id IN `+Placeholders(len(rids))+`)`)
		args = append(args, userID)
		for _, id := range rids {
			args = append(args, id)
		}
	}
	usedFTS := false
	if search != "" {
		folded := cjk.SearchKey(search)
		phrase := safeFTSQueryPhrase(search)
		if folded == "" || phrase == "" {
			return []Author{}, 0, nil
		}
		if err := s.requireSearchFTSFresh(ctx, "s"); err != nil {
			return nil, 0, err
		}
		usedFTS = true
		clauses = append(clauses, `s.rowid IN (SELECT f.rowid FROM series_search_fts f WHERE f.series_search_fts MATCH ? AND NOT EXISTS (SELECT 1 FROM search_fts_dirty _sd WHERE _sd.kind='s' AND _sd.row_id=f.rowid)) AND cjk_contains(sa.name, ?)`)
		args = append(args, "authors_fts : "+phrase, folded)
	}
	if role != "" {
		clauses = append(clauses, `sa.role=? COLLATE NOCASE`)
		args = append(args, strings.ToLower(role))
	}

	base := ` FROM series s JOIN series_authors sa ON sa.series_id=s.id WHERE ` + strings.Join(clauses, " AND ")
	var total int64
	if !q.Unpaged {
		if err := s.db.QueryRowContext(ctx,
			`SELECT count(*) FROM (SELECT DISTINCT sa.name, sa.role`+base+`)`, args...).Scan(&total); err != nil {
			if usedFTS {
				return nil, 0, s.handleSearchFTSQueryError(true, false, err)
			}
			return nil, 0, err
		}
		if total == 0 {
			return []Author{}, 0, nil
		}
	}

	query := `SELECT DISTINCT sa.name, sa.role` + base + ` ORDER BY sa.name COLLATE NOCASE ASC, sa.role ASC`
	queryArgs := append([]any(nil), args...)
	if !q.Unpaged {
		query += ` LIMIT ? OFFSET ?`
		queryArgs = append(queryArgs, q.Size, clampedPageOffset(q.Page, q.Size))
	} else {
		query += ` LIMIT ?`
		queryArgs = append(queryArgs, taxonomyAuthorsUnpagedLimit)
	}
	out, err := s.scanAuthorsQuery(ctx, query, queryArgs...)
	if err != nil {
		if usedFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return nil, 0, err
	}
	if q.Unpaged {
		total = int64(len(out))
	}
	return out, total, nil
}

func (s *Store) ScrapeSummary(ctx context.Context) (matched, unmatched, total int64, err error) {
	r, err := shelfCached(ctx, s, "scrape-summary", false, s.queryScrapeSummary)
	return r.matched, r.unmatched, r.total, err
}

func (s *Store) ScrapeSummaryDetailed(ctx context.Context) (matched, unmatched, ambiguous, total int64, err error) {
	r, err := shelfCached(ctx, s, "scrape-summary", false, s.queryScrapeSummary)
	return r.matched, r.unmatched, r.ambiguous, r.total, err
}

func (s *Store) queryScrapeSummary(ctx context.Context) (scrapeSummaryResult, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return scrapeSummaryResult{}, err
	}
	if len(enabledLibs) == 0 {
		return scrapeSummaryResult{}, nil
	}
	libPH := Placeholders(len(enabledLibs))
	libArgs := make([]any, 0, len(enabledLibs))
	for _, id := range enabledLibs {
		libArgs = append(libArgs, id)
	}

	var out scrapeSummaryResult
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM series WHERE library_id IN `+libPH, libArgs...).Scan(&out.total); err != nil {
		return scrapeSummaryResult{}, err
	}
	showNSFW := s.ShowNSFW(ctx)
	if !showNSFW {
		var nsfwSeries int64
		if err := s.db.QueryRowContext(ctx, `
SELECT count(*)
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.is_nsfw=1 AND s.library_id IN `+libPH, libArgs...).Scan(&nsfwSeries); err != nil {
			return scrapeSummaryResult{}, err
		}
		out.total = max(int64(0), out.total-nsfwSeries)
	}

	statusQuery := `
SELECT
 coalesce(sum(CASE WHEN sm.scrape_status='matched' THEN 1 ELSE 0 END), 0),
 coalesce(sum(CASE WHEN sm.scrape_status='unmatched' THEN 1 ELSE 0 END), 0),
 coalesce(sum(CASE WHEN sm.scrape_status='ambiguous' THEN 1 ELSE 0 END), 0)
FROM series s
CROSS JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.library_id IN ` + libPH + ` AND sm.scrape_status IN ('matched','unmatched','ambiguous')`
	if !showNSFW {
		statusQuery += ` AND sm.is_nsfw=0`
	}
	if err := s.db.QueryRowContext(ctx, statusQuery, libArgs...).Scan(&out.matched, &out.unmatched, &out.ambiguous); err != nil {
		return scrapeSummaryResult{}, err
	}
	return out, nil
}

func (s *Store) NSFWSeriesCount(ctx context.Context) (int64, error) {
	return shelfCached(ctx, s, "nsfw-series-count", false, s.queryNSFWSeriesCount)
}

func (s *Store) queryNSFWSeriesCount(ctx context.Context) (int64, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return 0, err
	}
	if len(enabledLibs) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(enabledLibs))
	for _, id := range enabledLibs {
		args = append(args, id)
	}
	var count int64
	err = s.db.QueryRowContext(ctx, `
SELECT count(*) FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.is_nsfw=1 AND s.library_id IN `+Placeholders(len(args)), args...).Scan(&count)
	return count, err
}

func (s *Store) queryDistinctTaxonomyColumn(
	ctx context.Context,
	table, column, indexName string,
	requestedLibs, libs []string,
	limit int,
) ([]string, error) {
	if len(libs) == 0 {
		return []string{}, nil
	}
	narrow, err := s.isNarrowLibrarySubset(ctx, requestedLibs, libs)
	if err != nil {
		return nil, err
	}
	return s.queryDistinctTaxonomyColumnWithMode(ctx, table, column, indexName, libs, narrow, limit)
}

func (s *Store) queryDistinctTaxonomyColumnWithMode(
	ctx context.Context,
	table, column, indexName string,
	libs []string,
	narrow bool,
	limit int,
) ([]string, error) {
	if len(libs) == 0 || limit <= 0 {
		return []string{}, nil
	}
	args := make([]any, 0, len(libs)+1)
	for _, id := range libs {
		args = append(args, id)
	}
	args = append(args, limit)
	nsfwClause := ""
	if !s.ShowNSFW(ctx) {
		nsfwClause = ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`
	}
	var query string
	if narrow {
		query = `
SELECT t.` + column + `
FROM series s
CROSS JOIN ` + table + ` t ON t.series_id=s.id
WHERE s.library_id IN ` + Placeholders(len(libs)) + nsfwClause + ` AND t.` + column + `<>''
GROUP BY t.` + column + ` COLLATE NOCASE
ORDER BY t.` + column + ` COLLATE NOCASE ASC
LIMIT ?`
	} else {
		query = `
SELECT t.` + column + `
FROM ` + table + ` t INDEXED BY ` + indexName + `
CROSS JOIN series s ON s.id=t.series_id
WHERE t.` + column + ` COLLATE NOCASE > '' AND s.library_id IN ` + Placeholders(len(libs)) + nsfwClause + `
GROUP BY t.` + column + ` COLLATE NOCASE
ORDER BY t.` + column + ` COLLATE NOCASE ASC
LIMIT ?`
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var val string
		if err := rows.Scan(&val); err != nil {
			return nil, err
		}
		out = append(out, val)
	}
	return out, rows.Err()
}

func normalizeSeriesStatus(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "ENDED":
		return "ENDED"
	case "ABANDONED":
		return "ABANDONED"
	case "HIATUS":
		return "HIATUS"
	default:
		return "ONGOING"
	}
}

func normalizeReadingDirection(value string) string {
	direction := strings.ToUpper(strings.TrimSpace(value))
	switch direction {
	case "LEFT_TO_RIGHT", "RIGHT_TO_LEFT", "VERTICAL", "WEBTOON":
		return direction
	default:
		return ""
	}
}

func cleanStringSlice(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out
}

func cleanAuthors(items []Author) []Author {
	out := make([]Author, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		name := strings.TrimSpace(item.Name)
		role := strings.ToLower(strings.TrimSpace(item.Role))
		if name == "" {
			continue
		}
		if role == "" {
			role = "writer"
		}
		key := strings.ToLower(name) + "\x00" + role
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, Author{Name: name, Role: role})
	}
	return out
}

func cleanAlternateTitles(items []AlternateTitle) []AlternateTitle {
	out := make([]AlternateTitle, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		title := strings.TrimSpace(item.Title)
		label := strings.TrimSpace(item.Label)
		if title == "" {
			continue
		}
		if label == "" {
			label = "别名"
		}
		key := strings.ToLower(label) + "\x00" + strings.ToLower(title)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, AlternateTitle{Label: label, Title: title})
	}
	return out
}

func cleanWebLinks(items []WebLink) []WebLink {
	out := make([]WebLink, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		label := strings.TrimSpace(item.Label)
		url := strings.TrimSpace(item.URL)
		if url == "" {
			continue
		}
		if label == "" {
			label = "Link"
		}
		if seen[url] {
			continue
		}
		seen[url] = true
		out = append(out, WebLink{Label: label, URL: url})
	}
	return out
}

func cleanScrapeCandidates(items []ScrapeCandidateSummary) []ScrapeCandidateSummary {
	out := make([]ScrapeCandidateSummary, 0, min(3, len(items)))
	seen := make(map[int64]bool, len(items))
	for _, item := range items {
		if item.SubjectID <= 0 || seen[item.SubjectID] {
			continue
		}
		seen[item.SubjectID] = true
		item.Name = strings.TrimSpace(item.Name)
		item.NameCN = strings.TrimSpace(item.NameCN)
		item.Authors = cleanStringSlice(item.Authors)
		item.PlatformLabel = strings.TrimSpace(item.PlatformLabel)
		item.CoverURL = strings.TrimSpace(item.CoverURL)
		item.Reason = strings.TrimSpace(item.Reason)
		if item.TotalVolumes != nil {
			v := *item.TotalVolumes
			if v > 0 {
				item.TotalVolumes = &v
			} else {
				item.TotalVolumes = nil
			}
		}
		if item.Score != nil {
			s := *item.Score
			item.Score = &s
		}
		out = append(out, item)
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullableInt64Ptr(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableFloat64Ptr(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableStringPtr(v *string) any {
	if v == nil || *v == "" {
		return nil
	}
	return *v
}
