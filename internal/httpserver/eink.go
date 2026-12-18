package httpserver

import (
	"database/sql"
	"errors"
	"html/template"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

type einkAsset struct {
	asset uiAsset
	hash  string
}

var (
	einkTemplate     = template.Must(template.ParseFS(staticFiles, "static/eink/eink.html"))
	einkAssets       = loadEinkAssets()
	einkBrowseCSSURL = versionedAssetURL("/eink/assets/eink.css", einkAssets["eink.css"].hash)
	einkBrowseJSURL  = versionedAssetURL("/eink/assets/eink.js", einkAssets["eink.js"].hash)
	einkLoginCSSURL  = versionedAssetURL("/ui/eink-login.css", einkAssets["eink.css"].hash)
	einkLoginJSURL   = versionedAssetURL("/ui/eink-login.js", einkAssets["eink.js"].hash)
)

func loadEinkAssets() map[string]einkAsset {
	assets := make(map[string]einkAsset, 2)
	for _, name := range []string{"eink.css", "eink.js"} {
		data, err := staticFiles.ReadFile("static/eink/" + name)
		if err != nil {
			continue
		}
		assets[name] = einkAsset{
			asset: newUIAsset(data, staticContentType(name)),
			hash:  shortAssetHash(data),
		}
	}
	return assets
}

func versionedAssetURL(base, hash string) string {
	if hash == "" {
		return base
	}
	return base + "?v=" + hash
}

type einkPageData struct {
	Mode        string
	UserID      string
	Redirect    string
	LoginCSSURL string
	LoginJSURL  string
	EinkCSSURL  string
	EinkJSURL   string
}

func (s *Server) serveHome(w http.ResponseWriter, r *http.Request) {
	id, query := requestDeviceID(r), r.URL.Query()
	if id != "" && query.Get("standard") != "1" {
		principal, _ := s.currentPrincipal(r)
		device, err := s.store.UserDeviceProfile(r.Context(), principal.UserID, id)
		if err != nil {
			s.renderWebError(w, err)
			return
		}
		if device != nil && device.IsEink {
			query.Set("standard", "1")
			s.renderEink(w, r, einkPageData{Mode: "redirect", UserID: principal.UserID, Redirect: "/?" + query.Encode()})
			return
		}
	}
	s.serveSPA(w, r)
}

func (s *Server) serveLogin(w http.ResponseWriter, r *http.Request) {
	target := sanitizeRedirectTarget(r.URL.Query().Get("redirect"))
	if target == "/eink" || strings.HasPrefix(target, "/eink/") || strings.HasPrefix(target, "/eink?") {
		s.renderEink(w, r, einkPageData{Mode: "login", Redirect: target})
		return
	}
	s.serveSPA(w, r)
}

func (s *Server) einkRoutes(r chi.Router) {
	r.Get("/", s.serveEink)
	r.Get("/libraries", s.serveEink)
	r.Get("/libraries/{libraryID}", s.serveEink)
	r.Get("/collections", s.serveEink)
	r.Get("/collections/{collectionID}", s.serveEink)
	r.Get("/readlists", s.serveEink)
	r.Get("/readlists/{readListID}", s.serveEink)
	r.Get("/history", s.serveEink)
	r.Get("/series/{seriesID}", s.serveEink)
	r.Get("/assets/eink.css", s.serveEinkCSS)
	r.Head("/assets/eink.css", s.serveEinkCSS)
	r.Get("/assets/eink.js", s.serveEinkJS)
	r.Head("/assets/eink.js", s.serveEinkJS)
}

func (s *Server) serveEink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var (
		err           error
		redirectRoute string
	)
	switch {
	case chi.URLParam(r, "libraryID") != "":
		rawID := chi.URLParam(r, "libraryID")
		lib, lErr := s.store.LibraryBasic(ctx, rawID)
		if lErr != nil {
			err = lErr
		} else if !s.store.IsLibraryAccessible(ctx, lib.ID) {
			err = sql.ErrNoRows
		} else if pub := lib.PublicID(); pub != "" && pub != rawID {
			redirectRoute = "/eink/libraries/" + pub
		}
	case chi.URLParam(r, "collectionID") != "":
		rawID := chi.URLParam(r, "collectionID")
		col, cErr := s.store.CollectionByID(ctx, rawID)
		err = cErr
		if err == nil {
			if pub := col.PublicID(); pub != "" && pub != rawID {
				redirectRoute = "/eink/collections/" + pub
			}
		}
	case chi.URLParam(r, "readListID") != "":
		rawID := chi.URLParam(r, "readListID")
		rl, rErr := s.store.ReadListByID(ctx, rawID)
		err = rErr
		if err == nil {
			if pub := rl.PublicID(); pub != "" && pub != rawID {
				redirectRoute = "/eink/readlists/" + pub
			}
		}
	case chi.URLParam(r, "seriesID") != "":
		rawID := chi.URLParam(r, "seriesID")
		series, sErr := s.store.SeriesByID(ctx, rawID)
		err = sErr
		if err == nil {
			if pub := series.PublicID(); pub != "" && pub != rawID {
				redirectRoute = "/eink/series/" + pub
			}
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		s.renderNotFound(w)
		return
	}
	if err != nil {
		s.renderWebError(w, err)
		return
	}
	if redirectRoute != "" {
		if r.URL.RawQuery != "" {
			redirectRoute += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, redirectRoute, http.StatusTemporaryRedirect)
		return
	}
	principal, _ := s.currentPrincipal(r)
	s.renderEink(w, r, einkPageData{Mode: "browse", UserID: principal.UserID, Redirect: r.URL.RequestURI()})
}

func (s *Server) renderEink(w http.ResponseWriter, r *http.Request, data einkPageData) {
	if data.LoginCSSURL == "" {
		data.LoginCSSURL = einkLoginCSSURL
	}
	if data.LoginJSURL == "" {
		data.LoginJSURL = einkLoginJSURL
	}
	if data.EinkCSSURL == "" {
		data.EinkCSSURL = einkBrowseCSSURL
	}
	if data.EinkJSURL == "" {
		data.EinkJSURL = einkBrowseJSURL
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err := einkTemplate.ExecuteTemplate(w, "eink.html", data); err != nil {
		s.logger.Error("render e-ink shell", "error", err)
	}
}

func (s *Server) serveEinkCSS(w http.ResponseWriter, r *http.Request) {
	serveEinkAsset(w, r, "eink.css")
}

func (s *Server) serveEinkJS(w http.ResponseWriter, r *http.Request) {
	serveEinkAsset(w, r, "eink.js")
}

func serveEinkAsset(w http.ResponseWriter, r *http.Request, name string) {
	entry, ok := einkAssets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	setStaticContentType(w, name)
	cacheControl := "no-cache"
	if entry.hash != "" && r.URL.Query().Get("v") == entry.hash {
		cacheControl = immutableStaticCache
	}
	serveValidatedAsset(w, r, entry.asset, cacheControl)
}
