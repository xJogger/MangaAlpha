package httpserver

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
)

type sweepOptionRequest struct {
	ScanMemberLibraryIDs []string `json:"scanMemberLibraryIds"`
	ExtractLocalCover    bool     `json:"extractLocalCover"`
	ExtractRemoteCover   bool     `json:"extractRemoteCover"`
	RemoteCoverLimit     int      `json:"remoteCoverLimit"`
}

func libraryStorageCaps(lib database.Library, layerProviders ...database.UnionLayerProviderSummary) (hasLocal, hasRemote bool) {
	switch lib.EffectiveProvider() {
	case database.ProviderLocal:
		return true, false
	case database.ProviderRemoteMA, database.ProviderSuwayomi:
		return false, false
	case database.ProviderUnion:
		if len(layerProviders) > 0 {
			for _, layer := range layerProviders {
				if !layer.Enabled {
					continue
				}
				prov := strings.ToLower(strings.TrimSpace(layer.ProviderType))
				if prov == database.ProviderLocal {
					hasLocal = true
				} else if database.IsPhysicalArchiveProvider(prov) {
					hasRemote = true
				}
			}
		} else {
			for _, layer := range lib.UnionLayers {
				prov := strings.ToLower(strings.TrimSpace(layer.ProviderType))
				if prov == database.ProviderLocal {
					hasLocal = true
				} else if database.IsPhysicalArchiveProvider(prov) {
					hasRemote = true
				}
			}
		}
		return hasLocal, hasRemote
	default:
		return false, true
	}
}

func filterUnionMemberIDs(lib database.Library, memberIDs []string) []string {
	if lib.EffectiveProvider() != database.ProviderUnion || len(memberIDs) == 0 {
		return []string{}
	}
	allowed := make(map[string]bool, len(lib.UnionLayers))
	for _, layer := range lib.UnionLayers {
		allowed[layer.MemberLibraryID] = true
	}
	seen := make(map[string]bool, len(memberIDs))
	out := make([]string, 0, len(memberIDs))
	for _, raw := range memberIDs {
		id := strings.TrimSpace(raw)
		if id == "" || !allowed[id] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func (s *Server) listLibrarySweepPrefs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	prefs, err := s.store.LibrarySweepPrefs(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"prefs": s.publicLibrarySweepPrefs(r.Context(), prefs),
	})
}

