package httpserver

import (
	"net/http"
	"slices"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
)

var serverInfoActiveFeatures = []string{
	"admin_on_demand_pprof",
	"cross_device_progress_conflict",
	"eink_offload_v1",
	"fts5_cjk_fallback",
	"remote_mount",
	"signed_mirror_updates",
	"sse_last_event_id",
}

type serverInfoResponse struct {
	Service  string   `json:"service"`
	Version  string   `json:"version"`
	Features []string `json:"features"`
}

// komgaServerInfo returns the authenticated capability handshake payload
// (service name, version, and sorted active feature flags) without exposing
// host paths, internal IPs, ports, or runtime topology.
func (s *Server) komgaServerInfo(w http.ResponseWriter, _ *http.Request) {
	features := slices.Clone(serverInfoActiveFeatures)
	slices.Sort(features)
	writeJSON(w, http.StatusOK, serverInfoResponse{
		Service:  "mangaalpha",
		Version:  buildinfo.Version,
		Features: features,
	})
}
