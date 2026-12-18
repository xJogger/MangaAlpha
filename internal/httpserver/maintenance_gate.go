package httpserver

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
)

type healthStatusResponse struct {
	Service        string `json:"service"`
	Status         string `json:"status"`
	Upgrading      bool   `json:"upgrading"`
	UpgradeTask    string `json:"upgradeTask"`
	UpgradePercent int    `json:"upgradePercent"`
	Phase          string `json:"phase"`
	RowsDone       int64  `json:"rowsDone"`
	RowsTotal      int64  `json:"rowsTotal"`
	ElapsedMs      int64  `json:"elapsedMs"`
	Message        string `json:"message"`
}

func (s *Server) buildHealthStatus() healthStatusResponse {
	resp := healthStatusResponse{
		Service: "mangaalpha",
		Status:  "ok",
	}
	if s.upgradeGate != nil {
		snap := s.upgradeGate.Snapshot()
		resp.Upgrading = snap.Upgrading
		resp.UpgradeTask = snap.UpgradeTask
		resp.UpgradePercent = snap.UpgradePercent
		resp.Phase = snap.Phase
		resp.RowsDone = snap.RowsDone
		resp.RowsTotal = snap.RowsTotal
		resp.ElapsedMs = snap.ElapsedMs
		resp.Message = snap.Message
	}
	return resp
}

func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) {
	payload := s.buildHealthStatus()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func isUpgradeMaintenanceAllowedPath(method, p string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		if p == "/health" || p == "/api/maintenance/status" || p == "/favicon.ico" || strings.HasPrefix(p, "/ui/") {
			return true
		}
	}
	if method == http.MethodGet && p == "/admin/api/settings" {
		return true
	}
	return false
}

func isBrowserHTMLNavigationRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if isAPIRequestPath(r.URL.Path) {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// upgradeMaintenanceMiddleware intercepts traffic while one-time major startup
// migrations are executing on UpgradeMaintenanceGate, keeping /health,
// /api/maintenance/status, /ui/*, /favicon.ico, and authenticated GET /admin/api/settings
// accessible while returning 503 Retry-After for all other requests. INVARIANT(§2.9)
func (s *Server) upgradeMaintenanceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.upgradeGate == nil || s.upgradeGate.Ready() {
			next.ServeHTTP(w, r)
			return
		}
		if isUpgradeMaintenanceAllowedPath(r.Method, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		h := w.Header()
		h.Set("Retry-After", "2")
		h.Set("Cache-Control", "no-store")

		if isBrowserHTMLNavigationRequest(r) {
			h.Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			if r.Method == http.MethodHead {
				return
			}
			_, _ = io.WriteString(w, renderUpgradeMaintenanceHTML(s.buildHealthStatus()))
			return
		}

		h.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.WriteString(w, `{"error":{"code":"UPGRADE_MAINTENANCE","message":"One-time version upgrade in progress, please retry shortly."}}`+"\n")
	})
}

func renderUpgradeMaintenanceHTML(status healthStatusResponse) string {
	taskLabel := strings.TrimSpace(status.UpgradeTask)
	if taskLabel == "" {
		taskLabel = "正在执行一次性数据库结构升级"
	}
	pct := status.UpgradePercent
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	rowsText := "正在准备升级任务…"
	if status.RowsTotal > 0 {
		rowsText = fmt.Sprintf("已处理 %d / %d 条记录", status.RowsDone, status.RowsTotal)
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="2">
<title>书库升级维护中 - MangaAlpha</title>
<style>
:root{color-scheme:light dark;--bg:#f6f7f9;--card:#ffffff;--border:#e2e6ec;--text:#181c22;--muted:#5c6674;--accent:#2563eb;--track:#e5e9f0}
@media(prefers-color-scheme:dark){:root{--bg:#0f1217;--card:#171c24;--border:#27303d;--text:#edf1f7;--muted:#98a4b5;--accent:#60a5fa;--track:#232b37}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:16px;background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}
.card{width:100%%;max-width:460px;background:var(--card);border:1px solid var(--border);border-radius:14px;padding:24px;box-shadow:0 10px 28px rgba(0,0,0,.08)}
h1{margin:0 0 8px;font-size:1.2rem;line-height:1.4}
p{margin:0;color:var(--muted);font-size:.92rem;line-height:1.55}
.stage{margin-top:18px;font-weight:600;font-size:.96rem;color:var(--text)}
.bar-wrap{margin-top:10px;height:10px;border-radius:999px;background:var(--track);overflow:hidden}
.bar{height:100%%;background:var(--accent);border-radius:999px;transition:width .35s ease}
.meta{margin-top:10px;display:flex;justify-content:space-between;gap:12px;font-size:.85rem;color:var(--muted)}
.tip{margin-top:16px;font-size:.82rem;color:var(--muted)}
</style>
</head>
<body>
<main class="card" role="status" aria-live="polite">
<h1>书库正在执行一次性升级</h1>
<p>正在优化数据库索引与数据结构，升级完成后将自动进入书架，请勿强制关闭服务。</p>
<div class="stage" id="ma-task">%s</div>
<div class="bar-wrap"><div class="bar" id="ma-bar" style="width:%d%%"></div></div>
<div class="meta"><span id="ma-rows">%s</span><span id="ma-pct">%d%%</span></div>
<div class="tip">页面每秒自动检测进度，完成后将自动刷新。</div>
</main>
<script>
(function(){
  var inFlight=false;
  var taskEl=document.getElementById('ma-task');
  var barEl=document.getElementById('ma-bar');
  var rowsEl=document.getElementById('ma-rows');
  var pctEl=document.getElementById('ma-pct');
  function poll(){
    if(inFlight)return;
    inFlight=true;
    fetch('/health',{cache:'no-store',credentials:'same-origin'}).then(function(res){
      return res.ok?res.json():null;
    }).then(function(data){
      if(!data)return;
      if(data.upgrading===false){window.location.reload();return;}
      if(data.upgradeTask&&taskEl)taskEl.textContent=data.upgradeTask;
      var p=typeof data.upgradePercent==='number'?Math.max(0,Math.min(100,data.upgradePercent)):0;
      if(barEl)barEl.style.width=p+'%%';
      if(pctEl)pctEl.textContent=p+'%%';
      if(rowsEl&&data.rowsTotal>0)rowsEl.textContent='已处理 '+data.rowsDone+' / '+data.rowsTotal+' 条记录';
    }).catch(function(){}).finally(function(){inFlight=false;});
  }
  setInterval(poll,1000);
})();
</script>
</body>
</html>
`, html.EscapeString(taskLabel), pct, html.EscapeString(rowsText), pct)
}
