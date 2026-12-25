package httpserver

// INVARIANT(§6.1)

import (
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

const einkRetiredGuideHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>电纸书客户端指引 · E-Ink Guide · MangaAlpha</title>
  <style>
    * { box-sizing: border-box; }
    html, body { margin: 0; padding: 0; background: #ffffff; color: #000000; font-family: sans-serif; line-height: 1.6; }
    main { max-width: 680px; margin: 24px auto; padding: 0 16px; }
    .card { border: 2px solid #000000; padding: 20px; background: #ffffff; }
    .inner { border: 1px solid #000000; padding: 16px; }
    h1 { margin: 0 0 12px; font-size: 22px; line-height: 1.3; }
    h2 { margin: 16px 0 8px; font-size: 16px; line-height: 1.4; }
    p { margin: 0 0 12px; font-size: 15px; }
    ul { margin: 0 0 16px; padding-left: 20px; }
    li { margin-bottom: 8px; }
    hr { border: 0; border-top: 1px solid #000000; margin: 18px 0; }
    .actions { margin-top: 20px; }
    .btn { display: inline-block; padding: 10px 16px; border: 2px solid #000000; background: #ffffff; color: #000000; font-weight: 700; text-decoration: none; }
  </style>
</head>
<body>
  <main>
    <section class="card">
      <div class="inner">
        <h1>网页版电纸书界面已退役 / Web E-Ink Shell Retired</h1>
        <p>服务端旧版网页 <code>/eink</code> 书架已正式退役。为了在墨水屏设备上获得零残影纯黑白书架与原生翻页体验，请改用以下原生客户端（服务端算力卸载 <code>/api/v1/eink/*</code> 与硬件探测接口继续完整保留）：</p>
        <ul>
          <li><strong>MangaAlpha Android 客户端</strong>：支持独立零 WebView 墨水屏专版（<code>mangaalpha-eink.apk</code>）以及标准版内置「电纸书模式」。</li>
          <li><strong>官方 KOReader 插件</strong>：在 Kobo / Kindle / PocketBook 等设备安装 <code>mangaalpha.koplugin</code> 直连书库并开启服务端算力卸载。</li>
        </ul>
        <hr>
        <h2>English Notice</h2>
        <p>The legacy server-rendered web <code>/eink</code> bookshelf has been retired. On E-Ink devices, please use one of the native clients below (server-side offload and device probe endpoints remain active):</p>
        <ul>
          <li><strong>MangaAlpha Android App</strong>: standalone zero-WebView E-Ink edition (<code>mangaalpha-eink.apk</code>) or built-in E-Ink Mode in the standard edition.</li>
          <li><strong>Official KOReader Plugin</strong>: install <code>mangaalpha.koplugin</code> for native E-Ink browsing, reading, and server-side image offload.</li>
        </ul>
        <div class="actions">
          <a class="btn" href="/?standard=1">返回标准网页书架 / Back to Web Bookshelf</a>
        </div>
      </div>
    </section>
  </main>
</body>
</html>
`

func (s *Server) serveHome(w http.ResponseWriter, r *http.Request) {
	s.serveSPA(w, r)
}

func (s *Server) serveLogin(w http.ResponseWriter, r *http.Request) {
	s.serveSPA(w, r)
}

func (s *Server) einkRoutes(r chi.Router) {
	r.Get("/assets/*", http.NotFound)
	r.Head("/assets/*", http.NotFound)
	r.Get("/", s.serveEink)
	r.Head("/", s.serveEink)
	r.Get("/*", s.serveEink)
	r.Head("/*", s.serveEink)
}

func (s *Server) serveEink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(einkRetiredGuideHTML)))
	w.WriteHeader(http.StatusOK)
	if r == nil || r.Method != http.MethodHead {
		_, _ = io.WriteString(w, einkRetiredGuideHTML)
	}
}
