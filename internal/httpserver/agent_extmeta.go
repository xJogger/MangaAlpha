package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

var (
	agentGalleryTokenPathRe = regexp.MustCompile(`(?i)(?:^|/)g/[0-9]+/[A-Za-z0-9_-]+(?:/|$)`)
	agentSensitiveQueryKeys = map[string]bool{
		"token":         true,
		"access_token":  true,
		"refresh_token": true,
		"auth":          true,
		"apikey":        true,
		"api_key":       true,
		"key":           true,
		"secret":        true,
		"password":      true,
		"passwd":        true,
		"pass":          true,
		"sig":           true,
		"signature":     true,
		"session":       true,
		"cookie":        true,
	}
)

func (s *Server) registerAgentExtMetaRoutes(ar chi.Router) {
	// Read-only series sparse binding query works even when extmeta manager is nil.
	ar.Get("/series/{seriesID}/metadata/bindings", s.agentGetSeriesMetadataBindings)

	// External metadata & multi-source scrape routes (read-only discovery + binding + scrape lifecycle).
	// Intentionally excludes source/repo CRUD and library chain mutation endpoints.
	ar.Group(func(mr chi.Router) {
		mr.Use(s.requireMetadata)

		mr.Get("/metadata/sources", s.agentListMetadataSources)
		mr.Get("/libraries/{libraryID}/metadata-sources", s.agentGetLibraryMetadataSources)

		mr.Get("/series/{seriesID}/metadata/candidates", s.agentSearchSeriesMetadataCandidates)
		mr.Put("/series/{seriesID}/metadata/binding", s.agentBindSeriesMetadata)
		mr.Delete("/series/{seriesID}/metadata/binding", s.agentClearSeriesMetadata)

		mr.Post("/metadata/scrape", s.agentStartMetadataScrape)
		mr.Get("/metadata/scrape-runs", s.agentListMetadataScrapeRuns)
		mr.Get("/metadata/scrape-runs/{runID}", s.agentGetMetadataScrapeRun)
	})
}

// agentMetadataSourceDTO is a strict whitelist representation of a metadata source.
// It intentionally omits server filesystem paths (localPath/sidecarPath/dbPath),
// upstream URLs (downloadUrl/manifestUrl/releaseApiUrl/onlineApiUrl), and raw error strings.
type agentMetadataSourceDTO struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	SchemaType      string `json:"schemaType,omitempty"`
	SchemaFormat    string `json:"schemaFormat,omitempty"`
	Description     string `json:"description,omitempty"`
	Enabled         bool   `json:"enabled"`
	Ready           bool   `json:"ready"`
	EntryCount      int64  `json:"entryCount"`
	FileSize        int64  `json:"fileSize,omitempty"`
	Version         string `json:"version,omitempty"`
	LastUpdatedAt   string `json:"lastUpdatedAt,omitempty"`
	LastCheckedAt   string `json:"lastCheckedAt,omitempty"`
	TagDictSourceID string `json:"tagDictSourceId,omitempty"`
	TagDisplayMode  string `json:"tagDisplayMode,omitempty"`
	TitleMode       string `json:"titleMode,omitempty"`
	NSFWRule        string `json:"nsfwRule,omitempty"`
	AutoUpdate      string `json:"autoUpdate,omitempty"`
	OnlineEnabled   bool   `json:"onlineEnabled"`
	ImportCovers    bool   `json:"importCovers"`
	WALWarning      bool   `json:"walWarning"`
	HasError        bool   `json:"hasError"`
	Builtin         bool   `json:"builtin,omitempty"`
}

type agentLibraryMetadataSourceDTO struct {
	Priority      int    `json:"priority"`
	SourceID      string `json:"sourceId"`
	Enabled       bool   `json:"enabled"`
	Name          string `json:"name"`
	Kind          string `json:"kind,omitempty"`
	SchemaFormat  string `json:"schemaFormat,omitempty"`
	SourceEnabled bool   `json:"sourceEnabled"`
	SourceReady   bool   `json:"sourceReady"`
	Ready         bool   `json:"ready"`
}

