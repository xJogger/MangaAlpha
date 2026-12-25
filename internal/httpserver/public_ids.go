package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func publicIDOr(m map[string]string, internalID string) string {
	if internalID == "" {
		return ""
	}
	if pub := m[internalID]; pub != "" {
		return pub
	}
	return internalID
}

func publicIDSlice(m map[string]string, internalIDs []string) []string {
	if internalIDs == nil {
		return nil
	}
	out := make([]string, len(internalIDs))
	for i, id := range internalIDs {
		out[i] = publicIDOr(m, id)
	}
	return out
}

func (s *Server) libraryPublicIDMap(ctx context.Context) map[string]string {
	if s == nil || s.store == nil {
		return nil
	}
	m, err := s.store.LibraryPublicIDMap(ctx)
	if err != nil {
		return nil
	}
	return m
}

func (s *Server) publicLibraryID(ctx context.Context, internalID string) string {
	if internalID == "" || s == nil || s.store == nil {
		return internalID
	}
	pub, err := s.store.PublicLibraryID(ctx, internalID)
	if err != nil || pub == "" {
		return internalID
	}
	return pub
}

func (s *Server) publicSeriesID(ctx context.Context, internalID string) string {
	if internalID == "" || s == nil || s.store == nil {
		return internalID
	}
	pub, err := s.store.PublicSeriesID(ctx, internalID)
	if err != nil || pub == "" {
		return internalID
	}
	return pub
}

func (s *Server) publicBookID(ctx context.Context, internalID string) string {
	if internalID == "" || s == nil || s.store == nil {
		return internalID
	}
	pub, err := s.store.PublicBookID(ctx, internalID)
	if err != nil || pub == "" {
		return internalID
	}
	return pub
}

func (s *Server) publicCollectionID(ctx context.Context, internalID string) string {
	if internalID == "" || s == nil || s.store == nil {
		return internalID
	}
	pub, err := s.store.PublicCollectionID(ctx, internalID)
	if err != nil || pub == "" {
		return internalID
	}
	return pub
}

func (s *Server) publicReadListID(ctx context.Context, internalID string) string {
	if internalID == "" || s == nil || s.store == nil {
		return internalID
	}
	pub, err := s.store.PublicReadListID(ctx, internalID)
	if err != nil || pub == "" {
		return internalID
	}
	return pub
}

func publicUnionLayers(layers []database.UnionLayer, libMap map[string]string) []database.UnionLayer {
	if len(layers) == 0 {
		return layers
	}
	out := make([]database.UnionLayer, len(layers))
	for i, layer := range layers {
		if layer.UnionLibraryShortID != "" {
			layer.UnionLibraryID = layer.UnionLibraryShortID
		} else {
			layer.UnionLibraryID = publicIDOr(libMap, layer.UnionLibraryID)
		}
		if layer.MemberLibraryShortID != "" {
			layer.MemberLibraryID = layer.MemberLibraryShortID
		} else {
			layer.MemberLibraryID = publicIDOr(libMap, layer.MemberLibraryID)
		}
		out[i] = layer
	}
	return out
}

func publicLibraryWithMap(lib database.Library, libMap map[string]string) database.Library {
	lib.ID = lib.PublicID()
	if lib.UnionParentID != "" {
		lib.UnionParentID = publicIDOr(libMap, lib.UnionParentID)
	}
	if len(lib.UnionLayers) > 0 {
		lib.UnionLayers = publicUnionLayers(lib.UnionLayers, libMap)
	}
	return lib
}

func (s *Server) publicLibrary(ctx context.Context, lib database.Library) database.Library {
	if lib.UnionParentID == "" {
		return publicLibraryWithMap(lib, nil)
	}
	return publicLibraryWithMap(lib, s.libraryPublicIDMap(ctx))
}

