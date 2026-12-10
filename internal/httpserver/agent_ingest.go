package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/ingest"
)

const maxAgentIngestBodyBytes int64 = 256 << 10 // 256 KiB

func decodeIngestJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "request body is required")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAgentIngestBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "Request body exceeds the 256 KiB limit.")
			return false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "unexpected trailing JSON content")
		return false
	}
	return true
}

func (s *Server) writeIngestError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ingest.ErrQueueFull):
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "QUEUE_FULL", err.Error())
	case errors.Is(err, ingest.ErrLibraryHidden):
		writeError(w, http.StatusConflict, "LIBRARY_HIDDEN", err.Error())
	case errors.Is(err, ingest.ErrUnionNotDirectlyIngestible):
		writeError(w, http.StatusBadRequest, "UNION_NOT_DIRECTLY_INGESTIBLE", err.Error())
	case errors.Is(err, ingest.ErrLibraryNotFound), errors.Is(err, ingest.ErrNoMatchingLibrary),
		errors.Is(err, ingest.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, ingest.ErrTooManyPaths):
		writeError(w, http.StatusBadRequest, "TOO_MANY_PATHS", err.Error())
	case errors.Is(err, ingest.ErrPathOutsideLibrary):
		writeError(w, http.StatusBadRequest, "PATH_OUTSIDE_LIBRARY", err.Error())
	case errors.Is(err, ingest.ErrInvalidPath):
		writeError(w, http.StatusBadRequest, "INVALID_PATH", err.Error())
	case errors.Is(err, ingest.ErrInvalidRequest):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
	case errors.Is(err, context.Canceled):
		writeError(w, 499, "REQUEST_CANCELED", "Request canceled.")
	default:
		writeError(w, http.StatusInternalServerError, "INGEST_FAILED", diagnostics.SanitizeText(err.Error()))
	}
}

func (s *Server) agentIngestNotify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.ingest == nil {
		writeError(w, http.StatusServiceUnavailable, "INGEST_UNAVAILABLE", "External ingest service is not initialized.")
		return
	}
	var req ingest.NotifyRequest
	if !decodeIngestJSON(w, r, &req) {
		return
	}
	receipt, err := s.ingest.Notify(r.Context(), req)
	if err != nil {
		s.writeIngestError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, receipt)
}

func (s *Server) agentIngestLibrary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.ingest == nil {
		writeError(w, http.StatusServiceUnavailable, "INGEST_UNAVAILABLE", "External ingest service is not initialized.")
		return
	}
	var req ingest.NotifyRequest
	if !decodeIngestJSON(w, r, &req) {
		return
	}
	pathLibID := strings.TrimSpace(chi.URLParam(r, "libraryID"))
	if req.LibraryID != "" && strings.TrimSpace(req.LibraryID) != pathLibID {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "body libraryId does not match path libraryID")
		return
	}
	req.LibraryID = pathLibID
	receipt, err := s.ingest.Notify(r.Context(), req)
	if err != nil {
		s.writeIngestError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, receipt)
}

func (s *Server) agentGetIngestStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ingestID := strings.TrimSpace(chi.URLParam(r, "ingestID"))
	if ingestID == "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Ingest job not found.")
		return
	}
	if s.ingest != nil {
		entry, err := s.ingest.GetStatus(r.Context(), ingestID)
		if err != nil {
			s.writeIngestError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, entry)
		return
	}
	entry, err := s.store.GetExternalIngestLog(r.Context(), ingestID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Ingest job not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) listIngestLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	limit := min(200, max(1, intQuery(r, "limit", 50)))
	logs, err := s.store.ListExternalIngestLogs(r.Context(), limit)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, logs)
}