// agentExtMetaCandidateDTO is a strict whitelist representation of an external metadata candidate.
// It strips gallery tokens, raw upstream cover/source URLs, and rawFields (such as Komga local paths).
type agentExtMetaCandidateDTO struct {
	SourceID         string             `json:"sourceId"`
	EntryID          string             `json:"entryId"`
	Title            string             `json:"title"`
	DisplayTitle     string             `json:"displayTitle,omitempty"`
	TitleAlt         string             `json:"titleAlt,omitempty"`
	Authors          []string           `json:"authors,omitempty"`
	Category         string             `json:"category,omitempty"`
	Genres           []string           `json:"genres,omitempty"`
	Tags             []string           `json:"tags,omitempty"`
	Summary          string             `json:"summary,omitempty"`
	Rating           float64            `json:"rating,omitempty"`
	PostedAt         int64              `json:"postedAt,omitempty"`
	IsNSFW           bool               `json:"isNsfw"`
	Status           string             `json:"status,omitempty"`
	TitleSort        string             `json:"titleSort,omitempty"`
	Publisher        string             `json:"publisher,omitempty"`
	Language         string             `json:"language,omitempty"`
	ReleaseDate      string             `json:"releaseDate,omitempty"`
	TotalBookCount   *int               `json:"totalBookCount,omitempty"`
	AgeRating        *int               `json:"ageRating,omitempty"`
	ReadingDirection string             `json:"readingDirection,omitempty"`
	SharingLabels    []string           `json:"sharingLabels,omitempty"`
	HasCover         bool               `json:"hasCover"`
	Links            []extmeta.OpenLink `json:"links,omitempty"`
}

type agentSeriesSourceBindingDTO struct {
	SourceID    string  `json:"sourceId"`
	SourceName  string  `json:"sourceName,omitempty"`
	SourceKind  string  `json:"sourceKind,omitempty"`
	EntryID     string  `json:"entryId"`
	MatchOrigin string  `json:"matchOrigin"`
	Confidence  float64 `json:"confidence"`
	UpdatedAt   string  `json:"updatedAt,omitempty"`
}

type agentMetadataScrapeRunDetailDTO struct {
	extmeta.ScrapeRun
	OnlineEnrich extmeta.OnlineStatus `json:"onlineEnrich"`
}

func agentSourceVersionSummary(src database.MetadataSource) string {
	if v := strings.TrimSpace(src.RemoteUpdatedAt); v != "" {
		return v
	}
	if sha := strings.TrimSpace(src.LocalSHA256); sha != "" {
		if len(sha) > 12 {
			sha = sha[:12]
		}
		return "sha256:" + sha
	}
	return strings.TrimSpace(src.LastUpdatedAt)
}

func toAgentMetadataSourceDTO(view extmeta.SourceView, bangumiReady bool) agentMetadataSourceDTO {
	src := view.MetadataSource
	schemaType := strings.TrimSpace(src.SchemaType)
	if strings.EqualFold(schemaType, "auto") {
		schemaType = strings.TrimSpace(view.SchemaFormat)
	}
	ready := src.Ready
	if src.Kind == extmeta.KindBangumiArchive {
		ready = src.Ready && bangumiReady
	}
	return agentMetadataSourceDTO{
		ID:              src.ID,
		Name:            src.Name,
		Kind:            src.Kind,
		SchemaType:      schemaType,
		SchemaFormat:    strings.TrimSpace(view.SchemaFormat),
		Description:     src.Description,
		Enabled:         src.Enabled,
		Ready:           ready,
		EntryCount:      src.EntryCount,
		FileSize:        src.FileSize,
		Version:         agentSourceVersionSummary(src),
		LastUpdatedAt:   src.LastUpdatedAt,
		LastCheckedAt:   src.LastCheckedAt,
		TagDictSourceID: src.TagDictSourceID,
		TagDisplayMode:  src.TagDisplayMode,
		TitleMode:       src.TitleMode,
		NSFWRule:        src.NSFWRule,
		AutoUpdate:      src.AutoUpdate,
		OnlineEnabled:   src.OnlineEnabled,
		ImportCovers:    src.ImportCovers,
		WALWarning:      view.WALWarning,
		HasError:        strings.TrimSpace(src.LastError) != "",
	}
}

func (s *Server) agentBuiltinBangumiSourceDTO(allSources []database.MetadataSource) agentMetadataSourceDTO {
	enabled := true
	name := "Bangumi (内置离线库)"
	for _, src := range allSources {
		if src.ID == extmeta.TargetSourceBangumi {
			enabled = src.Enabled
			if strings.TrimSpace(src.Name) != "" {
				name = src.Name
			}
			break
		}
	}
	var arch bangumi.ArchiveStatus
	if s.bangumi != nil {
		arch = s.bangumi.ArchiveStatus()
	}
	version := strings.TrimSpace(arch.DumpName)
	if version == "" {
		version = strings.TrimSpace(arch.DumpCreatedAt)
	}
	return agentMetadataSourceDTO{
		ID:            extmeta.TargetSourceBangumi,
		Name:          name,
		Kind:          extmeta.KindBangumiArchive,
		Enabled:       enabled,
		Ready:         enabled && arch.Ready,
		EntryCount:    arch.SubjectCount,
		Version:       version,
		LastUpdatedAt: strings.TrimSpace(arch.ImportedAt),
		LastCheckedAt: strings.TrimSpace(arch.LastCheckAt),
		HasError:      strings.TrimSpace(arch.LastError) != "",
		Builtin:       true,
	}
}