func (s *Server) publicUnionSeriesSources(ctx context.Context, sources []database.UnionSeriesSource, libMap map[string]string) []database.UnionSeriesSource {
	if len(sources) == 0 {
		return sources
	}
	out := make([]database.UnionSeriesSource, len(sources))
	for i, src := range sources {
		if src.UnionSeriesShortID != "" {
			src.UnionSeriesID = src.UnionSeriesShortID
		}
		if src.SourceSeriesShortID != "" {
			src.SourceSeriesID = src.SourceSeriesShortID
		}
		if src.SourceLibraryShortID != "" {
			src.SourceLibraryID = src.SourceLibraryShortID
		} else if len(libMap) > 0 {
			src.SourceLibraryID = publicIDOr(libMap, src.SourceLibraryID)
		}
		out[i] = src
	}
	return out
}

func (s *Server) publicUnionBookSourcesSlice(ctx context.Context, sources []database.UnionBookSource, libMap map[string]string) []database.UnionBookSource {
	if len(sources) == 0 {
		return sources
	}
	out := make([]database.UnionBookSource, len(sources))
	for i, src := range sources {
		if src.UnionBookShortID != "" {
			src.UnionBookID = src.UnionBookShortID
		}
		if src.SourceBookShortID != "" {
			src.SourceBookID = src.SourceBookShortID
		}
		if src.SourceLibraryShortID != "" {
			src.SourceLibraryID = src.SourceLibraryShortID
		} else if len(libMap) > 0 {
			src.SourceLibraryID = publicIDOr(libMap, src.SourceLibraryID)
		}
		out[i] = src
	}
	return out
}

func (s *Server) publicUnionBookSourcesMap(ctx context.Context, byBook map[string][]database.UnionBookSource, libMap map[string]string) map[string][]database.UnionBookSource {
	if len(byBook) == 0 {
		return byBook
	}
	out := make(map[string][]database.UnionBookSource, len(byBook))
	for internalBookID, srcs := range byBook {
		out[internalBookID] = s.publicUnionBookSourcesSlice(ctx, srcs, libMap)
	}
	return out
}

func (s *Server) publicCollectionsDTO(ctx context.Context, items []database.Collection) []any {
	out := make([]any, 0, len(items))
	if len(items) == 0 {
		return out
	}
	var allSeriesIDs []string
	for _, item := range items {
		allSeriesIDs = append(allSeriesIDs, item.SeriesIDs...)
	}
	serMap, _ := s.store.SeriesPublicIDMap(ctx, allSeriesIDs)
	for _, item := range items {
		item.SeriesIDs = publicIDSlice(serMap, item.SeriesIDs)
		out = append(out, collectionDTO(item))
	}
	return out
}

func (s *Server) publicCollectionDTO(ctx context.Context, item database.Collection) map[string]any {
	if len(item.SeriesIDs) > 0 {
		serMap, _ := s.store.SeriesPublicIDMap(ctx, item.SeriesIDs)
		item.SeriesIDs = publicIDSlice(serMap, item.SeriesIDs)
	}
	return collectionDTO(item)
}

func (s *Server) publicReadListsDTO(ctx context.Context, items []database.ReadList) []any {
	out := make([]any, 0, len(items))
	if len(items) == 0 {
		return out
	}
	var allBookIDs []string
	for _, item := range items {
		allBookIDs = append(allBookIDs, item.BookIDs...)
	}
	bookMap, _ := s.store.BookPublicIDMap(ctx, allBookIDs)
	for _, item := range items {
		item.BookIDs = publicIDSlice(bookMap, item.BookIDs)
		out = append(out, readListDTO(item))
	}
	return out
}

func (s *Server) publicReadListDTO(ctx context.Context, item database.ReadList) map[string]any {
	if len(item.BookIDs) > 0 {
		bookMap, _ := s.store.BookPublicIDMap(ctx, item.BookIDs)
		item.BookIDs = publicIDSlice(bookMap, item.BookIDs)
	}
	return readListDTO(item)
}

