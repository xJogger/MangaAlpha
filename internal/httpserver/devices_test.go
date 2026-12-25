package httpserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const devicesAPI = "/admin/api/me/devices"

func TestUserDeviceEndpoints(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)
	alice := f.user(t, "alice", false)
	bob := f.user(t, "bob", false)
	request := func(user, method, path, body, headerID, cookieID string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if user != "" {
			req.SetBasicAuth(user, v33TestPassword)
		}
		if headerID != "" {
			req.Header.Set("X-FK115-Device-Id", headerID)
		}
		if cookieID != "" {
			req.AddCookie(&http.Cookie{Name: deviceCookieName, Value: cookieID})
		}
		req.Header.Set("User-Agent", "Device fixture")
		return f.serve(t, req, status)
	}
	request("", "GET", devicesAPI, "", "", "", 401)

	reg := request("bob", "POST", devicesAPI+"/register", `{"deviceId":"  bob-tablet  ","label":"  Tablet  ","isEink":true}`, "", "", 200)
	tablet := decodeV33[database.UserDevice](t, reg)
	if tablet.DeviceID != "bob-tablet" || tablet.Label != "Tablet" || !tablet.IsEink || !tablet.Current || tablet.LastSeenAt <= 0 {
		t.Fatalf("registration = %+v", tablet)
	}
	cookies := reg.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != deviceCookieName || cookies[0].Value != tablet.DeviceID ||
		cookies[0].Path != "/" || cookies[0].MaxAge != 31536000 || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected registration cookies: %+v", cookies)
	}
	generated := decodeV33[database.UserDevice](t,
		request("bob", "POST", devicesAPI+"/register", `{"label":"Desktop"}`, "", tablet.DeviceID, 200))
	if !regexp.MustCompile(`^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`).MatchString(generated.DeviceID) || generated.IsEink {
		t.Fatalf("generated device = %+v", generated)
	}

	account := func(user, header, cookie string) *database.DeviceProfile {
		t.Helper()
		resp := request(user, "GET", "/admin/api/me", "", header, cookie, 200)
		return decodeV33[struct {
			CurrentDevice *database.DeviceProfile `json:"currentDevice"`
		}](t, resp).CurrentDevice
	}
	if got := account("bob", "", tablet.DeviceID); got == nil || *got != tablet.DeviceProfile {
		t.Fatalf("cookie-selected device = %+v", got)
	}
	if got := account("bob", " "+generated.DeviceID+" ", tablet.DeviceID); got == nil || got.DeviceID != generated.DeviceID {
		t.Fatalf("header-selected device = %+v", got)
	}
	if got := account("bob", "unknown-device", tablet.DeviceID); got != nil {
		t.Fatalf("unregistered header selected %+v", got)
	}

	list := func(user, headerID, cookieID string) []database.UserDevice {
		t.Helper()
		return decodeV33[[]database.UserDevice](t, request(user, "GET", devicesAPI, "", headerID, cookieID, 200))
	}
	if items := list("alice", tablet.DeviceID, tablet.DeviceID); len(items) != 0 {
		t.Fatalf("Alice list exposed Bob's devices: %+v", items)
	}
	if got := account("alice", "", tablet.DeviceID); got != nil {
		t.Fatalf("Alice account exposed Bob's device: %+v", got)
	}
	request("alice", "PATCH", devicesAPI+"/"+tablet.DeviceID, `{"label":"Wrong"}`, "", "", 404)
	request("alice", "DELETE", devicesAPI+"/"+tablet.DeviceID, "", "", "", 404)

	patch := decodeV33[database.UserDevice](t,
		request("bob", "PATCH", devicesAPI+"/"+tablet.DeviceID, `{"label":"  Remote tablet  ","isEink":false}`, generated.DeviceID, tablet.DeviceID, 200))
	if patch.Current || patch.IsEink || patch.Label != "Remote tablet" || patch.LastSeenAt != tablet.LastSeenAt {
		t.Fatalf("remote patch = %+v", patch)
	}
	request("bob", "PATCH", devicesAPI+"/"+tablet.DeviceID, `{"isEink":true}`, generated.DeviceID, "", 200)
	f.exec(t, "UPDATE user_devices SET last_seen_at=1,updated_at=1 WHERE user_id=?", bob.ID)
	reregistered := decodeV33[database.UserDevice](t,
		request("bob", "POST", devicesAPI+"/register", `{"deviceId":"bob-tablet","label":" "}`, "", "", 200))
	if !reregistered.IsEink || reregistered.Label != "Remote tablet" || reregistered.LastSeenAt <= 1 {
		t.Fatalf("re-register without preferences = %+v", reregistered)
	}
	items := list("bob", generated.DeviceID, tablet.DeviceID)
	if len(items) != 2 || items[0].DeviceID != tablet.DeviceID || items[0].Current || !items[1].Current {
		t.Fatalf("ordered device list = %+v", items)
	}
	var userAgent string
	if err := f.store.DB().QueryRow("SELECT user_agent FROM user_devices WHERE user_id=? AND device_id=?", bob.ID, tablet.DeviceID).Scan(&userAgent); err != nil || userAgent != "Device fixture" {
		t.Fatalf("stored User-Agent = %q, %v", userAgent, err)
	}

	request("bob", "POST", devicesAPI+"/register", `{"deviceId":"bob-tablet","isEink":false}`, "", "", 200)
	if got := account("bob", tablet.DeviceID, ""); got == nil || got.IsEink {
		t.Fatalf("explicit false on re-register = %+v", got)
	}
	for _, id := range []string{"abc", "bad/id", "电纸书设备", strings.Repeat("a", 65)} {
		request("bob", "POST", devicesAPI+"/register", `{"deviceId":"`+id+`"}`, "", "", 400)
	}
	request("bob", "PATCH", devicesAPI+"/"+tablet.DeviceID, `{"label":"`+strings.Repeat("字", 121)+`"}`, "", "", 400)
	request("bob", "PATCH", devicesAPI+"/"+tablet.DeviceID, `{"label":"  "}`, "", "", 200)
	if got := account("bob", tablet.DeviceID, ""); got == nil || got.Label != "" {
		t.Fatalf("clear label = %+v", got)
	}
	request("alice", "POST", devicesAPI+"/register", `{"deviceId":"bob-tablet","label":"Alice's device"}`, "", "", 200)
	request("owner", "DELETE", "/admin/api/users/"+alice.ID, "", "", "", 204)
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM user_devices WHERE user_id=?", alice.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted user's device count = %d, %v", count, err)
	}
	if got := account("bob", tablet.DeviceID, ""); got == nil {
		t.Fatal("deleting Alice removed Bob's matching device ID")
	}
	deletion := request("bob", "DELETE", devicesAPI+"/"+tablet.DeviceID, "", "", tablet.DeviceID, 204)
	cleared := deletion.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != deviceCookieName || cleared[0].MaxAge >= 0 {
		t.Fatalf("device cookie was not cleared: %+v", cleared)
	}
	if got := account("bob", tablet.DeviceID, ""); got != nil {
		t.Fatalf("deleted device = %+v", got)
	}
}