func (s *Server) agentListMetadataSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	sources, err := s.store.ListMetadataSources(ctx, kind)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	allSources := sources
	if kind != "" {
		if all, aErr := s.store.ListMetadataSources(ctx, ""); aErr == nil {
			allSources = all
		}
	}
	bangumiReady := s.bangumi != nil && s.bangumi.ArchiveStatus().Ready
	views := s.metadata.SourceViews(ctx, sources)
	items := make([]agentMetadataSourceDTO, 0, len(views))
	for _, v := range views {
		items = append(items, toAgentMetadataSourceDTO(v, bangumiReady))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sources":        items,
		"builtinBangumi": s.agentBuiltinBangumiSourceDTO(allSources),
	})
}

func (s *Server) agentGetLibraryMetadataSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	libraryID := strings.TrimSpace(chi.URLParam(r, "libraryID"))
	lib, err := s.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if r.URL.Query().Get("include_hidden") == "false" && !lib.Enabled {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return
	}

	configured, err := s.store.ListLibraryMetadataSources(ctx, lib.ID)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	chainState, err := s.store.GetLibraryMetadataChainState(ctx, lib.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.metadataError(w, err)
		return
	}
	if !lib.Enabled {
		chainState.NeedsRematch = false
	}
	allSources, err := s.store.ListMetadataSources(ctx, "")
	if err != nil {
		s.metadataError(w, err)
		return
	}
	bangumiReady := s.bangumi != nil && s.bangumi.ArchiveStatus().Ready
	builtinBgm := s.agentBuiltinBangumiSourceDTO(allSources)
	views := s.metadata.SourceViews(ctx, allSources)
	byID := make(map[string]agentMetadataSourceDTO, len(views))
	for _, view := range views {
		dto := toAgentMetadataSourceDTO(view, bangumiReady)
		byID[dto.ID] = dto
	}

	isDefault := len(configured) == 0
	if isDefault {
		if defIDs, dErr := s.store.GetDefaultMetadataChain(ctx); dErr == nil && len(defIDs) > 0 {
			configured = make([]database.LibraryMetadataSource, 0, len(defIDs))
			for idx, cid := range defIDs {
				configured = append(configured, database.LibraryMetadataSource{
					LibraryID: lib.ID,
					SourceID:  cid,
					Priority:  idx + 1,
					Enabled:   true,
				})
			}
		}
	}
	chain := make([]agentLibraryMetadataSourceDTO, 0, max(1, len(configured)))
	hasReadySource := false

	if len(configured) == 0 {
		ready := builtinBgm.Enabled && builtinBgm.Ready
		if ready {
			hasReadySource = true
		}
		chain = append(chain, agentLibraryMetadataSourceDTO{
			Priority:      1,
			SourceID:      extmeta.TargetSourceBangumi,
			Enabled:       true,
			Name:          builtinBgm.Name,
			Kind:          builtinBgm.Kind,
			SourceEnabled: builtinBgm.Enabled,
			SourceReady:   builtinBgm.Ready,
			Ready:         ready,
		})
	} else {
		for _, link := range configured {
			item := agentLibraryMetadataSourceDTO{
				Priority: link.Priority,
				SourceID: link.SourceID,
				Enabled:  link.Enabled,
			}
			switch {
			case link.SourceID == extmeta.TargetSourceBangumi:
				item.Name = builtinBgm.Name
				item.Kind = builtinBgm.Kind
				item.SourceEnabled = builtinBgm.Enabled
				item.SourceReady = builtinBgm.Ready
				item.Ready = link.Enabled && builtinBgm.Enabled && builtinBgm.Ready
			default:
				if src, ok := byID[link.SourceID]; ok {
					item.Name = src.Name
					item.Kind = src.Kind
					item.SchemaFormat = src.SchemaFormat
					item.SourceEnabled = src.Enabled
					item.SourceReady = src.Ready
					item.Ready = link.Enabled && src.Enabled && src.Ready
				} else {
					item.Name = link.SourceName
					item.Kind = link.SourceKind
					item.SourceEnabled = link.SourceEnabled
					item.SourceReady = link.SourceReady
					item.Ready = false
				}
			}
			if item.Ready {
				hasReadySource = true
			}
			chain = append(chain, item)
		}
	}

	chainState.LibraryID = lib.PublicID()
	resp := map[string]any{
		"libraryId":      lib.PublicID(),
		"libraryName":    lib.Name,
		"enabled":        lib.Enabled,
		"hidden":         !lib.Enabled,
		"isDefault":      isDefault,
		"hasReadySource": hasReadySource,
		"chainState":     chainState,
		"sources":        chain,
	}
	if lib.UnionParentID != "" {
		resp["unionParentId"] = s.publicLibraryID(ctx, lib.UnionParentID)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) agentSearchSeriesMetadataCandidates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	internalSeriesID, err := s.store.ResolveSeriesID(ctx, strings.TrimSpace(chi.URLParam(r, "seriesID")))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	query := r.URL.Query()
	sourceID := strings.TrimSpace(query.Get("sourceId"))
	if sourceID == "" {
		sourceID = extmeta.TargetSourceBangumi
	}
	res, err := s.metadata.SearchCandidates(ctx, internalSeriesID, sourceID, query.Get("q"))
	if err != nil {
		s.metadataError(w, err)
		return
	}

	var sanitized any
	switch typed := res.Candidates.(type) {
	case []*extmeta.Entry:
		out := make([]agentExtMetaCandidateDTO, 0, len(typed))
		for _, entry := range typed {
			if entry == nil {
				continue
			}
			out = append(out, sanitizeAgentExtMetaCandidate(sourceID, entry))
		}
		sanitized = out
	case []bangumi.SubjectCandidate:
		out := make([]bangumi.SubjectCandidate, len(typed))
		for i, c := range typed {
			c.CoverURL = sanitizeAgentSafeURL(c.CoverURL)
			out[i] = c
		}
		sanitized = out
	default:
		sanitized = []agentExtMetaCandidateDTO{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"seriesId":   s.publicSeriesID(ctx, internalSeriesID),
		"sourceId":   res.SourceID,
		"parsed":     res.Parsed,
		"candidates": sanitized,
	})
}