func publicUserWithMap(u database.User, libMap map[string]string) database.User {
	if u.AllowedLibraryIDs != nil {
		u.AllowedLibraryIDs = publicIDSlice(libMap, u.AllowedLibraryIDs)
	}
	if u.MountableLibraryIDs != nil {
		u.MountableLibraryIDs = publicIDSlice(libMap, u.MountableLibraryIDs)
	}
	if u.HiddenLibraryIDs != nil {
		u.HiddenLibraryIDs = publicIDSlice(libMap, u.HiddenLibraryIDs)
	}
	return u
}

func (s *Server) publicLibrarySchedules(ctx context.Context, schedules map[string]database.LibrarySchedule) map[string]database.LibrarySchedule {
	if schedules == nil {
		return map[string]database.LibrarySchedule{}
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make(map[string]database.LibrarySchedule, len(schedules))
	for internalID, sc := range schedules {
		pubLibID := publicIDOr(libMap, internalID)
		sc.LibraryID = publicIDOr(libMap, sc.LibraryID)
		if sc.ScanMemberLibraryIDs != nil {
			sc.ScanMemberLibraryIDs = publicIDSlice(libMap, sc.ScanMemberLibraryIDs)
		}
		out[pubLibID] = sc
	}
	return out
}

func (s *Server) publicLibrarySchedule(ctx context.Context, sc database.LibrarySchedule) database.LibrarySchedule {
	libMap := s.libraryPublicIDMap(ctx)
	sc.LibraryID = publicIDOr(libMap, sc.LibraryID)
	if sc.ScanMemberLibraryIDs != nil {
		sc.ScanMemberLibraryIDs = publicIDSlice(libMap, sc.ScanMemberLibraryIDs)
	}
	return sc
}

func (s *Server) publicLibrarySweepPrefs(ctx context.Context, prefs map[string]database.LibrarySweepPref) map[string]database.LibrarySweepPref {
	if prefs == nil {
		return map[string]database.LibrarySweepPref{}
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make(map[string]database.LibrarySweepPref, len(prefs))
	for internalID, pref := range prefs {
		pubLibID := publicIDOr(libMap, internalID)
		pref.LibraryID = publicIDOr(libMap, pref.LibraryID)
		if pref.ScanMemberLibraryIDs != nil {
			pref.ScanMemberLibraryIDs = publicIDSlice(libMap, pref.ScanMemberLibraryIDs)
		}
		out[pubLibID] = pref
	}
	return out
}

func (s *Server) publicLibrarySweepPref(ctx context.Context, pref database.LibrarySweepPref) database.LibrarySweepPref {
	libMap := s.libraryPublicIDMap(ctx)
	pref.LibraryID = publicIDOr(libMap, pref.LibraryID)
	if pref.ScanMemberLibraryIDs != nil {
		pref.ScanMemberLibraryIDs = publicIDSlice(libMap, pref.ScanMemberLibraryIDs)
	}
	return pref
}

func (s *Server) publicScanRuns(ctx context.Context, runs []database.ScanRun) []database.ScanRun {
	if len(runs) == 0 {
		return runs
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]database.ScanRun, len(runs))
	for i, run := range runs {
		if run.LibraryID != nil && *run.LibraryID != "" {
			pub := publicIDOr(libMap, *run.LibraryID)
			run.LibraryID = &pub
		}
		out[i] = run
	}
	return out
}

func (s *Server) publicScanRun(ctx context.Context, run database.ScanRun) database.ScanRun {
	if run.LibraryID != nil && *run.LibraryID != "" {
		pub := s.publicLibraryID(ctx, *run.LibraryID)
		run.LibraryID = &pub
	}
	return run
}

func (s *Server) publicPipelineRuns(ctx context.Context, runs []database.PipelineRun) []database.PipelineRun {
	if len(runs) == 0 {
		return runs
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]database.PipelineRun, len(runs))
	for i, run := range runs {
		run.LibraryID = publicIDOr(libMap, run.LibraryID)
		out[i] = run
	}
	return out
}

