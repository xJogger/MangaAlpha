package httpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const maintenanceExportMaxBodyBytes = 16 << 10

type healthStatusResponse struct {
	Service        string `json:"service"`
	Status         string `json:"status"`
	Upgrading      bool   `json:"upgrading"`
	Failed         bool   `json:"failed"`
	ErrorCode      string `json:"errorCode,omitempty"`
	UpgradeTask    string `json:"upgradeTask"`
	SubStage       string `json:"subStage,omitempty"`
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
		resp.Failed = snap.Failed
		resp.ErrorCode = snap.ErrorCode
		resp.UpgradeTask = snap.UpgradeTask
		resp.SubStage = snap.SubStage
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
	if (method == http.MethodGet || method == http.MethodPost) && p == "/admin/api/diagnostics/export" {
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
// migrations are executing (or failed) on UpgradeMaintenanceGate, keeping /health,
// /api/maintenance/status, /ui/*, /favicon.ico, authenticated GET /admin/api/settings,
// and zero-write-lock GET/POST /admin/api/diagnostics/export accessible while
// returning 503 Retry-After for all other requests. INVARIANT(§2.9)
func (s *Server) upgradeMaintenanceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.upgradeGate == nil || s.upgradeGate.Ready() {
			next.ServeHTTP(w, r)
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodPost) && r.URL.Path == "/admin/api/diagnostics/export" {
			s.serveMaintenanceDiagnosticsExport(w, r)
			return
		}
		if isUpgradeMaintenanceAllowedPath(r.Method, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		status := s.buildHealthStatus()
		h := w.Header()
		if status.Failed {
			h.Set("Retry-After", "30")
		} else {
			h.Set("Retry-After", "2")
		}
		h.Set("Cache-Control", "no-store")

		if isBrowserHTMLNavigationRequest(r) {
			h.Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			if r.Method == http.MethodHead {
				return
			}
			_, _ = io.WriteString(w, renderUpgradeMaintenanceHTML(status))
			return
		}

		h.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method == http.MethodHead {
			return
		}
		if status.Failed {
			_, _ = io.WriteString(w, `{"error":{"code":"UPGRADE_FAILED","message":"Startup database upgrade failed; export diagnostics logs to investigate."}}`+"\n")
			return
		}
		_, _ = io.WriteString(w, `{"error":{"code":"UPGRADE_MAINTENANCE","message":"One-time version upgrade in progress, please retry shortly."}}`+"\n")
	})
}

// serveMaintenanceDiagnosticsExport handles GET/POST /admin/api/diagnostics/export
// while UpgradeMaintenanceGate is closed (upgrading or failed) using strictly
// read-only SQLite queries (ReadOnlyAuthDB) with zero INSERT/UPDATE/DELETE
// operations so exports succeed immediately even under a long BEGIN IMMEDIATE
// upgrade write lock. INVARIANT(§2.9)
func (s *Server) serveMaintenanceDiagnosticsExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "Database store is unavailable.")
		return
	}
	claimed, err := s.store.HasAdminReadOnly(r.Context())
	if err != nil {
		s.writeDBErrorMessage(w, r, err, "Failed to verify authentication state.")
		return
	}
	if !claimed {
		writeError(w, http.StatusUnauthorized, "SETUP_REQUIRED", "Initial administrator password setup is required.")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.serveMaintenanceDiagnosticsExportGet(w, r)
	case http.MethodPost:
		s.serveMaintenanceDiagnosticsExportPost(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed.")
	}
}