func (s *Server) putLibrarySweepPref(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()
	libraryID, err := s.store.ResolveLibraryID(ctx, chi.URLParam(r, "libraryID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req database.LibrarySweepPref
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.ScanMemberLibraryIDs) > 0 {
		resolved, rErr := s.store.ResolveLibraryIDs(ctx, req.ScanMemberLibraryIDs)
		if rErr != nil {
			s.writeDBError(w, r, rErr)
			return
		}
		req.ScanMemberLibraryIDs = resolved
	}
	req.LibraryID = libraryID
	saved, err := s.store.UpsertLibrarySweepPref(ctx, req)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_SWEEP_PREF", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.publicLibrarySweepPref(ctx, saved))
}

func (s *Server) startLibrariesSweep(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.pipelines == nil {
		writeError(w, http.StatusServiceUnavailable, "PIPELINE_UNAVAILABLE", "Pipeline service is not initialized.")
		return
	}
	var req struct {
		LibraryID      string                        `json:"libraryId"`
		LibraryIDs     []string                      `json:"libraryIds"`
		Overrides      map[string]sweepOptionRequest `json:"overrides"`
		DefaultOptions *sweepOptionRequest           `json:"defaultOptions"`
		Remember       bool                          `json:"remember"`
		UseSaved       bool                          `json:"useSaved"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	seen := make(map[string]bool)
	targetIDs := make([]string, 0, len(req.LibraryIDs)+1)
	appendID := func(raw string) {
		id := s.resolveLibraryIDOrRaw(ctx, raw)
		if id != "" && !seen[id] {
			seen[id] = true
			targetIDs = append(targetIDs, id)
		}
	}
	appendID(req.LibraryID)
	for _, id := range req.LibraryIDs {
		appendID(id)
	}
	if len(targetIDs) == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "libraryIds is required.")
		return
	}
	if req.DefaultOptions != nil {
		if _, err := database.ValidateSweepRemoteCoverLimit(req.DefaultOptions.ExtractRemoteCover, req.DefaultOptions.RemoteCoverLimit); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_SWEEP_PREF", err.Error())
			return
		}
		if len(req.DefaultOptions.ScanMemberLibraryIDs) > 0 {
			resolved, rErr := s.store.ResolveLibraryIDs(ctx, req.DefaultOptions.ScanMemberLibraryIDs)
			if rErr != nil {
				s.writeDBError(w, r, rErr)
				return
			}
			req.DefaultOptions.ScanMemberLibraryIDs = resolved
		}
	}
	resolvedOverrides := make(map[string]sweepOptionRequest, len(req.Overrides))
	for rawKey, ov := range req.Overrides {
		if _, err := database.ValidateSweepRemoteCoverLimit(ov.ExtractRemoteCover, ov.RemoteCoverLimit); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_SWEEP_PREF", err.Error())
			return
		}
		if len(ov.ScanMemberLibraryIDs) > 0 {
			resolved, rErr := s.store.ResolveLibraryIDs(ctx, ov.ScanMemberLibraryIDs)
			if rErr != nil {
				s.writeDBError(w, r, rErr)
				return
			}
			ov.ScanMemberLibraryIDs = resolved
		}
		resolvedOverrides[s.resolveLibraryIDOrRaw(ctx, rawKey)] = ov
	}

	savedPrefs, err := s.store.LibrarySweepPrefs(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	var (
		started       int
		alreadyQueued int
		failed        int
		runIDs        = make([]string, 0, len(targetIDs))
	)
	for _, libID := range targetIDs {
		lib, err := s.store.LibraryBasic(ctx, libID)
		if err != nil || !lib.Enabled {
			failed++
			continue
		}
		if lib.UnionParentID != "" {
			run, err := s.pipelines.StartSweep(ctx, lib.ID, pipeline.SweepOptions{
				Trigger:    "sweep",
				AutoScrape: false,
			})
			if err != nil {
				if errors.Is(err, pipeline.ErrAlreadyQueued) {
					alreadyQueued++
				} else {
					failed++
				}
				continue
			}
			started++
			runIDs = append(runIDs, run.ID)
			continue
		}

		savedPref, hasSaved := savedPrefs[lib.ID]
		var chosen sweepOptionRequest
		if ov, ok := resolvedOverrides[lib.ID]; ok {
			chosen = ov
		} else if req.UseSaved && hasSaved && savedPref.Remembered {
			chosen = sweepOptionRequest{
				ScanMemberLibraryIDs: savedPref.ScanMemberLibraryIDs,
				ExtractLocalCover:    savedPref.ExtractLocalCover,
				ExtractRemoteCover:   savedPref.ExtractRemoteCover,
				RemoteCoverLimit:     savedPref.RemoteCoverLimit,
			}
		} else if req.DefaultOptions != nil {
			chosen = *req.DefaultOptions
			if lib.EffectiveProvider() == database.ProviderUnion && len(chosen.ScanMemberLibraryIDs) == 0 && hasSaved && savedPref.Remembered {
				chosen.ScanMemberLibraryIDs = savedPref.ScanMemberLibraryIDs
			}
		} else if hasSaved && savedPref.Remembered {
			chosen = sweepOptionRequest{
				ScanMemberLibraryIDs: savedPref.ScanMemberLibraryIDs,
				ExtractLocalCover:    savedPref.ExtractLocalCover,
				ExtractRemoteCover:   savedPref.ExtractRemoteCover,
				RemoteCoverLimit:     savedPref.RemoteCoverLimit,
			}
		} else {
			def := database.DefaultLibrarySweepPref(lib.ID)
			chosen = sweepOptionRequest{
				ScanMemberLibraryIDs: def.ScanMemberLibraryIDs,
				ExtractLocalCover:    def.ExtractLocalCover,
				ExtractRemoteCover:   def.ExtractRemoteCover,
				RemoteCoverLimit:     def.RemoteCoverLimit,
			}
		}

		var layerProviders []database.UnionLayerProviderSummary
		if lib.EffectiveProvider() == database.ProviderUnion {
			layerProviders, _ = s.store.UnionLibraryLayerProviders(ctx, lib.ID)
		}
		hasLocal, hasRemote := libraryStorageCaps(lib, layerProviders...)
		effLocal := chosen.ExtractLocalCover && hasLocal
		effRemote := chosen.ExtractRemoteCover && hasRemote
		effLimit, err := database.ValidateSweepRemoteCoverLimit(effRemote, chosen.RemoteCoverLimit)
		if err != nil {
			failed++
			continue
		}
		effMembers := filterUnionMemberIDs(lib, chosen.ScanMemberLibraryIDs)

		if req.Remember {
			persisted, err := s.store.UpsertLibrarySweepPref(ctx, database.LibrarySweepPref{
				LibraryID:            lib.ID,
				Remembered:           true,
				ExtractLocalCover:    effLocal,
				ExtractRemoteCover:   effRemote,
				RemoteCoverLimit:     effLimit,
				ScanMemberLibraryIDs: effMembers,
			})
			if err != nil {
				failed++
				continue
			}
			savedPrefs[lib.ID] = persisted
		}

		run, err := s.pipelines.StartSweep(ctx, lib.ID, pipeline.SweepOptions{
			Trigger:              "sweep",
			ScanMemberLibraryIDs: effMembers,
			AutoScrape:           true,
			ExtractLocalCover:    effLocal,
			ExtractRemoteCover:   effRemote,
			RemoteCoverLimit:     effLimit,
		})
		if err != nil {
			if errors.Is(err, pipeline.ErrAlreadyQueued) {
				alreadyQueued++
			} else {
				failed++
			}
			continue
		}
		started++
		runIDs = append(runIDs, run.ID)
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"started":       started,
		"alreadyQueued": alreadyQueued,
		"failed":        failed,
		"runIds":        runIDs,
		"prefs":         s.publicLibrarySweepPrefs(ctx, savedPrefs),
	})
}