func (s *Server) publicPipelineRun(ctx context.Context, run database.PipelineRun) database.PipelineRun {
	run.LibraryID = s.publicLibraryID(ctx, run.LibraryID)
	return run
}

func (s *Server) publicCoverRuns(ctx context.Context, runs []thumbnail.BatchRun) []thumbnail.BatchRun {
	if len(runs) == 0 {
		return runs
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]thumbnail.BatchRun, len(runs))
	for i, run := range runs {
		run.LibraryID = publicIDOr(libMap, run.LibraryID)
		out[i] = run
	}
	return out
}

func (s *Server) publicCoverRun(ctx context.Context, run thumbnail.BatchRun) thumbnail.BatchRun {
	run.LibraryID = s.publicLibraryID(ctx, run.LibraryID)
	return run
}

func (s *Server) publicMaintenanceRuns(ctx context.Context, runs []maintenance.Run) []maintenance.Run {
	if len(runs) == 0 {
		return runs
	}
	libMap := s.libraryPublicIDMap(ctx)
	var seriesIDs, bookIDs []string
	for _, run := range runs {
		if run.SeriesID != "" {
			seriesIDs = append(seriesIDs, run.SeriesID)
		}
		if run.BookID != "" {
			bookIDs = append(bookIDs, run.BookID)
		}
		switch run.TargetType {
		case maintenance.TargetSeries:
			if run.TargetID != "" {
				seriesIDs = append(seriesIDs, run.TargetID)
			}
		case maintenance.TargetBook:
			if run.TargetID != "" {
				bookIDs = append(bookIDs, run.TargetID)
			}
		}
	}
	serMap, _ := s.store.SeriesPublicIDMap(ctx, seriesIDs)
	bookMap, _ := s.store.BookPublicIDMap(ctx, bookIDs)
	out := make([]maintenance.Run, len(runs))
	for i, run := range runs {
		switch run.TargetType {
		case maintenance.TargetLibrary:
			run.TargetID = publicIDOr(libMap, run.TargetID)
		case maintenance.TargetSeries:
			run.TargetID = publicIDOr(serMap, run.TargetID)
		case maintenance.TargetBook:
			run.TargetID = publicIDOr(bookMap, run.TargetID)
		}
		if run.SeriesID != "" {
			run.SeriesID = publicIDOr(serMap, run.SeriesID)
		}
		if run.BookID != "" {
			run.BookID = publicIDOr(bookMap, run.BookID)
		}
		out[i] = run
	}
	return out
}

func (s *Server) publicMaintenanceRun(ctx context.Context, run maintenance.Run) maintenance.Run {
	return s.publicMaintenanceRuns(ctx, []maintenance.Run{run})[0]
}

func (s *Server) publicBangumiRuns(ctx context.Context, runs []database.BangumiScrapeRun) []database.BangumiScrapeRun {
	if len(runs) == 0 {
		return runs
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]database.BangumiScrapeRun, len(runs))
	for i, run := range runs {
		if run.LibraryID != nil && *run.LibraryID != "" {
			pub := publicIDOr(libMap, *run.LibraryID)
			run.LibraryID = &pub
		}
		if len(run.LibraryIDs) > 0 {
			run.LibraryIDs = publicIDSlice(libMap, run.LibraryIDs)
		}
		out[i] = run
	}
	return out
}

func (s *Server) publicBangumiRun(ctx context.Context, run database.BangumiScrapeRun) database.BangumiScrapeRun {
	return s.publicBangumiRuns(ctx, []database.BangumiScrapeRun{run})[0]
}

func (s *Server) publicExtMetaScrapeRuns(ctx context.Context, runs []extmeta.ScrapeRun) []extmeta.ScrapeRun {
	if len(runs) == 0 {
		return runs
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]extmeta.ScrapeRun, len(runs))
	for i, run := range runs {
		run.LibraryID = publicIDOr(libMap, run.LibraryID)
		if len(run.LibraryIDs) > 0 {
			run.LibraryIDs = publicIDSlice(libMap, run.LibraryIDs)
		}
		out[i] = run
	}
	return out
}