func sanitizeAgentExtMetaCandidate(fallbackSourceID string, entry *extmeta.Entry) agentExtMetaCandidateDTO {
	sourceID := strings.TrimSpace(entry.SourceID)
	if sourceID == "" {
		sourceID = fallbackSourceID
	}
	var genres []string
	if rawGenres, ok := entry.RawFields["genres"].([]string); ok && len(rawGenres) > 0 {
		genres = append([]string(nil), rawGenres...)
	}
	var links []extmeta.OpenLink
	if len(entry.Links) > 0 {
		links = make([]extmeta.OpenLink, 0, len(entry.Links))
		for _, lk := range entry.Links {
			if safe := sanitizeAgentSafeURL(lk.URL); safe != "" {
				links = append(links, extmeta.OpenLink{
					Label: strings.TrimSpace(lk.Label),
					URL:   safe,
				})
			}
		}
		if len(links) == 0 {
			links = nil
		}
	}
	return agentExtMetaCandidateDTO{
		SourceID:         sourceID,
		EntryID:          strings.TrimSpace(entry.EntryID),
		Title:            strings.TrimSpace(entry.Title),
		TitleAlt:         strings.TrimSpace(entry.TitleAlt),
		DisplayTitle:     entry.DisplayTitle,
		Authors:          append([]string(nil), entry.Authors...),
		Category:         strings.TrimSpace(entry.Category),
		Genres:           genres,
		Tags:             append([]string(nil), entry.Tags...),
		Summary:          strings.TrimSpace(entry.Summary),
		Rating:           entry.Rating,
		PostedAt:         entry.PostedAt,
		IsNSFW:           entry.IsNSFW,
		Status:           strings.TrimSpace(entry.Status),
		TitleSort:        strings.TrimSpace(entry.TitleSort),
		Publisher:        strings.TrimSpace(entry.Publisher),
		Language:         strings.TrimSpace(entry.Language),
		ReleaseDate:      strings.TrimSpace(entry.ReleaseDate),
		TotalBookCount:   entry.TotalBookCount,
		AgeRating:        entry.AgeRating,
		ReadingDirection: strings.TrimSpace(entry.ReadingDirection),
		SharingLabels:    append([]string(nil), entry.SharingLabels...),
		HasCover:         entry.HasCoverBlob || strings.TrimSpace(entry.CoverURL) != "",
		Links:            links,
	}
}

func sanitizeAgentSafeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if u.User != nil {
		return ""
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".lan") {
		return ""
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return ""
		}
		if ip.Is4() {
			b := ip.As4()
			if b[0] == 0 || (b[0] == 100 && b[1] >= 64 && b[1] <= 127) || (b[0] == 198 && (b[1] == 18 || b[1] == 19)) || b[0] >= 240 {
				return ""
			}
		}
	} else if net.ParseIP(host) != nil {
		return ""
	}
	if agentGalleryTokenPathRe.MatchString(u.Path) {
		return ""
	}
	for k := range u.Query() {
		if agentSensitiveQueryKeys[strings.ToLower(strings.TrimSpace(k))] {
			return ""
		}
	}
	return u.String()
}