func (s *Server) serveMaintenanceDiagnosticsExportGet(w http.ResponseWriter, r *http.Request) {
	// Stage 1: Explicit X-API-Key / Bearer takes highest priority and fails closed.
	if hasExplicitAPIKeyAuth(r) {
		for _, rawKey := range candidateAPIKeys(r) {
			user, ok, err := s.store.LookupAPIKeyUserReadOnly(r.Context(), rawKey)
			if err != nil {
				s.writeDBErrorMessage(w, r, err, "Failed to verify credentials.")
				return
			}
			if ok && user.Enabled {
				if !user.IsAdmin() {
					writeError(w, http.StatusForbidden, "FORBIDDEN", "Administrator privileges required.")
					return
				}
				s.writeDiagnosticsExportResponse(w, r)
				return
			}
		}
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return
	}

	basicUser, basicPass, hasBasic := r.BasicAuth()

	// Stage 2: Active session cookie / X-Auth-Token verified read-only (zero UPDATE auth_sessions).
	for _, tok := range candidateSessionTokens(r) {
		user, ok, err := s.store.ValidateSessionUserReadOnly(r.Context(), tok)
		if err != nil {
			s.writeDBErrorMessage(w, r, err, "Failed to verify session.")
			return
		}
		if ok && user.Enabled {
			if hasBasic && !strings.EqualFold(user.Username, basicUser) {
				continue
			}
			if expectedUID := strings.TrimSpace(r.Header.Get("X-FK115-User-Id")); expectedUID != "" && expectedUID != user.ID {
				writeError(w, http.StatusConflict, "USER_CONTEXT_MISMATCH", "Active session user changed; please reload.")
				return
			}
			if !user.IsAdmin() {
				writeError(w, http.StatusForbidden, "FORBIDDEN", "Administrator privileges required.")
				return
			}
			s.writeDiagnosticsExportResponse(w, r)
			return
		}
	}

	// Stage 3: Explicit HTTP Basic Auth verified read-only with brute-force limiter & argonSem.
	if hasBasic {
		clientIP := s.trustedProxies.clientIP(r)
		if allowed, retryAfter := s.authLimiter.AllowAccount(clientIP, basicUser); !allowed {
			writeRateLimited(w, retryAfter)
			return
		}
		user, ok, err := s.store.VerifyUserPasswordReadOnly(r.Context(), basicUser, basicPass)
		if err != nil {
			s.writeDBErrorMessage(w, r, err, "Failed to verify credentials.")
			return
		}
		if !ok || !user.Enabled {
			s.authLimiter.RecordAccountFailure(clientIP, basicUser)
			if !isBrowserUIXHR(r) {
				w.Header().Set("WWW-Authenticate", `Basic realm="fake-komga-115"`)
			}
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
			return
		}
		s.authLimiter.RecordAccountSuccess(clientIP, basicUser)
		if !user.IsAdmin() {
			writeError(w, http.StatusForbidden, "FORBIDDEN", "Administrator privileges required.")
			return
		}
		s.writeDiagnosticsExportResponse(w, r)
		return
	}

	if !isBrowserUIXHR(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="fake-komga-115"`)
	}
	writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
}

func (s *Server) serveMaintenanceDiagnosticsExportPost(w http.ResponseWriter, r *http.Request) {
	if !s.checkSameOriginCSRF(r) {
		writeError(w, http.StatusForbidden, "CSRF_REJECTED", "Cross-origin request rejected.")
		return
	}
	username, password, errStatus, errCode, errMsg := parseMaintenanceExportCredentials(w, r)
	if errStatus != 0 {
		writeError(w, errStatus, errCode, errMsg)
		return
	}
	clientIP := s.trustedProxies.clientIP(r)
	if allowed, retryAfter := s.authLimiter.AllowAccount(clientIP, username); !allowed {
		writeRateLimited(w, retryAfter)
		return
	}
	user, ok, err := s.store.VerifyUserPasswordReadOnly(r.Context(), username, password)
	if err != nil {
		s.writeDBErrorMessage(w, r, err, "Failed to verify credentials.")
		return
	}
	if !ok || !user.Enabled {
		s.authLimiter.RecordAccountFailure(clientIP, username)
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "用户名或密码不正确")
		return
	}
	s.authLimiter.RecordAccountSuccess(clientIP, username)
	if !user.IsAdmin() {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "需要管理员权限才能导出诊断日志")
		return
	}
	s.writeDiagnosticsExportResponse(w, r)
}

func parseMaintenanceExportCredentials(w http.ResponseWriter, r *http.Request) (username, password string, status int, code, msg string) {
	mediaType := ""
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		if parsed, _, err := mime.ParseMediaType(ct); err == nil {
			mediaType = strings.ToLower(strings.TrimSpace(parsed))
		}
	}
	limited := http.MaxBytesReader(w, r.Body, maintenanceExportMaxBodyBytes)
	if mediaType == "application/x-www-form-urlencoded" {
		raw, err := io.ReadAll(limited)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return "", "", http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Request body is too large."
			}
			return "", "", http.StatusBadRequest, "INVALID_REQUEST", "Invalid form payload."
		}
		vals, err := url.ParseQuery(string(raw))
		if err != nil {
			return "", "", http.StatusBadRequest, "INVALID_REQUEST", "Invalid form payload."
		}
		return strings.TrimSpace(vals.Get("username")), vals.Get("password"), 0, "", ""
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return "", "", http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Request body is too large."
		}
		return "", "", http.StatusBadRequest, "INVALID_REQUEST", "Invalid JSON payload."
	}
	return strings.TrimSpace(req.Username), req.Password, 0, "", ""
}

func formatIntWithCommas(n int64) string {
	neg := n < 0
	raw := strconv.FormatInt(n, 10)
	if neg {
		raw = raw[1:]
	}
	if len(raw) <= 3 {
		if neg {
			return "-" + raw
		}
		return raw
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

func renderUpgradeMaintenanceHTML(status healthStatusResponse) string {
	taskLabel := strings.TrimSpace(status.UpgradeTask)
	if taskLabel == "" {
		taskLabel = "正在执行一次性数据库结构升级"
	}
	subStage := strings.TrimSpace(status.SubStage)
	pct := status.UpgradePercent
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	rowsText := "正在准备升级任务…"
	if status.RowsTotal > 0 {
		rowsText = fmt.Sprintf("已处理 %s / %s 条记录", formatIntWithCommas(status.RowsDone), formatIntWithCommas(status.RowsTotal))
	}
	elapsedSecs := status.ElapsedMs / 1000
	if elapsedSecs < 0 {
		elapsedSecs = 0
	}
	elapsedText := fmt.Sprintf("已运行 %ds", elapsedSecs)

	cardClass := "card"
	titleText := "书库正在执行一次性升级"
	descText := "正在优化数据库索引与数据结构，升级完成后将自动进入书架，请勿强制关闭服务。"
	tipText := "页面每秒平滑检测进度，完成后将自动进入书架。"
	errBoxStyle := "display:none"
	errCodeText := strings.TrimSpace(status.ErrorCode)
	if errCodeText == "" {
		errCodeText = "UPGRADE_FAILED"
	}
	initialFailedJS := "false"
	if status.Failed {
		cardClass = "card is-failed"
		titleText = "书库升级失败"
		descText = "数据库升级过程中发生错误，服务已暂停进入书架以保护数据安全。请先导出脱敏诊断日志排查原因，修复后再重启服务。"
		tipText = "已停止自动刷新，避免中断故障排查与日志导出。"
		errBoxStyle = ""
		initialFailedJS = "true"
	}
	subStageStyle := ""
	if subStage == "" {
		subStageStyle = "display:none"
	}

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>书库升级维护中 - MangaAlpha</title>
<style>
:root{color-scheme:light dark;--bg:#f6f7f9;--card:#ffffff;--border:#e2e6ec;--text:#181c22;--muted:#5c6674;--accent:#2563eb;--track:#e5e9f0;--danger:#dc2626;--danger-bg:#fef2f2;--danger-border:#fecaca;--input-bg:#ffffff;--btn-bg:#eef2f7;--btn-text:#181c22}
@media(prefers-color-scheme:dark){:root{--bg:#0f1217;--card:#171c24;--border:#27303d;--text:#edf1f7;--muted:#98a4b5;--accent:#60a5fa;--track:#232b37;--danger:#f87171;--danger-bg:#2a1417;--danger-border:#7f1d1d;--input-bg:#10151c;--btn-bg:#222b38;--btn-text:#edf1f7}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:16px;background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}
.card{width:100%%;max-width:480px;background:var(--card);border:1px solid var(--border);border-radius:14px;padding:24px;box-shadow:0 10px 28px rgba(0,0,0,.08)}
.card.is-failed{border-color:var(--danger);box-shadow:0 10px 28px rgba(220,38,38,.14)}
h1{margin:0 0 8px;font-size:1.2rem;line-height:1.4}
.card.is-failed h1{color:var(--danger)}
p{margin:0;color:var(--muted);font-size:.92rem;line-height:1.55}
.err-box{margin-top:14px;padding:12px 14px;border-radius:10px;background:var(--danger-bg);border:1px solid var(--danger-border);color:var(--danger);font-size:.86rem;line-height:1.5}
.err-code{font-weight:700;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
.stage{margin-top:18px;font-weight:600;font-size:.96rem;color:var(--text)}
.substage{margin-top:6px;font-size:.86rem;color:var(--muted)}
.bar-wrap{margin-top:10px;height:10px;border-radius:999px;background:var(--track);overflow:hidden}
.bar{height:100%%;background:var(--accent);border-radius:999px;transition:width .35s ease}
.card.is-failed .bar{background:var(--danger)}
.meta{margin-top:10px;display:flex;flex-wrap:wrap;justify-content:space-between;gap:8px 12px;font-size:.85rem;color:var(--muted)}
.meta-right{display:flex;gap:10px}
.tip{margin-top:14px;font-size:.82rem;color:var(--muted)}
.diag-area{margin-top:18px;padding-top:16px;border-top:1px solid var(--border)}
.btn{display:inline-flex;align-items:center;justify-content:center;width:100%%;padding:10px 14px;border-radius:9px;border:1px solid var(--border);background:var(--btn-bg);color:var(--btn-text);font-size:.9rem;font-weight:600;cursor:pointer}
.btn-primary{background:var(--accent);border-color:var(--accent);color:#ffffff}
.btn:disabled{opacity:.65;cursor:not-allowed}
.diag-msg{margin-top:10px;font-size:.84rem;color:var(--muted);line-height:1.45;word-break:break-word}
.diag-msg.is-err{color:var(--danger)}
.auth-form{margin-top:12px;padding:12px;border-radius:10px;border:1px solid var(--border);display:flex;flex-direction:column;gap:10px}
.auth-hint{font-size:.82rem;color:var(--muted);line-height:1.45}
.field-input{width:100%%;padding:9px 11px;border-radius:8px;border:1px solid var(--border);background:var(--input-bg);color:var(--text);font-size:.9rem}
</style>
</head>
<body>
<main class="%s" id="ma-card" role="status" aria-live="polite">
<h1 id="ma-title">%s</h1>
<p id="ma-desc">%s</p>
<div class="err-box" id="ma-err-box" style="%s">
<div>错误码：<span class="err-code" id="ma-err-code">%s</span></div>
<div>请点击下方按钮导出脱敏升级诊断日志；检查磁盘空间、文件权限或日志详情后重启服务。</div>
</div>
<div class="stage" id="ma-task">%s</div>
<div class="substage" id="ma-substage" style="%s">%s</div>
<div class="bar-wrap"><div class="bar" id="ma-bar" style="width:%d%%"></div></div>
<div class="meta"><span id="ma-rows">%s</span><span class="meta-right"><span id="ma-elapsed">%s</span><span id="ma-pct">%d%%</span></span></div>
<div class="tip" id="ma-tip">%s</div>
<section class="diag-area">
<button type="button" class="btn" id="ma-export-btn">导出升级诊断日志 (.txt)</button>
<div class="diag-msg" id="ma-export-msg" style="display:none"></div>
<form class="auth-form" id="ma-auth-form" style="display:none" novalidate>
<div class="auth-hint">请输入管理员账号与密码以验证身份并下载脱敏诊断日志（仅校验本次下载，不写入数据库会话）。</div>
<input class="field-input" id="ma-user" name="username" type="text" autocomplete="username" placeholder="管理员账号" required>
<input class="field-input" id="ma-pass" name="password" type="password" autocomplete="current-password" placeholder="管理员密码" required>
<button type="submit" class="btn btn-primary" id="ma-auth-submit">验证并下载诊断日志</button>
</form>
</section>
</main>
<script>
(function(){
  var inFlight=false;
  var stopped=%s;
  var timer=null;
  var cardEl=document.getElementById('ma-card');
  var titleEl=document.getElementById('ma-title');
  var descEl=document.getElementById('ma-desc');
  var errBoxEl=document.getElementById('ma-err-box');
  var errCodeEl=document.getElementById('ma-err-code');
  var taskEl=document.getElementById('ma-task');
  var subEl=document.getElementById('ma-substage');
  var barEl=document.getElementById('ma-bar');
  var rowsEl=document.getElementById('ma-rows');
  var elapsedEl=document.getElementById('ma-elapsed');
  var pctEl=document.getElementById('ma-pct');
  var tipEl=document.getElementById('ma-tip');
  var exportBtn=document.getElementById('ma-export-btn');
  var exportMsgEl=document.getElementById('ma-export-msg');
  var authForm=document.getElementById('ma-auth-form');
  var userInput=document.getElementById('ma-user');
  var passInput=document.getElementById('ma-pass');
  var authSubmit=document.getElementById('ma-auth-submit');

  function formatNum(n){
    if(typeof n!=='number'||!isFinite(n))return '0';
    return String(Math.floor(n)).replace(/\B(?=(\d{3})+(?!\d))/g,',');
  }
  function stopPolling(){
    stopped=true;
    if(timer!==null){clearInterval(timer);timer=null;}
  }
  function setExportMsg(text,isErr){
    if(!exportMsgEl)return;
    if(!text){exportMsgEl.style.display='none';exportMsgEl.textContent='';exportMsgEl.className='diag-msg';return;}
    exportMsgEl.textContent=text;
    exportMsgEl.className=isErr?'diag-msg is-err':'diag-msg';
    exportMsgEl.style.display='';
  }
  function showAuthForm(){
    if(authForm){
      authForm.style.display='';
      if(userInput&&!userInput.value){try{userInput.focus();}catch(_){}}
    }
  }
  function parseFilename(cd){
    if(!cd)return 'mangaalpha-diagnostics.txt';
    var m=/filename="([^"]+)"/i.exec(cd);
    return (m&&m[1])?m[1]:'mangaalpha-diagnostics.txt';
  }
  function triggerDownload(blob,filename){
    var url=URL.createObjectURL(blob);
    var a=document.createElement('a');
    a.href=url;
    a.download=filename||'mangaalpha-diagnostics.txt';
    document.body.appendChild(a);
    a.click();
    setTimeout(function(){document.body.removeChild(a);URL.revokeObjectURL(url);},1000);
  }
  function readErrMsg(res,fallback){
    return res.json().then(function(body){
      if(body&&body.error&&body.error.message)return body.error.message;
      return fallback;
    }).catch(function(){return fallback;});
  }
  function applyFailedState(data){
    stopPolling();
    if(cardEl)cardEl.className='card is-failed';
    if(titleEl)titleEl.textContent='书库升级失败';
    if(descEl)descEl.textContent='数据库升级过程中发生错误，服务已暂停进入书架以保护数据安全。请先导出脱敏诊断日志排查原因，修复后再重启服务。';
    if(errBoxEl)errBoxEl.style.display='';
    if(errCodeEl)errCodeEl.textContent=(data&&data.errorCode)?data.errorCode:'UPGRADE_FAILED';
    if(tipEl)tipEl.textContent='已停止自动刷新，避免中断故障排查与日志导出。';
    updateProgressFields(data);
  }
  function updateProgressFields(data){
    if(!data)return;
    if(data.upgradeTask&&taskEl)taskEl.textContent=data.upgradeTask;
    if(subEl){
      if(data.subStage){subEl.textContent=data.subStage;subEl.style.display='';}
      else{subEl.textContent='';subEl.style.display='none';}
    }
    var p=typeof data.upgradePercent==='number'?Math.max(0,Math.min(100,data.upgradePercent)):0;
    if(barEl)barEl.style.width=p+'%%';
    if(pctEl)pctEl.textContent=p+'%%';
    if(rowsEl&&data.rowsTotal>0){
      rowsEl.textContent='已处理 '+formatNum(data.rowsDone)+' / '+formatNum(data.rowsTotal)+' 条记录';
    }
    if(elapsedEl&&typeof data.elapsedMs==='number'){
      var secs=Math.max(0,Math.floor(data.elapsedMs/1000));
      elapsedEl.textContent='已运行 '+secs+'s';
    }
  }
  function poll(){
    if(stopped||inFlight)return;
    inFlight=true;
    fetch('/api/maintenance/status',{cache:'no-store',credentials:'same-origin'}).then(function(res){
      return res.ok?res.json():null;
    }).then(function(data){
      if(!data)return;
      if(data.failed===true){applyFailedState(data);return;}
      if(data.upgrading===false){stopPolling();window.location.reload();return;}
      updateProgressFields(data);
    }).catch(function(){}).finally(function(){inFlight=false;});
  }
  if(!stopped){
    timer=setInterval(poll,1000);
  }
  if(exportBtn){
    exportBtn.addEventListener('click',function(){
      setExportMsg('正在获取脱敏诊断日志…',false);
      exportBtn.disabled=true;
      fetch('/admin/api/diagnostics/export',{
        method:'GET',
        cache:'no-store',
        credentials:'same-origin',
        headers:{'X-FK115-UI':'1'}
      }).then(function(res){
        if(res.ok){
          var fname=parseFilename(res.headers.get('Content-Disposition'));
          return res.blob().then(function(blob){
            triggerDownload(blob,fname);
            setExportMsg('已开始下载脱敏诊断日志。',false);
          });
        }
        if(res.status===401){
          showAuthForm();
          setExportMsg('当前未登录管理员账号，请在下方输入管理员账号和密码。',false);
          return;
        }
        if(res.status===403){
          showAuthForm();
          setExportMsg('当前登录账号无管理员权限，请改用管理员账号密码验证下载。',true);
          return;
        }
        return readErrMsg(res,'导出失败（HTTP '+res.status+'）').then(function(msg){
          setExportMsg(msg,true);
        });
      }).catch(function(){
        setExportMsg('网络异常，暂时无法导出诊断日志。',true);
      }).finally(function(){exportBtn.disabled=false;});
    });
  }
  if(authForm){
    authForm.addEventListener('submit',function(ev){
      ev.preventDefault();
      var u=userInput?userInput.value.trim():'';
      var p=passInput?passInput.value:'';
      if(!u||!p){setExportMsg('请输入管理员账号和密码。',true);return;}
      if(authSubmit)authSubmit.disabled=true;
      setExportMsg('正在验证管理员身份并生成诊断日志…',false);
      fetch('/admin/api/diagnostics/export',{
        method:'POST',
        cache:'no-store',
        credentials:'same-origin',
        headers:{'Content-Type':'application/json','X-FK115-UI':'1'},
        body:JSON.stringify({username:u,password:p})
      }).then(function(res){
        if(res.ok){
          var fname=parseFilename(res.headers.get('Content-Disposition'));
          return res.blob().then(function(blob){
            triggerDownload(blob,fname);
            if(passInput)passInput.value='';
            setExportMsg('验证成功，已开始下载脱敏诊断日志。',false);
          });
        }
        return readErrMsg(res,'验证失败（HTTP '+res.status+'）').then(function(msg){
          setExportMsg(msg,true);
        });
      }).catch(function(){
        setExportMsg('网络异常，验证请求未能送达。',true);
      }).finally(function(){if(authSubmit)authSubmit.disabled=false;});
    });
  }
})();
</script>
</body>
</html>
`,
		cardClass,
		html.EscapeString(titleText),
		html.EscapeString(descText),
		errBoxStyle,
		html.EscapeString(errCodeText),
		html.EscapeString(taskLabel),
		subStageStyle,
		html.EscapeString(subStage),
		pct,
		html.EscapeString(rowsText),
		html.EscapeString(elapsedText),
		pct,
		html.EscapeString(tipText),
		initialFailedJS,
	)
}
