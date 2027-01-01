package httpserver

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

func (s *Server) registerMangaBakaAdminRoutes(r chi.Router) {
	r.Get("/metadata/mangabaka", s.getMangaBakaStatus)
	r.Post("/metadata/mangabaka/sync", s.startMangaBakaSync)
	r.Put("/metadata/mangabaka/config", s.putMangaBakaConfig)
	r.Delete("/metadata/mangabaka", s.deleteMangaBaka)
}

func (s *Server) getMangaBakaStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.metadata.MangaBakaStatus(r.Context())
	s.metadataResult(w, http.StatusOK, status, err)
}

func (s *Server) startMangaBakaSync(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force         bool `json:"force"`
		AllowCellular bool `json:"allowCellular"`
	}
	if !decodeOptionalJSONOrWriteError(w, r, &req) {
		return
	}
	run, err := s.metadata.StartMangaBakaSync(offlineDownloadContext(r, req.AllowCellular), req.Force)
	s.metadataResult(w, http.StatusAccepted, run, err)
}

func (s *Server) putMangaBakaConfig(w http.ResponseWriter, r *http.Request) {
	var req extmeta.MangaBakaConfigUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	status, err := s.metadata.UpdateMangaBakaConfig(r.Context(), req)
	s.metadataResult(w, http.StatusOK, status, err)
}

func (s *Server) deleteMangaBaka(w http.ResponseWriter, r *http.Request) {
	s.metadataResult(w, http.StatusNoContent, nil, s.metadata.DeleteMangaBaka(r.Context()))
}