func TestEinkRoutesAndAccess(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "visible", "Visible", true)
	f.library(t, "hidden", "Hidden", false)
	f.book(t, "visible", "visible-series", "visible-book", false)
	f.book(t, "hidden", "hidden-series", "hidden-book", false)
	f.user(t, "reader", false, "visible")
	f.user(t, "empty", false)

	// Unauthenticated requests to /eink redirect to standard login.
	path := "/eink/libraries/visible?search=title"
	for _, target := range []string{path, "/eink", "/eink/assets/eink.js"} {
		resp := f.request(t, "", "GET", target, "", 307)
		login := resp.Header().Get("Location")
		parsed, err := url.Parse(login)
		if err != nil || parsed.Path != "/login" || parsed.Query().Get("redirect") != target {
			t.Fatalf("unexpected redirect for %s: %q", target, login)
		}
	}

	// /login?redirect=/eink serves standard SPA (retired legacy eink-login assets return 404).
	login := f.request(t, "", "GET", "/login?redirect="+url.QueryEscape(path), "", 200)
	if !strings.Contains(login.Body.String(), `id="app"`) || strings.Contains(login.Body.String(), "/ui/eink-login") {
		t.Fatal("login?redirect=/eink should serve standard SPA without retired eink-login assets")
	}
	f.request(t, "", "GET", "/ui/eink-login.js", "", 404)
	f.request(t, "", "GET", "/ui/eink-login.css", "", 404)

	// Authenticated /eink and /eink/* return the zero-JS static monochrome retirement guide,
	// while /eink/assets/* return 404.
	for _, target := range []string{"/eink", "/eink/", "/eink/libraries", "/eink/libraries/visible", "/eink/collections", "/eink/readlists", "/eink/history", "/eink/series/visible-series"} {
		result := f.request(t, "reader", "GET", target, "", 200)
		body := result.Body.String()
		if strings.Contains(strings.ToLower(body), "<script") {
			t.Fatalf("retired /eink guide at %s must not contain <script", target)
		}
		if !strings.Contains(body, `href="/?standard=1"`) {
			t.Fatalf("retired /eink guide at %s missing return link", target)
		}
	}
	f.request(t, "reader", "GET", "/eink/assets/eink.css", "", 404)
	f.request(t, "reader", "GET", "/eink/assets/eink.js", "", 404)
	f.request(t, "reader", "GET", "/eink/assets/other.js", "", 404)

	// Registered E-Ink devices are no longer hijacked away from `/` to retired `/eink`.
	f.request(t, "reader", "POST", devicesAPI+"/register", `{"deviceId":"reader-device","isEink":true}`, 200)
	for _, sample := range []struct {
		user, path string
	}{
		{"reader", "/"},
		{"reader", "/?standard=1"},
		{"empty", "/"},
	} {
		req := httptest.NewRequest("GET", sample.path, nil)
		req.SetBasicAuth(sample.user, v33TestPassword)
		req.AddCookie(&http.Cookie{Name: deviceCookieName, Value: "reader-device"})
		res := f.serve(t, req, 200)
		if !strings.Contains(res.Body.String(), `id="app"`) || strings.Contains(res.Body.String(), `data-mode="redirect"`) {
			t.Fatalf("GET %s as %s did not serve standard SPA directly", sample.path, sample.user)
		}
	}
}
