package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
)

func (s *Server) unlockBookArchiveHandler(w http.ResponseWriter, r *http.Request) {
	hasMountChain := strings.TrimSpace(remotemount.IncomingMountChainFromContext(r.Context())) != "" ||
		strings.TrimSpace(strings.Join(r.Header.Values(HeaderMAMountChain), ",")) != ""
	if hasMountChain {
		allowed, err := s.store.AllowDownstreamMount(r.Context())
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		if !allowed {
			writeError(w, http.StatusForbidden, "REMOTE_MOUNT_DISABLED", "该服务器未开启允许下级挂载，请在后台管理中启用后重试。")
			return
		}
	}
	bookID := chi.URLParam(r, "bookID")
	book, err := s.resolvePhysicalBookForUnlock(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if hasMountChain {
		lib, err := s.store.LibraryBasic(r.Context(), book.LibraryID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		scope, hasScope := database.UserScopeFromContext(r.Context())
		if !hasScope {
			if principal, ok := s.currentPrincipal(r); ok {
				scope = principal.userScope()
				hasScope = true
			}
		}
		if !hasScope || !lib.Enabled || lib.UnionParentID != "" ||
			!lib.Caps().AllowedInDownstreamMountExport ||
			!scope.AllowsLibraryWithProvider(lib.ID, lib.ProviderType) ||
			!scope.CanMountLibrary(lib.ID) {
			writeError(w, http.StatusForbidden, "MOUNT_FORBIDDEN", "Current user is not authorized to mount this library.")
			return
		}
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "Invalid request body.")
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "EMPTY_PASSWORD", "请输入解压密码。")
		return
	}
	pageCount, err := s.archive.VerifyAndBindBookPassword(r.Context(), book, req.Password)
	if err != nil {
		s.archiveErrorForBookModel(r.Context(), w, book, err)
		return
	}
	if s.kobo != nil {
		s.kobo.ClearBookCooldown(book.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"bookId":    book.PublicID(),
		"pageCount": pageCount,
	})
}

func (s *Server) listArchivePasswordsHandler(w http.ResponseWriter, r *http.Request) {
	groups, err := s.store.ListArchivePasswordGroups(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	totalBindings := 0
	for _, g := range groups {
		totalBindings += len(g.Bindings)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"groups":         s.publicArchivePasswordGroups(r.Context(), groups),
		"totalPasswords": len(groups),
		"totalBindings":  totalBindings,
	})
}

func (s *Server) deleteArchivePasswordHandler(w http.ResponseWriter, r *http.Request) {
	passwordID := chi.URLParam(r, "passwordID")
	affected, err := s.store.DeleteArchivePassword(r.Context(), passwordID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Password entry not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if err := s.cache.DeleteBookPages(r.Context(), affected); err != nil {
		s.logger.Warn("purge decrypted page cache after password delete", "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":       true,
		"affectedBooks": len(affected),
	})
}

func (s *Server) deleteArchivePasswordBindingHandler(w http.ResponseWriter, r *http.Request) {
	bookID := chi.URLParam(r, "bookID")
	if resolved, err := s.store.ResolveBookID(r.Context(), bookID); err == nil {
		bookID = resolved
	} else if !errors.Is(err, sql.ErrNoRows) {
		s.writeDBError(w, r, err)
		return
	}
	affected, err := s.store.DeleteArchivePasswordBinding(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Password binding not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if err := s.cache.DeleteBookPages(r.Context(), affected); err != nil {
		s.logger.Warn("purge decrypted page cache after binding delete", "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":       true,
		"affectedBooks": len(affected),
	})
}

func (s *Server) clearArchivePasswordsHandler(w http.ResponseWriter, r *http.Request) {
	affected, err := s.store.ClearAllArchivePasswords(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if err := s.cache.DeleteBookPages(r.Context(), affected); err != nil {
		s.logger.Warn("purge decrypted page cache after clearing passwords", "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cleared":       true,
		"affectedBooks": len(affected),
	})
}