func (s *Server) publicExtMetaScrapeRun(ctx context.Context, run extmeta.ScrapeRun) extmeta.ScrapeRun {
	return s.publicExtMetaScrapeRuns(ctx, []extmeta.ScrapeRun{run})[0]
}

func (s *Server) publicCD2Mappings(ctx context.Context, mappings []database.CD2WatchMapping) []database.CD2WatchMapping {
	if len(mappings) == 0 {
		return mappings
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]database.CD2WatchMapping, len(mappings))
	for i, m := range mappings {
		m.LibraryID = publicIDOr(libMap, m.LibraryID)
		out[i] = m
	}
	return out
}

func (s *Server) publicExternalIngestLogs(ctx context.Context, logs []database.ExternalIngestLog) []database.ExternalIngestLog {
	if len(logs) == 0 {
		return logs
	}
	libMap := s.libraryPublicIDMap(ctx)
	out := make([]database.ExternalIngestLog, len(logs))
	for i, entry := range logs {
		entry.LibraryID = publicIDOr(libMap, entry.LibraryID)
		out[i] = entry
	}
	return out
}

func (s *Server) publicExternalIngestLog(ctx context.Context, entry database.ExternalIngestLog) database.ExternalIngestLog {
	entry.LibraryID = s.publicLibraryID(ctx, entry.LibraryID)
	return entry
}

func (s *Server) publicIngestReceipt(ctx context.Context, receipt ingest.NotifyReceipt) ingest.NotifyReceipt {
	receipt.LibraryID = s.publicLibraryID(ctx, receipt.LibraryID)
	return receipt
}

func (s *Server) publicArchivePasswordGroups(ctx context.Context, groups []database.ArchivePasswordGroup) []database.ArchivePasswordGroup {
	if len(groups) == 0 {
		return groups
	}
	libMap := s.libraryPublicIDMap(ctx)
	var seriesIDs, bookIDs []string
	for _, g := range groups {
		for _, b := range g.Bindings {
			if b.SeriesID != "" {
				seriesIDs = append(seriesIDs, b.SeriesID)
			}
			if b.BookID != "" {
				bookIDs = append(bookIDs, b.BookID)
			}
		}
	}
	serMap, _ := s.store.SeriesPublicIDMap(ctx, seriesIDs)
	bookMap, _ := s.store.BookPublicIDMap(ctx, bookIDs)
	out := make([]database.ArchivePasswordGroup, len(groups))
	for i, g := range groups {
		bindings := make([]database.ArchivePasswordBindingInfo, len(g.Bindings))
		for j, b := range g.Bindings {
			b.BookID = publicIDOr(bookMap, b.BookID)
			b.SeriesID = publicIDOr(serMap, b.SeriesID)
			b.LibraryID = publicIDOr(libMap, b.LibraryID)
			bindings[j] = b
		}
		g.Bindings = bindings
		out[i] = g
	}
	return out
}

func (s *Server) publicBangumiTrackerRecords(ctx context.Context, records []database.BangumiTrackerRecord) []database.BangumiTrackerRecord {
	if len(records) == 0 {
		return records
	}
	seriesIDs := make([]string, 0, len(records))
	for _, rec := range records {
		if rec.SeriesID != "" {
			seriesIDs = append(seriesIDs, rec.SeriesID)
		}
	}
	serMap, _ := s.store.SeriesPublicIDMap(ctx, seriesIDs)
	out := make([]database.BangumiTrackerRecord, len(records))
	for i, rec := range records {
		rec.SeriesID = publicIDOr(serMap, rec.SeriesID)
		out[i] = rec
	}
	return out
}