func sanitizeAgentSeriesMetadata(meta database.SeriesMetadata) database.SeriesMetadata {
	if len(meta.Links) > 0 {
		links := make([]database.WebLink, 0, len(meta.Links))
		for _, lk := range meta.Links {
			if safe := sanitizeAgentSafeURL(lk.URL); safe != "" {
				links = append(links, database.WebLink{
					Label: strings.TrimSpace(lk.Label),
					URL:   safe,
				})
			}
		}
		meta.Links = links
	} else if meta.Links != nil {
		meta.Links = []database.WebLink{}
	}
	if meta.BgmCoverURL != "" {
		meta.BgmCoverURL = sanitizeAgentSafeURL(meta.BgmCoverURL)
	}
	if len(meta.ScrapeCandidates) > 0 {
		cands := make([]database.ScrapeCandidateSummary, 0, len(meta.ScrapeCandidates))
		for _, c := range meta.ScrapeCandidates {
			if c.CoverURL != "" {
				c.CoverURL = sanitizeAgentSafeURL(c.CoverURL)
			}
			if c.Authors == nil {
				c.Authors = []string{}
			}
			cands = append(cands, c)
		}
		meta.ScrapeCandidates = cands
	} else {
		meta.ScrapeCandidates = []database.ScrapeCandidateSummary{}
	}
	return meta
}

func (s *Server) agentSeriesSourceBindings(ctx context.Context, seriesID string) []agentSeriesSourceBindingDTO {
	rows, err := s.store.ListSeriesSourceBindings(ctx, seriesID)
	if err != nil || len(rows) == 0 {
		return []agentSeriesSourceBindingDTO{}
	}
	srcByID := make(map[string]database.MetadataSource)
	if sources, sErr := s.store.ListMetadataSources(ctx, ""); sErr == nil {
		for _, src := range sources {
			srcByID[src.ID] = src
		}
	}
	out := make([]agentSeriesSourceBindingDTO, 0, len(rows))
	for _, row := range rows {
		item := agentSeriesSourceBindingDTO{
			SourceID:    row.SourceID,
			EntryID:     row.EntryID,
			MatchOrigin: row.MatchOrigin,
			Confidence:  row.Confidence,
			UpdatedAt:   row.UpdatedAt,
		}
		if row.SourceID == extmeta.TargetSourceBangumi {
			item.SourceName = "Bangumi (内置离线库)"
			item.SourceKind = extmeta.KindBangumiArchive
			if src, ok := srcByID[row.SourceID]; ok && strings.TrimSpace(src.Name) != "" {
				item.SourceName = src.Name
			}
		} else if src, ok := srcByID[row.SourceID]; ok {
			item.SourceName = src.Name
			item.SourceKind = src.Kind
		}
		out = append(out, item)
	}
	return out
}

func (s *Server) agentGetSeriesMetadataBindings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()
	includeHidden := r.URL.Query().Get("include_hidden") != "false"
	seriesID := strings.TrimSpace(chi.URLParam(r, "seriesID"))
	series, err := s.store.SeriesByIDAny(ctx, seriesID, includeHidden)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	lib, _ := s.store.LibraryBasic(ctx, series.LibraryID)
	meta, err := s.store.SeriesMetadataByID(ctx, series)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	meta = sanitizeAgentSeriesMetadata(meta)
	bindings := s.agentSeriesSourceBindings(ctx, series.ID)
	pubLibID := lib.PublicID()
	if pubLibID == "" {
		pubLibID = s.publicLibraryID(ctx, series.LibraryID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"seriesId":         series.PublicID(),
		"libraryId":        pubLibID,
		"libraryHidden":    !lib.Enabled,
		"bgmSubjectId":     meta.BgmSubjectID,
		"extSourceId":      meta.ExtSourceID,
		"extEntryId":       meta.ExtEntryID,
		"matchOrigin":      meta.MatchOrigin,
		"scrapeStatus":     meta.ScrapeStatus,
		"scrapeConfidence": meta.ScrapeConfidence,
		"scrapeCandidates": meta.ScrapeCandidates,
		"bindings":         bindings,
	})
}

func (s *Server) agentBindSeriesMetadata(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceID string `json:"sourceId"`
		EntryID  string `json:"entryId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	sourceID := strings.TrimSpace(req.SourceID)
	entryID := strings.TrimSpace(req.EntryID)
	if sourceID == "" || entryID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_METADATA_BINDING", "sourceId and entryId are required.")
		return
	}
	ctx := r.Context()
	internalSeriesID, err := s.store.ResolveSeriesID(ctx, strings.TrimSpace(chi.URLParam(r, "seriesID")))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	meta, err := s.metadata.BindSeriesExternal(ctx, internalSeriesID, sourceID, entryID, "agent")
	if err == nil {
		meta = sanitizeAgentSeriesMetadata(meta)
		meta.SeriesID = s.publicSeriesID(ctx, internalSeriesID)
	}
	s.metadataResult(w, http.StatusOK, meta, err)
}

func (s *Server) agentClearSeriesMetadata(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	internalSeriesID, err := s.store.ResolveSeriesID(ctx, strings.TrimSpace(chi.URLParam(r, "seriesID")))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	meta, err := s.metadata.ClearSeriesExternal(ctx, internalSeriesID)
	if err == nil {
		meta = sanitizeAgentSeriesMetadata(meta)
		meta.SeriesID = s.publicSeriesID(ctx, internalSeriesID)
	}
	s.metadataResult(w, http.StatusOK, meta, err)
}

func (s *Server) agentStartMetadataScrape(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID   string   `json:"libraryId"`
		LibraryIDs  []string `json:"libraryIds"`
		Mode        string   `json:"mode"`
		AllowOnline bool     `json:"allowOnline"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	if len(req.LibraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, req.LibraryIDs)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		req.LibraryIDs = resolved
	} else if trimmed := strings.TrimSpace(req.LibraryID); trimmed != "" {
		if resolved, err := s.store.ResolveLibraryID(ctx, trimmed); err == nil {
			req.LibraryID = resolved
		} else if !errors.Is(err, sql.ErrNoRows) {
			s.metadataError(w, err)
			return
		}
	}
	run, err := s.metadata.StartMultiScrape(ctx, req.LibraryID, req.Mode, req.AllowOnline, req.LibraryIDs)
	if err == nil {
		run = s.publicExtMetaScrapeRun(ctx, run)
	}
	s.metadataResult(w, http.StatusAccepted, run, err)
}

func (s *Server) agentListMetadataScrapeRuns(w http.ResponseWriter, r *http.Request) {
	runs := s.metadata.ScrapeRuns()
	if runs == nil {
		runs = []extmeta.ScrapeRun{}
	}
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		limit := min(100, max(1, intQuery(r, "limit", 20)))
		if len(runs) > limit {
			runs = runs[:limit]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":         s.publicExtMetaScrapeRuns(r.Context(), runs),
		"onlineEnrich": s.metadata.OnlineEnrichStatus(),
	})
}

func (s *Server) agentGetMetadataScrapeRun(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSpace(chi.URLParam(r, "runID"))
	run, err := s.metadata.ScrapeRunByID(r.Context(), runID)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agentMetadataScrapeRunDetailDTO{
		ScrapeRun:    s.publicExtMetaScrapeRun(r.Context(), run),
		OnlineEnrich: s.metadata.OnlineEnrichStatus(),
	})
}

func (s *Server) buildAgentExtMetaOverview(ctx context.Context) map[string]any {
	summary := map[string]any{
		"available":               s.metadata != nil,
		"totalSources":            0,
		"enabledSources":          0,
		"readySources":            0,
		"offlineSqliteTotal":      0,
		"offlineSqliteReady":      0,
		"tagDictionariesReady":    0,
		"mappingPacksReady":       0,
		"customLibraryChains":     0,
		"librariesNeedingRematch": 0,
		"activeScrapeRunId":       "",
	}
	bangumiReady := s.bangumi != nil && s.bangumi.ArchiveStatus().Ready
	if sources, err := s.store.ListMetadataSources(ctx, ""); err == nil {
		var enabledCount, readyCount, offlineTotal, offlineReady, tagDictReady, mappingReady int
		for _, src := range sources {
			srcReady := src.Ready
			if src.Kind == extmeta.KindBangumiArchive {
				srcReady = src.Ready && bangumiReady
			}
			if src.Enabled {
				enabledCount++
				if srcReady {
					readyCount++
				}
			}
			switch src.Kind {
			case extmeta.KindOfflineSQLite:
				offlineTotal++
				if src.Enabled && srcReady {
					offlineReady++
				}
			case extmeta.KindTagDictionary:
				if src.Enabled && srcReady {
					tagDictReady++
				}
			case extmeta.KindMappingPack:
				if src.Enabled && srcReady {
					mappingReady++
				}
			}
		}
		summary["totalSources"] = len(sources)
		summary["enabledSources"] = enabledCount
		summary["readySources"] = readyCount
		summary["offlineSqliteTotal"] = offlineTotal
		summary["offlineSqliteReady"] = offlineReady
		summary["tagDictionariesReady"] = tagDictReady
		summary["mappingPacksReady"] = mappingReady
	}
	if chains, err := s.store.ListAllLibraryMetadataChains(ctx); err == nil {
		summary["customLibraryChains"] = len(chains)
	}
	if states, err := s.store.ListAllLibraryMetadataChainStates(ctx); err == nil {
		needing := 0
		for _, st := range states {
			if st.NeedsRematch {
				needing++
			}
		}
		summary["librariesNeedingRematch"] = needing
	}
	if s.metadata != nil {
		for _, run := range s.metadata.ScrapeRuns() {
			if run.Status == "running" {
				summary["activeScrapeRunId"] = run.ID
				break
			}
		}
		online := s.metadata.OnlineEnrichStatus()
		summary["onlineEnrich"] = map[string]any{
			"status":      online.Status,
			"running":     online.Running,
			"circuitOpen": online.CircuitOpen,
		}
	}
	return summary
}