func (s *Server) publicBangumiMatches(ctx context.Context, matches []database.BangumiMatch) []database.BangumiMatch {
	if len(matches) == 0 {
		return matches
	}
	libMap := s.libraryPublicIDMap(ctx)
	seriesIDs := make([]string, 0, len(matches))
	for _, m := range matches {
		if m.SeriesID != "" {
			seriesIDs = append(seriesIDs, m.SeriesID)
		}
	}
	serMap, _ := s.store.SeriesPublicIDMap(ctx, seriesIDs)
	out := make([]database.BangumiMatch, len(matches))
	for i, m := range matches {
		m.SeriesID = publicIDOr(serMap, m.SeriesID)
		m.LibraryID = publicIDOr(libMap, m.LibraryID)
		m.URL = "/series/" + m.SeriesID
		out[i] = m
	}
	return out
}

// resolveFilterNodeIDs recursively resolves all 4 entity-ID filter fields
// (libraryid, collectionid, readlistid, seriesid) in a Komga POST /list
// FilterNode tree from incoming 13-char TSIDs to internal primary keys.
// Unknown IDs are preserved verbatim so queries always fail closed. INVARIANT(§2.8)
func (s *Server) resolveFilterNodeIDs(ctx context.Context, node *database.FilterNode) error {
	if node == nil || s == nil || s.store == nil {
		return nil
	}
	for i := range node.AllOf {
		if err := s.resolveFilterNodeIDs(ctx, &node.AllOf[i]); err != nil {
			return err
		}
	}
	for i := range node.AnyOf {
		if err := s.resolveFilterNodeIDs(ctx, &node.AnyOf[i]); err != nil {
			return err
		}
	}
	if node.Value == "" {
		return nil
	}
	var (
		resolved string
		err      error
	)
	switch node.Field {
	case "libraryid":
		resolved, err = s.store.ResolveLibraryID(ctx, node.Value)
	case "collectionid":
		resolved, err = s.store.ResolveCollectionID(ctx, node.Value)
	case "readlistid":
		resolved, err = s.store.ResolveReadListID(ctx, node.Value)
	case "seriesid":
		resolved, err = s.store.ResolveSeriesID(ctx, node.Value)
	default:
		return nil
	}
	if err == nil && resolved != "" {
		node.Value = resolved
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (s *Server) resolveKomgaSearchFilters(ctx context.Context, filters *komgaSearchFilters) error {
	if filters == nil || s == nil || s.store == nil {
		return nil
	}
	if len(filters.LibraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, filters.LibraryIDs)
		if err != nil {
			return err
		}
		filters.LibraryIDs = resolved
	}
	if len(filters.CollectionIDs) > 0 {
		resolved, err := s.store.ResolveCollectionIDs(ctx, filters.CollectionIDs)
		if err != nil {
			return err
		}
		filters.CollectionIDs = resolved
	}
	if len(filters.ReadListIDs) > 0 {
		resolved, err := s.store.ResolveReadListIDs(ctx, filters.ReadListIDs)
		if err != nil {
			return err
		}
		filters.ReadListIDs = resolved
	}
	if strings.TrimSpace(filters.SeriesID) != "" {
		if resolved, err := s.store.ResolveSeriesID(ctx, filters.SeriesID); err == nil {
			filters.SeriesID = resolved
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if filters.Filter != nil {
		if err := s.resolveFilterNodeIDs(ctx, filters.Filter); err != nil {
			return err
		}
	}
	return nil
}

// resolveLibraryIDOrRaw resolves a single library ID for fail-closed filtering
// or access checks; unknown IDs are returned trimmed verbatim.
func (s *Server) resolveLibraryIDOrRaw(ctx context.Context, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || s == nil || s.store == nil {
		return trimmed
	}
	if resolved, err := s.store.ResolveLibraryID(ctx, trimmed); err == nil && resolved != "" {
		return resolved
	}
	return trimmed
}

func (s *Server) resolveOptionalLibraryIDs(ctx context.Context, rawIDs []string) ([]string, error) {
	if len(rawIDs) == 0 || s == nil || s.store == nil {
		return rawIDs, nil
	}
	return s.store.ResolveLibraryIDs(ctx, rawIDs)
}