func sanitizeAgentMetadataBatchError(err error) string {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, extmeta.ErrEntryNotFound):
		return "metadata source or entry not found"
	case errors.Is(err, extmeta.ErrInvalidConfig):
		return "invalid metadata binding parameters"
	case errors.Is(err, extmeta.ErrUnavailable), errors.Is(err, extmeta.ErrCircuitOpen):
		return "metadata source is unavailable"
	default:
		return "metadata operation failed"
	}
}

func buildAgentExtMetaGuideSection(origin string) string {
	if origin == "" {
		origin = "<MANGAALPHA_BASE_URL>"
	}
	raw := `
---

## 第 3 步：多源扩展元数据（extmeta）查询、绑定与顺延刮削

当目标书库配置了开放离线 SQLite / Komga SQLite / 图库离线库等扩展数据源时，可使用以下只读发现与绑定接口（不含源增删或源链改写权限，响应已剥离本机路径与敏感凭据）：

1. **查看已配置的扩展数据源与书库源链**：
   - {{BT}}GET {{ORIGIN}}/api/agent/v1/metadata/sources{{BT}}（支持可选 {{BT}}?kind=offline_sqlite|bangumi_archive|tag_dictionary|mapping_pack{{BT}}）
   - {{BT}}GET {{ORIGIN}}/api/agent/v1/libraries/{libraryID}/metadata-sources{{BT}}（查看该书库当前生效的多源顺延顺序与就绪状态）
2. **检索外部源候选并核对既有绑定（严禁编造 {{BT}}entryId{{BT}}！）**：
   - {{BT}}GET {{ORIGIN}}/api/agent/v1/series/{seriesID}/metadata/candidates?sourceId=<sourceId>&q=<关键词>{{BT}}
   - {{BT}}GET {{ORIGIN}}/api/agent/v1/series/{seriesID}/metadata/bindings{{BT}}
3. **单系列或批量绑定 / 清除扩展源（服务端强制写入 {{BT}}matchOrigin: "agent"{{BT}}）**：
   - 单系列绑定：{{BT}}PUT {{ORIGIN}}/api/agent/v1/series/{seriesID}/metadata/binding{{BT}}，请求体 {{BT}}{"sourceId":"<sourceId>","entryId":"<entryId>"}{{BT}}
   - 单系列清除：{{BT}}DELETE {{ORIGIN}}/api/agent/v1/series/{seriesID}/metadata/binding{{BT}}（仅清除系列外源与自动单卷外源绑定，保护手动/Agent 单卷绑定）
   - 批量接口 {{BT}}POST {{ORIGIN}}/api/agent/v1/series/batch{{BT}} 同样支持 {{BT}}bind_extmeta{{BT}}（需传 {{BT}}sourceId{{BT}} 与 {{BT}}entryId{{BT}}）与 {{BT}}clear_extmeta{{BT}}；隐藏书库系列会被拒绝。
4. **触发多源顺延刮削并监控 / 取消任务**：
   - 启动任务：{{BT}}POST {{ORIGIN}}/api/agent/v1/metadata/scrape{{BT}}，请求体 {{BT}}{"libraryIds":["<libId>"],"mode":"retry_unmatched","allowOnline":false}{{BT}}（默认纯离线；并发启动会返回 {{BT}}409 METADATA_BUSY{{BT}}）
   - 查询进度：{{BT}}GET {{ORIGIN}}/api/agent/v1/metadata/scrape-runs{{BT}}、{{BT}}GET {{ORIGIN}}/api/agent/v1/metadata/scrape-runs/{runID}{{BT}} 或 {{BT}}GET {{ORIGIN}}/api/agent/v1/jobs{{BT}}（查看 {{BT}}metadataRuns{{BT}}）
   - 取消任务：{{BT}}POST {{ORIGIN}}/api/agent/v1/jobs/metadata/{runID}/cancel{{BT}}
`
	replacer := strings.NewReplacer(
		"{{ORIGIN}}", origin,
		"{{BT}}", "`",
	)
	return replacer.Replace(raw)
}

func buildAgentIngestGuideSection(origin string) string {
	if origin == "" {
		origin = "<MANGAALPHA_BASE_URL>"
	}
	raw := `
---

## 第 4 步：外部入库增量通知（定向局部刷新）

外部工具（如 CloudDrive2、rclone、下载脚本或整理 Agent）新增或删除单目录漫画后，无需触发全库扫描，可直接通知增量刷新（复用管理员 API Key，单次请求体 <= 256 KiB、路径 <= 100 条）：

1. **自动匹配书库并局部刷新**：{{BT}}POST {{ORIGIN}}/api/agent/v1/ingest/notify{{BT}}，请求体示例 {{BT}}{"source":"rclone","paths":["/path/to/series"],"action":"refresh","delaySec":3,"recursive":false,"triggerScrape":true}{{BT}}（省略 {{BT}}libraryId{{BT}} 时按最长根路径前缀匹配启用的物理书库；支持可选 {{BT}}expectFiles{{BT}} 应对 115/CD2 同步延迟）。
2. **指定物理书库刷新**：{{BT}}POST {{ORIGIN}}/api/agent/v1/libraries/{libraryID}/ingest{{BT}}（隐藏库返回 {{BT}}409 LIBRARY_HIDDEN{{BT}}，联合库返回 {{BT}}400 UNION_NOT_DIRECTLY_INGESTIBLE{{BT}}，队列满返回 {{BT}}429 QUEUE_FULL{{BT}} + {{BT}}Retry-After{{BT}}）。
3. **查询入库任务状态**：{{BT}}GET {{ORIGIN}}/api/agent/v1/ingest/{ingestID}{{BT}}（返回 {{BT}}queued | running | retrying | waiting_scan | success | partial | failed | canceled{{BT}} 及增删计数）。
`
	return strings.NewReplacer("{{ORIGIN}}", origin, "{{BT}}", "`").Replace(raw)
}

func buildAgentFeedbackGuideSection() string {
	return `

## 遇到能力缺口或疑似 Bug 时如何引导用户反馈

- **Bug 报错 / 适配与刮削异常（优先走官方反馈中心）**。遇到 5xx、数据不一致、适配与刮削异常、响应与契约不符或死循环时，停止危险重试，通过已文档化的只读接口核对状态，整理脱敏 Bug 草稿，优先引导用户前往官网 [官方反馈中心](` + agentFeedbackCenterURL + `) 领取专属反馈码，并在软件后台「缓存与设置 → 官方反馈中心」（` + agentInAppFeedbackPath + `）一键附带脱敏诊断日志与截图上报；如遇无法访问官方反馈中心，可退回到 GitHub [Bug 反馈模板](` + agentBugURL + `)。
- **功能建议 / 能力缺口**。如果 manifest 没有对应端点、方法或参数，如实告知用户。严禁探测未文档化的内部接口或谎称任务已完成。整理脱敏功能需求草稿，并引导至 GitHub [功能需求模板](` + agentFeatureURL + `)。
- **安全漏洞**。疑似安全漏洞应遵循仓库 [SECURITY.md](https://github.com/xJogger/MangaAlpha/blob/main/SECURITY.md)，使用[私下报告安全漏洞](` + agentSecurityURL + `)渠道。
- **只出草稿（` + "`draftOnly: true`" + `）**。同时给出反馈入口链接和可一键复制的脱敏 Markdown 代码块，避免用超长 URL 参数预填。严禁 Agent 代为提交，**严禁索取或读取用户的 ` + "`MAFB-`" + ` 反馈码**；用户审阅草稿后自行发布。其他反馈可从 [GitHub Issue 入口](` + agentIssueURL + `)选择模板。
- **隐私脱敏**。禁止写入 status.dir、真实域名、内网 IP、Token、API Key、Cookie、密码、` + "`MAFB-`" + ` 反馈码、真实下载链接、115 账号、本地绝对路径、私密书名或原始未脱敏错误。需要诊断时，只从 GET ` + agentDiagnosticsEndpoint + ` 摘取相关事件的 component、stage、status、code，并再次检查脱敏。

~~~markdown
## 使用场景或异常现象
<脱敏描述及期望行为>

## 环境与调用
- appVersion: <从 manifest 获取>
- apiVersion: <从 manifest 获取>
- HTTP 方法与路径模板: <例如 GET /api/agent/v1/series/{seriesID}>
- HTTP 状态码与稳定错误码: <无调用时填不适用>

## 脱敏复现步骤
1. <使用占位数据描述操作>
2. <说明实际结果或缺少的能力>

## 相关诊断（可选）
- component / stage / status / code: <仅摘取脱敏字段>
~~~
`
}

func (s *Server) agentGuideWithExtMeta(w http.ResponseWriter, r *http.Request) {
	origin := s.requestOrigin(r)
	md := s.buildAgentGuideMarkdown(origin) + buildAgentExtMetaGuideSection(origin) + buildAgentIngestGuideSection(origin) + buildAgentFeedbackGuideSection()
	wantJSON := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "json") ||
		(strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") &&
			!strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/markdown"))

	w.Header().Set("Cache-Control", "no-store")
	if wantJSON {
		manualKeyURL := ""
		if origin != "" {
			manualKeyURL = origin + "/admin?tab=security&presetKey=" + url.QueryEscape("AI Agent (Bangumi 匹配)")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"name":                 "MangaAlpha Agent Guide",
			"basePath":             "/api/agent/v1",
			"authRequestEndpoint":  origin + "/api/agent/v1/auth/requests",
			"manualKeyUrl":         manualKeyURL,
			"manifestEndpoint":     origin + "/api/agent/v1/manifest",
			"bangumiMatchPlaybook": origin + "/api/agent/v1/playbooks/bangumi-match",
			"defaultNsfwFilter":    "exclude",
			"guideMarkdown":        md,
			"feedback":             agentFeedback(),
		})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(md))
}
