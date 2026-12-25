package httpserver

// INVARIANT(§5.4, §5.14)

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"maps"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	_ "golang.org/x/image/bmp"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

type koboDeviceContextKey struct{}

const koboDefaultGenreUUID = "00000000-0000-0000-0000-000000000001"

// koboNativeResources mirrors the full official Kobo /v1/initialization
// Resources template (as used in Komga's KoboController.kt nativeKoboResources)
// so real Kobo devices never clear Kobo eReader.conf keys on initialization.
//
//nolint:gosec // G101: official Kobo public initialization endpoint URL template, not credentials
var koboNativeResources = map[string]string{
	"account_page":                      "https://secure.kobobooks.com/profile",
	"account_page_rakuten":              "https://my.rakuten.co.jp/",
	"add_device":                        "https://storeapi.kobo.com/v1/user/add-device",
	"add_entitlement":                   "https://storeapi.kobo.com/v1/library/{RevisionIds}",
	"affiliaterequest":                  "https://storeapi.kobo.com/v1/affiliate",
	"audiobook":                         "https://storeapi.kobo.com/v1/products/audiobooks/{ProductId}",
	"audiobook_detail_page":             "https://www.kobo.com/{region}/{language}/audiobook/{slug}",
	"audiobook_get_credits":             "https://www.kobo.com/{region}/{language}/audiobooks/plans",
	"audiobook_landing_page":            "https://www.kobo.com/{region}/{language}/audiobooks",
	"audiobook_preview":                 "https://storeapi.kobo.com/v1/products/audiobooks/{Id}/preview",
	"audiobook_purchase_withcredit":     "https://storeapi.kobo.com/v1/store/audiobook/{Id}",
	"audiobook_subscription_management": "https://www.kobo.com/{region}/{language}/account/subscriptions",
	"audiobook_subscription_orange_deal_inclusion_url": "https://authorize.kobo.com/inclusion",
	"audiobook_subscription_purchase":                  "https://www.kobo.com/{region}/{language}/checkoutoption/21C6D938-934B-4A91-B979-E14D70B2F280",
	"audiobook_subscription_tiers":                     "https://www.kobo.com/{region}/{language}/checkoutoption/21C6D938-934B-4A91-B979-E14D70B2F280",
	"authorproduct_recommendations":                    "https://storeapi.kobo.com/v1/products/books/recommendations",
	"autocomplete":                                     "https://storeapi.kobo.com/v1/products/autocomplete",
	"book":                                             "https://storeapi.kobo.com/v1/products/books/{ProductId}",
	"book_detail_page":                                 "https://www.kobo.com/{region}/{language}/ebook/{slug}",
	"book_detail_page_rakuten":                         "http://books.rakuten.co.jp/rk/{crossrevisionid}",
	"book_download":                                    "https://storeapi.kobo.com/v1/books/{RevisionId}/download",
	"book_landing_page":                                "https://www.kobo.com/ebooks",
	"book_subscription":                                "https://storeapi.kobo.com/v1/products/books/subscriptions",
	"browse_history":                                   "https://storeapi.kobo.com/v1/user/browsehistory",
	"categories":                                       "https://storeapi.kobo.com/v1/categories",
	"categories_page":                                  "https://www.kobo.com/ebooks/categories",
	"category":                                         "https://storeapi.kobo.com/v1/categories/{CategoryId}",
	"category_featured_lists":                          "https://storeapi.kobo.com/v1/categories/{CategoryId}/featured",
	"category_products":                                "https://storeapi.kobo.com/v1/categories/{CategoryId}/products",
	"checkout_borrowed_book":                           "https://storeapi.kobo.com/v1/library/borrow",
	"client_authd_referral":                            "https://authorize.kobo.com/api/AuthenticatedReferral/client/v1/getLink",
	"configuration_data":                               "https://storeapi.kobo.com/v1/configuration",
	"content_access_book":                              "https://storeapi.kobo.com/v1/products/books/{ProductId}/access",
	"customer_care_live_chat":                          "https://v2.zopim.com/widget/livechat.html?key=Y6gwUmnu4corACNVPttZ8QdbEZGuxUX4",
	"daily_deal":                                       "https://storeapi.kobo.com/v1/products/dailydeal",
	"deals":                                            "https://storeapi.kobo.com/v1/deals",
	"delete_entitlement":                               "https://storeapi.kobo.com/v1/library/{RevisionId}",
	"delete_tag":                                       "https://storeapi.kobo.com/v1/library/tags/{TagId}",
	"delete_tag_items":                                 "https://storeapi.kobo.com/v1/library/tags/{TagId}/items/delete",
	"device_auth":                                      "https://storeapi.kobo.com/v1/auth/device",
	"device_refresh":                                   "https://storeapi.kobo.com/v1/auth/refresh",
	"dictionary_host":                                  "https://ereaderfiles.kobo.com",
	"discovery_host":                                   "https://discovery.kobobooks.com",
	"display_accessibility_enabled":                    "False",
	"ereaderdevices":                                   "https://storeapi.kobo.com/v2/products/EReaderDeviceFeeds",
	"eula_page":                                        "https://www.kobo.com/termsofuse?style=onestore",
	"exchange_auth":                                    "https://storeapi.kobo.com/v1/auth/exchange",
	"external_book":                                    "https://storeapi.kobo.com/v1/products/books/external/{Ids}",
	"facebook_sso_page":                                "https://authorize.kobo.com/signin/provider/Facebook/login?returnUrl=http://kobo.com/",
	"featured_list":                                    "https://storeapi.kobo.com/v1/products/featured/{FeaturedListId}",
	"featured_lists":                                   "https://storeapi.kobo.com/v1/products/featured",
	"free_books_page":                                  "https://www.kobo.com/{region}/{language}/p/free-ebooks",
	"fte_feedback":                                     "https://storeapi.kobo.com/v1/products/ftefeedback",
	"funnel_metrics":                                   "https://storeapi.kobo.com/v1/funnelmetrics",
	"get_download_keys":                                "https://storeapi.kobo.com/v1/library/downloadkeys",
	"get_download_link":                                "https://storeapi.kobo.com/v1/library/downloadlink",
	"get_tests_request":                                "https://storeapi.kobo.com/v1/analytics/gettests",
	"giftcard_epd_redeem_url":                          "https://www.kobo.com/{storefront}/{language}/redeem-ereader",
	"giftcard_redeem_url":                              "https://www.kobo.com/{storefront}/{language}/redeem",
	"gpb_flow_enabled":                                 "False",
	"help_page":                                        "http://www.kobo.com/help",
	"image_host":                                       "https://cdn.kobo.com/book-images",
	"image_url_quality_template":                       "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg",
	"image_url_template":                               "https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/{IsGreyscale}/image.jpg",
	"instapaper_enabled":                               "False",
	"instapaper_env_url":                               "https://www.instapaper.com/api/kobo",
	"instapaper_link_account_start":                    "https://authorize.kobo.com/{region}/{language}/linkinstapaper",
	"instapaper_link_account_status":                   "https://authorize.kobo.com/api/internal/instapaper/status",
	"kobo_audiobooks_credit_redemption":                "False",
	"kobo_audiobooks_enabled":                          "False",
	"kobo_audiobooks_orange_deal_enabled":              "False",
	"kobo_audiobooks_subscriptions_enabled":            "False",
	"kobo_display_price":                               "True",
	"kobo_dropbox_link_account_enabled":                "False",
	"kobo_googledrive_link_account_enabled":            "False",
	"kobo_nativeborrow_enabled":                        "True",
	"kobo_onestorelibrary_enabled":                     "False",
	"kobo_privacyCentre_url":                           "https://www.kobo.com/privacy",
	"kobo_redeem_enabled":                              "True",
	"kobo_shelfie_enabled":                             "False",
	"kobo_subscriptions_enabled":                       "True",
	"kobo_superpoints_enabled":                         "True",
	"kobo_wishlist_enabled":                            "True",
	"library_book":                                     "https://storeapi.kobo.com/v1/user/library/books/{LibraryItemId}",
	"library_items":                                    "https://storeapi.kobo.com/v1/user/library",
	"library_metadata":                                 "https://storeapi.kobo.com/v1/library/{Ids}/metadata",
	"library_prices":                                   "https://storeapi.kobo.com/v1/user/library/previews/prices",
	"library_search":                                   "https://storeapi.kobo.com/v1/library/search",
	"library_stack":                                    "https://storeapi.kobo.com/v1/user/library/stacks/{LibraryItemId}",
	"library_sync":                                     "https://storeapi.kobo.com/v1/library/sync",
	"love_dashboard_page":                              "https://www.kobo.com/{region}/{language}/kobosuperpoints",
	"love_points_redemption_page":                      "https://www.kobo.com/{region}/{language}/KoboSuperPointsRedemption?productId={ProductId}",
	"magazine_landing_page":                            "https://www.kobo.com/emagazines",
	"more_sign_in_options":                             "https://authorize.kobo.com/signin?returnUrl=http://kobo.com/#allProviders",
	"notebooks":                                        "https://storeapi.kobo.com/api/internal/notebooks",
	"notifications_registration_issue":                 "https://storeapi.kobo.com/v1/notifications/registration",
	"oauth_host":                                       "https://oauth.kobo.com",
	"overdrive_account":                                "https://auth.overdrive.com/account",
	"overdrive_library":                                "https://{libraryKey}.auth.overdrive.com/library",
	"overdrive_library_finder_host":                    "https://libraryfinder.api.overdrive.com",
	"overdrive_thunder_host":                           "https://thunder.api.overdrive.com",
	"password_retrieval_page":                          "https://www.kobo.com/passwordretrieval.html",
	"personalizedrecommendations":                      "https://storeapi.kobo.com/v2/users/personalizedrecommendations",
	"pocket_link_account_start":                        "https://authorize.kobo.com/{region}/{language}/linkpocket",
	"post_analytics_event":                             "https://storeapi.kobo.com/v1/analytics/event",
	"ppx_purchasing_url":                               "https://purchasing.kobo.com",
	"privacy_page":                                     "https://www.kobo.com/privacypolicy?style=onestore",
	"product_nextread":                                 "https://storeapi.kobo.com/v1/products/{ProductIds}/nextread",
	"product_prices":                                   "https://storeapi.kobo.com/v1/products/{ProductIds}/prices",
	"product_recommendations":                          "https://storeapi.kobo.com/v1/products/{ProductId}/recommendations",
	"product_reviews":                                  "https://storeapi.kobo.com/v1/products/{ProductIds}/reviews",
	"products":                                         "https://storeapi.kobo.com/v1/products",
	"productsv2":                                       "https://storeapi.kobo.com/v2/products",
	"provider_external_sign_in_page":                   "https://authorize.kobo.com/ExternalSignIn/{providerName}?returnUrl=http://kobo.com/",
	"purchase_buy":                                     "https://www.kobo.com/checkoutoption/",
	"purchase_buy_templated":                           "https://www.kobo.com/{region}/{language}/checkoutoption/{ProductId}",
	"quickbuy_checkout":                                "https://storeapi.kobo.com/v1/store/quickbuy/{PurchaseId}/checkout",
	"quickbuy_create":                                  "https://storeapi.kobo.com/v1/store/quickbuy/purchase",
	"rakuten_token_exchange":                           "https://storeapi.kobo.com/v1/auth/rakuten_token_exchange",
	"rating":                                           "https://storeapi.kobo.com/v1/products/{ProductId}/rating/{Rating}",
	"reading_services_host":                            "https://readingservices.kobo.com",
	"reading_state":                                    "https://storeapi.kobo.com/v1/library/{Ids}/state",
	"redeem_interstitial_page":                         "https://www.kobo.com",
	"registration_page":                                "https://authorize.kobo.com/signup?returnUrl=http://kobo.com/",
	"related_items":                                    "https://storeapi.kobo.com/v1/products/{Id}/related",
	"remaining_book_series":                            "https://storeapi.kobo.com/v1/products/books/series/{SeriesId}",
	"rename_tag":                                       "https://storeapi.kobo.com/v1/library/tags/{TagId}",
	"review":                                           "https://storeapi.kobo.com/v1/products/reviews/{ReviewId}",
	"review_sentiment":                                 "https://storeapi.kobo.com/v1/products/reviews/{ReviewId}/sentiment/{Sentiment}",
	"shelfie_recommendations":                          "https://storeapi.kobo.com/v1/user/recommendations",
	"sign_in_page":                                     "https://auth.kobobooks.com/ActivateOnWeb",
	"social_authorization_host":                        "https://social.kobobooks.com:8443",
	"social_host":                                      "https://social.kobobooks.com",
	"store_home":                                       "www.kobo.com/{region}/{language}",
	"store_host":                                       "www.kobo.com",
	"store_newreleases":                                "https://www.kobo.com/{region}/{language}/List/new-releases/961XUjtsU0qxkFItWOutGA",
	"store_search":                                     "https://www.kobo.com/{region}/{language}/Search?Query={query}",
	"store_top50":                                      "https://www.kobo.com/{region}/{language}/ebooks/Top",
	"subs_landing_page":                                "https://www.kobo.com/{region}/{language}/plus",
	"subs_management_page":                             "https://www.kobo.com/{region}/{language}/account/subscriptions",
	"subs_plans_page":                                  "https://www.kobo.com/{region}/{language}/plus/plans",
	"subs_purchase_buy_templated":                      "https://www.kobo.com/{region}/{language}/Checkoutoption/{ProductId}",
	"subscription_publisher_price_page":                "https://www.kobo.com/{region}/{language}/subscriptionpublisherprice",
	"tag_items":                                        "https://storeapi.kobo.com/v1/library/tags/{TagId}/Items",
	"tags":                                             "https://storeapi.kobo.com/v1/library/tags",
	"taste_profile":                                    "https://storeapi.kobo.com/v1/products/tasteprofile",
	"terms_of_sale_page":                               "https://authorize.kobo.com/{region}/{language}/terms/termsofsale",
	"update_accessibility_to_preview":                  "https://storeapi.kobo.com/v1/library/{EntitlementIds}/preview",
	"use_one_store":                                    "True",
	"user_loyalty_benefits":                            "https://storeapi.kobo.com/v1/user/loyalty/benefits",
	"user_platform":                                    "https://storeapi.kobo.com/v1/user/platform",
	"user_profile":                                     "https://storeapi.kobo.com/v1/user/profile",
	"user_ratings":                                     "https://storeapi.kobo.com/v1/user/ratings",
	"user_recommendations":                             "https://storeapi.kobo.com/v1/user/recommendations",
	"user_reviews":                                     "https://storeapi.kobo.com/v1/user/reviews",
	"user_wishlist":                                    "https://storeapi.kobo.com/v1/user/wishlist",
	"userguide_host":                                   "https://ereaderfiles.kobo.com",
	"wishlist_page":                                    "https://www.kobo.com/{region}/{language}/account/wishlist",
}

var koboOfficialAuxOrigins = []string{
	"https://storeapi.kobo.com",
	"https://readingservices.kobo.com",
	"https://oauth.kobo.com",
	"https://authorize.kobo.com",
	"https://discovery.kobobooks.com",
	"https://purchasing.kobo.com",
	"https://social.kobobooks.com:8443",
	"https://social.kobobooks.com",
	"https://auth.kobobooks.com",
	"https://secure.kobobooks.com",
	"https://ereaderfiles.kobo.com",
}

var (
	koboPlaceholderOnce sync.Once
	koboPlaceholderJPEG []byte
)

func getKoboPlaceholderJPEG(srcPNG []byte) []byte {
	koboPlaceholderOnce.Do(func() {
		if len(srcPNG) > 0 {
			if img, _, err := image.Decode(bytes.NewReader(srcPNG)); err == nil {
				var buf bytes.Buffer
				if jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}) == nil {
					koboPlaceholderJPEG = buf.Bytes()
					return
				}
			}
		}
		img := image.NewRGBA(image.Rect(0, 0, 240, 340))
		for y := 0; y < 340; y++ {
			for x := 0; x < 240; x++ {
				shade := uint8(34)
				if x < 12 || x >= 228 || y < 12 || y >= 328 {
					shade = 48
				}
				img.Set(x, y, color.RGBA{shade, shade, shade, 255})
			}
		}
		var buf bytes.Buffer
		_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
		koboPlaceholderJPEG = buf.Bytes()
	})
	return koboPlaceholderJPEG
}

func koboTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC().Truncate(time.Second)
}

func koboTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Server) koboAuthenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		token := chi.URLParam(r, "token")
		if token == "" || len(token) > 128 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ctx := r.Context()
		d, err := s.store.KoboDeviceByTokenHash(ctx, koboTokenHash(token))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				w.WriteHeader(http.StatusUnauthorized)
			} else {
				s.writeDBError(w, r, err)
			}
			return
		}
		u, err := s.store.UserByID(ctx, d.UserID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !u.Enabled) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		ctx = database.WithUserScope(ctx, u.Scope())
		hint := strings.TrimSpace(r.Header.Get("x-kobo-devicemodel"))
		if hint != "" && len(hint) <= 128 && utf8.ValidString(hint) {
			select {
			case s.koboHints <- struct{}{}:
				go func() {
					defer func() { <-s.koboHints }()
					hintCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
					defer cancel()
					_ = s.store.RecordKoboDetectedModel(hintCtx, d.ID, hint)
				}()
			default:
				// Keep hints advisory under concurrent device traffic.
			}
		}
		if s.kobo == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, koboDeviceContextKey{}, d)))
	})
}

func koboDevice(r *http.Request) database.KoboDevice {
	return r.Context().Value(koboDeviceContextKey{}).(database.KoboDevice)
}

func (s *Server) koboRoutes(r chi.Router) {
	r.Use(s.koboAuthenticate)
	r.Get("/v1/initialization", s.koboInitialization)
	r.Get("/v1/library/sync", s.koboSync)
	r.Delete("/v1/library/{itemID}", s.koboDeleteEntitlement)
	r.Get("/v1/library/{itemID}/metadata", s.koboMetadata)
	r.Get("/v1/library/{itemID}/state", s.koboGetState)
	r.Put("/v1/library/{itemID}/state", s.koboPutState)
	r.Patch("/v1/library/{itemID}/state", s.koboPutState)
	r.Get("/v1/books/{itemID}/download", s.koboDownload)
	r.Head("/v1/books/{itemID}/download", s.koboDownload)
	r.Get("/v1/books/{itemID}/thumbnail", s.koboThumbnail)
	r.Get("/v1/books/{itemID}/thumbnail/{width}/{height}/*", s.koboThumbnail)
	r.Get("/v1/books/{itemID}/thumbnail/{width}/{height}", s.koboThumbnail)
	r.Post("/v1/auth/device", s.koboOfflineAuth)
	r.Post("/v1/auth/refresh", s.koboOfflineAuth)
	r.Get("/v1/user/profile", s.koboOfflineProfile)
	r.Get("/v1/user/loyalty/benefits", s.koboOfflineEmptyList)
	r.Get("/v1/deals", s.koboOfflineEmptyList)
	r.Get("/v1/library/tags", s.koboOfflineEmptyList)
	r.Get("/v1/user/wishlist", s.koboOfflineEmptyList)
	r.Get("/v1/user/recommendations", s.koboOfflineEmptyList)
	r.Get("/v1/analytics/gettests", s.koboOfflineTests)
	r.Post("/v1/analytics/gettests", s.koboOfflineTests)
	r.Post("/v1/analytics/event", s.koboOfflineEvent)
	// Static font/userguide/dictionary hosts must return 404 rather than 200 {}.
	r.HandleFunc("/ereader", s.koboNotFound)
	r.HandleFunc("/ereader/*", s.koboNotFound)
	r.HandleFunc("/userguide", s.koboNotFound)
	r.HandleFunc("/userguide/*", s.koboNotFound)
	r.HandleFunc("/dictionaries", s.koboNotFound)
	r.HandleFunc("/dictionaries/*", s.koboNotFound)
	// Kobo Reading Services stateless compatibility stubs (when firmware keeps /kobo/{token}).
	r.HandleFunc("/api/v3/content/checkforchanges", s.koboReadingServicesCheckForChanges)
	r.HandleFunc("/api/v3/content/{contentID}/annotations", s.koboReadingServicesAnnotations)
	r.HandleFunc("/api/v3/content/{contentID}/annotations/{annotationID}/attachments", s.koboReadingServicesAttachments)
	r.HandleFunc("/api/v3/content/{contentID}/annotations/{annotationID}/attachments/*", s.koboReadingServicesAttachments)
	r.HandleFunc("/api/v1/ReadingSessions", s.koboReadingServicesSessions)
	r.HandleFunc("/api/UserStorage/Metadata", s.koboReadingServicesUserStorage)
	r.HandleFunc("/api/UserStorage/Metadata/*", s.koboReadingServicesUserStorage)
	// OIDC offline stubs under /kobo/{token}.
	r.Get("/.well-known/openid-configuration", s.koboOfflineOpenIDConfig)
	r.Get("/oauth/authorize", s.koboOfflineOAuthAuthorize)
	r.Get("/oauth/token", s.koboOfflineOAuthToken)
	r.Post("/oauth/token", s.koboOfflineOAuthToken)
	r.Get("/oauth/userinfo", s.koboOfflineOAuthUserInfo)
	r.HandleFunc("/*", s.koboFallbackOK)
	fallback := s.koboAuthenticate(http.HandlerFunc(s.koboFallbackOK))
	r.NotFound(fallback.ServeHTTP)
	r.MethodNotAllowed(fallback.ServeHTTP)
}

func parseKoboURL(value string) (*url.URL, bool) {
	u, err := url.Parse(value)
	return u, err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && !u.ForceQuery && u.RawQuery == "" && u.Fragment == "" &&
		!strings.ContainsAny(value, " \t\r\n\\#")
}

func hasKoboProxyForwardHeaders(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.TrimSpace(r.Header.Get("Forwarded")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-Host")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-Port")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Real-IP")) != ""
}

func splitKoboHostWithoutPort(rawHost string) (hostname string, hasPort bool) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		return "", false
	}
	if _, port, err := net.SplitHostPort(rawHost); err == nil && port != "" {
		return "", true
	}
	if strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]") {
		return rawHost[1 : len(rawHost)-1], false
	}
	return rawHost, false
}

func koboLocalAddrIPAndPort(r *http.Request) (net.IP, string) {
	if r == nil {
		return nil, ""
	}
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || addr == nil {
		return nil, ""
	}
	if tcpAddr, ok := addr.(*net.TCPAddr); ok {
		if tcpAddr.Port <= 0 {
			return tcpAddr.IP, ""
		}
		return tcpAddr.IP, strconv.Itoa(tcpAddr.Port)
	}
	h, p, err := net.SplitHostPort(addr.String())
	if err != nil || p == "" || p == "0" {
		return nil, ""
	}
	return net.ParseIP(h), p
}

func isKoboLocalOrPrivateHost(hostname string, localIP net.IP) bool {
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	return localIP != nil && !localIP.IsUnspecified() && ip.Equal(localIP)
}

func (s *Server) koboBaseURL(r *http.Request) string {
	if value, _ := s.store.GetSetting(r.Context(), "kobo_base_url"); value != "" {
		return strings.TrimRight(value, "/")
	}
	proto := "http"
	if s.isHTTPSRequest(r) {
		proto = "https"
	}
	host := strings.TrimSpace(r.Host)
	if !hasKoboProxyForwardHeaders(r) {
		if hostname, hasPort := splitKoboHostWithoutPort(host); !hasPort && hostname != "" {
			localIP, port := koboLocalAddrIPAndPort(r)
			if port != "" && port != "0" && !(proto == "http" && port == "80") && !(proto == "https" && port == "443") {
				if isKoboLocalOrPrivateHost(hostname, localIP) {
					host = net.JoinHostPort(hostname, port)
				}
			}
		}
	}
	return (&url.URL{Scheme: proto, Host: host}).String()
}

func (s *Server) koboEndpoint(r *http.Request) string {
	return s.koboBaseURL(r) + "/kobo/" + url.PathEscape(chi.URLParam(r, "token"))
}

func koboOriginURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	}
	return raw
}

func rewriteKoboAuxURL(raw, auxBase string) string {
	for _, origin := range koboOfficialAuxOrigins {
		if strings.HasPrefix(raw, origin) {
			rest := raw[len(origin):]
			if rest == "" || rest[0] == '/' || rest[0] == '?' {
				return auxBase + rest
			}
		}
	}
	return raw
}

func (s *Server) koboInitialization(w http.ResponseWriter, r *http.Request) {
	base := s.koboEndpoint(r)
	w.Header().Set("x-kobo-apitoken", "e30=")

	resources := make(map[string]string, len(koboNativeResources))
	maps.Copy(resources, koboNativeResources)

	if s.store.BoolSetting(r.Context(), "kobo_offline_compat_enabled", true) {
		auxBase := base
		if compatRaw, _ := s.store.GetSetting(r.Context(), "kobo_compat_host"); compatRaw != "" {
			compatHost := strings.TrimRight(strings.TrimSpace(compatRaw), "/")
			if _, ok := parseKoboURL(compatHost); ok {
				auxBase = compatHost
			}
		}
		for key, val := range resources {
			resources[key] = rewriteKoboAuxURL(val, auxBase)
		}
		if auxBase == base {
			resources["reading_services_host"] = koboOriginURL(base)
		}
	}

	image := base + "/v1/books/{ImageId}/thumbnail"
	resources["image_host"] = koboOriginURL(base)
	resources["image_url_template"] = image + "/{Width}/{Height}/{IsGreyscale}/image.jpg"
	resources["image_url_quality_template"] = image + "/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg"
	resources["library_sync"] = base + "/v1/library/sync"
	resources["delete_entitlement"] = base + "/v1/library/{RevisionId}"
	resources["library_metadata"] = base + "/v1/library/{Ids}/metadata"
	resources["reading_state"] = base + "/v1/library/{Ids}/state"
	resources["book_download"] = base + "/v1/books/{RevisionId}/download"
	resources["user_wishlist"] = base + "/v1/user/wishlist"
	resources["user_recommendations"] = base + "/v1/user/recommendations"
	resources["shelfie_recommendations"] = base + "/v1/user/recommendations"

	writeJSON(w, 200, map[string]any{"Resources": resources})
}

type koboItem struct {
	book   database.Book
	upload kobo.UploadedBook
}

func (i koboItem) itemType() string {
	if i.upload.ID != "" {
		return "upload"
	}
	return "comic"
}

func (i koboItem) rawID() string {
	if i.upload.ID != "" {
		return i.upload.ID
	}
	return i.book.ID
}

func (i koboItem) legacyID() string {
	return i.itemType() + ":" + i.rawID()
}

func (i koboItem) aliasID() string {
	return database.KoboAliasID(i.itemType(), i.rawID())
}

func (i koboItem) modified() time.Time {
	if i.upload.ID != "" {
		// Reading progress does not change the uploaded publication.
		return koboTime(time.Unix(i.upload.CreatedAt, 0))
	}
	return koboTime(i.book.UpdatedAt)
}

func (s *Server) koboItemMetadata(i koboItem, base string, device database.KoboDevice, seriesMeta database.KoboSeriesMeta) map[string]any {
	var cachedSize int64
	if i.upload.ID == "" && i.book.ID != "" && !archive.IsEPUB(i.book.Name) && s.kobo != nil && s.kobo.Cache != nil {
		if sz, ok := s.kobo.Cache.Stat(kobo.ComicCacheKey(i.book, device)); ok && sz > 0 {
			cachedSize = sz
		}
	}
	return i.metadata(base, cachedSize, seriesMeta)
}

func (i koboItem) metadata(base string, cachedSize int64, seriesMeta database.KoboSeriesMeta) map[string]any {
	title := database.StripArchiveExt(i.book.Name)
	var authors []string
	var description, language string
	size, format := i.book.Size, "KEPUB"
	if u := i.upload; u.ID != "" {
		title, description, language, size = u.Title, u.Summary, u.Language, u.DownloadSize()
		if u.Authors != "" {
			authors = strings.Split(u.Authors, ", ")
		}
		if !u.IsKepub && u.KepubPath == "" {
			format = "EPUB3"
		}
	} else {
		format = kobo.ComicDownloadFormat(i.book)
		if !archive.IsEPUB(i.book.Name) && cachedSize > 0 {
			size = cachedSize
		}
		if len(seriesMeta.Authors) > 0 {
			seen := make(map[string]struct{}, len(seriesMeta.Authors))
			authors = make([]string, 0, len(seriesMeta.Authors))
			for _, author := range seriesMeta.Authors {
				name := strings.TrimSpace(author)
				if name == "" {
					continue
				}
				if _, dup := seen[name]; dup {
					continue
				}
				seen[name] = struct{}{}
				authors = append(authors, name)
			}
		}
		description = strings.TrimSpace(seriesMeta.Summary)
		language = strings.TrimSpace(seriesMeta.Language)
	}
	if authors == nil {
		authors = []string{}
	}
	roles := make([]map[string]string, 0, len(authors))
	for _, author := range authors {
		roles = append(roles, map[string]string{"Name": author})
	}
	if language == "" {
		language = "en"
	}
	id := i.aliasID()
	meta := map[string]any{
		"RevisionId":              id,
		"EntitlementId":           id,
		"CrossRevisionId":         id,
		"Title":                   title,
		"WorkId":                  id,
		"Contributors":            authors,
		"ContributorRoles":        roles,
		"Description":             description,
		"Language":                language,
		"CoverImageId":            id,
		"CoverImageUrl":           base + "/v1/books/" + url.PathEscape(id) + "/thumbnail",
		"Categories":              []string{koboDefaultGenreUUID},
		"Genre":                   koboDefaultGenreUUID,
		"CurrentDisplayPrice":     map[string]any{"CurrencyCode": "USD", "TotalAmount": 0},
		"CurrentLoveDisplayPrice": map[string]any{"TotalAmount": 0},
		"ExternalIds":             []any{},
		"IsPreOrder":              false,
		"IsEligibleForKoboLove":   false,
		"PhoneticPronunciations":  map[string]any{},
		"DownloadUrls": []any{map[string]any{
			"Url":      base + "/v1/books/" + url.PathEscape(id) + "/download",
			"Format":   format,
			"Size":     size,
			"DrmType":  "None",
			"Platform": "Generic",
		}},
		"IsSocialEnabled":   false,
		"IsInternetArchive": false,
		"PublicationDate":   i.modified(),
	}
	if i.upload.ID == "" && i.book.ID != "" && i.book.SeriesID != "" {
		if seriesTitle := strings.TrimSpace(seriesMeta.Title); seriesTitle != "" {
			seriesObj := map[string]any{
				"Id":   database.KoboAliasID("series", i.book.SeriesID),
				"Name": seriesTitle,
			}
			if i.book.NumberSort > 0 && !math.IsInf(i.book.NumberSort, 0) {
				seriesObj["Number"] = strconv.FormatFloat(i.book.NumberSort, 'f', -1, 64)
				seriesObj["NumberFloat"] = i.book.NumberSort
			}
			meta["Series"] = seriesObj
		}
	}
	return meta
}

func (s *Server) lookupKoboUploadItem(ctx context.Context, deviceID, uploadID string) (koboItem, error) {
	u, err := s.store.KoboUploadByID(ctx, uploadID)
	if err == nil && (u.DeletedAt != 0 || (u.TargetDeviceID != "" && u.TargetDeviceID != deviceID)) {
		err = sql.ErrNoRows
	}
	return koboItem{upload: s.kobo.UploadedBook(u)}, err
}

func (s *Server) lookupKoboComicItem(ctx context.Context, bookID string) (koboItem, error) {
	b, err := s.store.BookByID(ctx, bookID)
	if scope, _ := database.UserScopeFromContext(ctx); err == nil && !scope.DisplaysLibrary(b.LibraryID) {
		err = sql.ErrNoRows
	}
	return koboItem{book: b}, err
}

func (s *Server) koboLookupToken(ctx context.Context, deviceID, id string) (koboItem, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return koboItem{}, sql.ErrNoRows
	}
	// Canonical 13-char TSID comics and uploads skip kobo_item_aliases; probe
	// comic primary key first, then upload primary key.
	if norm, ok := internalid.NormalizeIncomingTSID(id); ok {
		if item, err := s.lookupKoboComicItem(ctx, norm); err == nil {
			return item, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return koboItem{}, err
		}
		if item, err := s.lookupKoboUploadItem(ctx, deviceID, norm); err == nil {
			return item, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return koboItem{}, err
		}
		if norm == id {
			return koboItem{}, sql.ErrNoRows
		}
	}
	if itemType, itemID, found, err := s.store.LookupKoboItemAlias(ctx, id); err != nil {
		return koboItem{}, err
	} else if found {
		if itemType == "upload" {
			return s.lookupKoboUploadItem(ctx, deviceID, itemID)
		}
		return s.lookupKoboComicItem(ctx, itemID)
	}
	// Permanent backward compatibility for legacy wire IDs ("upload:<id>", "comic:<id>", bare "<bookID>").
	if uploadID, ok := strings.CutPrefix(id, "upload:"); ok {
		return s.lookupKoboUploadItem(ctx, deviceID, uploadID)
	}
	return s.lookupKoboComicItem(ctx, strings.TrimPrefix(id, "comic:"))
}

func (s *Server) koboLookup(r *http.Request) (koboItem, error) {
	id, err := url.PathUnescape(chi.URLParam(r, "itemID"))
	if err != nil || id == "" {
		return koboItem{}, sql.ErrNoRows
	}
	return s.koboLookupToken(r.Context(), koboDevice(r).ID, id)
}

const maxKoboDeleteBatchSize = 500

func splitKoboDeleteTokens(rawParam string) ([]string, bool) {
	tokens := make([]string, 0, 8)
	rem := rawParam
	for {
		seg, rest, hasComma := strings.Cut(rem, ",")
		if unescaped, err := url.PathUnescape(seg); err == nil {
			inner := unescaped
			for {
				tok, innerRest, innerHasComma := strings.Cut(inner, ",")
				if tok = strings.TrimSpace(tok); tok != "" {
					if len(tokens) >= maxKoboDeleteBatchSize {
						return nil, false
					}
					tokens = append(tokens, tok)
				}
				if !innerHasComma {
					break
				}
				inner = innerRest
			}
		}
		if !hasComma {
			break
		}
		rem = rest
	}
	return tokens, true
}

func (s *Server) koboResolveDeletableToken(ctx context.Context, deviceID, id string) (database.KoboDismissedItemRef, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return database.KoboDismissedItemRef{}, sql.ErrNoRows
	}
	// Canonical 13-char TSID comics and uploads skip kobo_item_aliases; resolve
	// comic (preserving §5.11 hidden/NSFW/union protections) then upload.
	if norm, ok := internalid.NormalizeIncomingTSID(id); ok {
		if targetBookID, err := s.store.ResolveKoboDeletableComic(ctx, deviceID, norm); err == nil {
			return database.KoboDismissedItemRef{ItemType: "comic", ItemID: targetBookID}, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return database.KoboDismissedItemRef{}, err
		}
		if item, err := s.lookupKoboUploadItem(ctx, deviceID, norm); err == nil {
			return database.KoboDismissedItemRef{ItemType: "upload", ItemID: item.rawID()}, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return database.KoboDismissedItemRef{}, err
		}
		if norm == id {
			return database.KoboDismissedItemRef{}, sql.ErrNoRows
		}
	}
	if itemType, itemID, found, err := s.store.LookupKoboItemAlias(ctx, id); err != nil {
		return database.KoboDismissedItemRef{}, err
	} else if found {
		if itemType == "upload" {
			item, err := s.lookupKoboUploadItem(ctx, deviceID, itemID)
			if err != nil {
				return database.KoboDismissedItemRef{}, err
			}
			return database.KoboDismissedItemRef{ItemType: "upload", ItemID: item.rawID()}, nil
		}
		targetBookID, err := s.store.ResolveKoboDeletableComic(ctx, deviceID, itemID)
		if err != nil {
			return database.KoboDismissedItemRef{}, err
		}
		return database.KoboDismissedItemRef{ItemType: "comic", ItemID: targetBookID}, nil
	}
	// Permanent backward compatibility for legacy wire IDs ("upload:<id>", "comic:<id>", bare "<bookID>").
	if uploadID, ok := strings.CutPrefix(id, "upload:"); ok {
		item, err := s.lookupKoboUploadItem(ctx, deviceID, uploadID)
		if err != nil {
			return database.KoboDismissedItemRef{}, err
		}
		return database.KoboDismissedItemRef{ItemType: "upload", ItemID: item.rawID()}, nil
	}
	targetBookID, err := s.store.ResolveKoboDeletableComic(ctx, deviceID, strings.TrimPrefix(id, "comic:"))
	if err != nil {
		return database.KoboDismissedItemRef{}, err
	}
	return database.KoboDismissedItemRef{ItemType: "comic", ItemID: targetBookID}, nil
}

func (s *Server) koboDeleteEntitlement(w http.ResponseWriter, r *http.Request) {
	rawParam := chi.URLParam(r, "itemID")
	if rawParam == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	tokens, ok := splitKoboDeleteTokens(rawParam)
	if !ok {
		writeError(w, http.StatusBadRequest, "TOO_MANY_ITEMS", "Too many items in delete request.")
		return
	}
	ctx := r.Context()
	device := koboDevice(r)
	refs := make([]database.KoboDismissedItemRef, 0, len(tokens))
	for _, tok := range tokens {
		ref, err := s.koboResolveDeletableToken(ctx, device.ID, tok)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		refs = append(refs, ref)
	}
	if len(refs) > 0 {
		dismissed, err := s.store.DismissKoboDeviceItems(ctx, device.ID, refs)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			s.writeDBError(w, r, err)
			return
		}
		if dismissed > 0 {
			s.triggerKoboAutoPreconvertForDevice(device.UserID, device.ID)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) koboMetadata(w http.ResponseWriter, r *http.Request) {
	i, err := s.koboLookup(r)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if err := s.store.EnsureKoboItemAliases(r.Context(), []database.KoboItemAlias{{
		AliasID:  i.aliasID(),
		ItemType: i.itemType(),
		ItemID:   i.rawID(),
	}}); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var seriesMeta database.KoboSeriesMeta
	if i.upload.ID == "" && i.book.ID != "" && i.book.SeriesID != "" {
		metas, err := s.store.KoboSeriesMetaByIDs(r.Context(), []string{i.book.SeriesID})
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		seriesMeta = metas[i.book.SeriesID]
	}
	writeJSON(w, 200, []any{s.koboItemMetadata(i, s.koboEndpoint(r), koboDevice(r), seriesMeta)})
}

func (s *Server) koboDownload(w http.ResponseWriter, r *http.Request) {
	i, err := s.koboLookup(r)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if u := i.upload; u.ID != "" {
		name := u.Filename
		if (u.IsKepub || u.KepubPath != "") && !strings.HasSuffix(strings.ToLower(name), ".kepub.epub") {
			name = strings.TrimSuffix(name, filepath.Ext(name)) + ".kepub.epub"
		}
		s.serveKoboUpload(w, r, u.UserID, u.DownloadPath(), name, "application/epub+zip")
		return
	}
	book := i.book
	if archive.IsEPUB(book.Name) {
		reader, _, modTime, closer, err := s.archive.OpenBookStream(database.WithOptionalCacheWrites(r.Context(), s.logger), book)
		if err != nil {
			if writeThumbnailCanceled(w, r, err) {
				return
			}
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist) || errors.Is(err, archive.ErrVirtualRemoteBook) {
				http.NotFound(w, r)
			} else {
				writeError(w, http.StatusServiceUnavailable, "KOBO_DOWNLOAD_FAILED", "EPUB file stream is unavailable.")
			}
			return
		}
		defer closer.Close()
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/epub+zip")
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(book.Name))
		http.ServeContent(w, r, book.Name, modTime, reader)
		return
	}
	downloadName := database.StripArchiveExt(book.Name) + ".kepub.epub"
	if r.Method == http.MethodHead {
		if s.kobo != nil && s.kobo.Cache != nil {
			if file, ok := s.kobo.Cache.Get(kobo.ComicCacheKey(book, koboDevice(r))); ok {
				serveKoboFile(w, r, file, downloadName, "application/epub+zip")
				return
			}
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/epub+zip")
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(downloadName))
		w.WriteHeader(http.StatusOK)
		return
	}
	file, err := s.kobo.EnsureComic(database.WithOptionalCacheWrites(r.Context(), s.logger), koboDevice(r).ID, book.ID)
	if err != nil {
		if writeThumbnailCanceled(w, r, err) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, archive.ErrVirtualRemoteBook) {
			http.NotFound(w, r)
		} else {
			writeError(w, http.StatusServiceUnavailable, "KOBO_CONVERSION_FAILED", "Comic conversion is unavailable.")
		}
		return
	}
	serveKoboFile(w, r, file, downloadName, "application/epub+zip")
}

func serveKoboFile(w http.ResponseWriter, r *http.Request, path, name, mediaType string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	serveKoboContent(w, r, f, name, mediaType)
}

func (s *Server) serveKoboUpload(w http.ResponseWriter, r *http.Request, userID, stored, name, mediaType string) {
	if s.kobo == nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.kobo.OpenUpload(userID, stored)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	serveKoboContent(w, r, f, name, mediaType)
}

func serveKoboContent(w http.ResponseWriter, r *http.Request, f *os.File, name, mediaType string) {
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if mediaType != "" {
		w.Header().Set("Content-Type", mediaType)
	}
	if name != "" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
}

func (s *Server) writeKoboPlaceholderJPEG(w http.ResponseWriter) {
	data := getKoboPlaceholderJPEG(s.placeholder)
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (s *Server) writeKoboJPEG(w http.ResponseWriter, r *http.Request, raw []byte) {
	if writeThumbnailCanceled(w, r, nil) {
		return
	}
	if len(raw) == 0 {
		s.writeKoboPlaceholderJPEG(w)
		return
	}
	detected := http.DetectContentType(raw)
	if strings.EqualFold(detected, "image/jpeg") {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		_, _ = w.Write(raw)
		return
	}
	converted, outType := convertImageToJPEG(r.Context(), raw, detected)
	if writeThumbnailCanceled(w, r, r.Context().Err()) {
		return
	}
	if strings.EqualFold(outType, "image/jpeg") && len(converted) > 0 {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(converted)))
		_, _ = w.Write(converted)
		return
	}
	s.writeKoboPlaceholderJPEG(w)
}

func (s *Server) readKoboUploadCover(userID, stored string) ([]byte, bool) {
	if s.kobo == nil {
		return nil, false
	}
	f, err := s.kobo.OpenUpload(userID, stored)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	const maxCoverBytes = 32 << 20
	if info.Size() <= 0 || info.Size() > maxCoverBytes {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxCoverBytes+1))
	if err != nil || int64(len(raw)) > maxCoverBytes {
		return nil, false
	}
	return raw, true
}

// koboThumbnail serves strictly book-own covers (upload, book cover, or cached KePub cover) without series fallback.
func (s *Server) koboThumbnail(w http.ResponseWriter, r *http.Request) {
	i, err := s.koboLookup(r)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if i.upload.CoverPath != "" {
		if raw, ok := s.readKoboUploadCover(i.upload.UserID, i.upload.CoverPath); ok {
			s.writeKoboJPEG(w, r, raw)
			return
		}
		if writeThumbnailCanceled(w, r, nil) {
			return
		}
		s.writeKoboPlaceholderJPEG(w)
		return
	}
	if i.book.ID != "" {
		if s.thumbs != nil {
			cover, ok, err := s.thumbs.GetBookCover(r.Context(), i.book.ID)
			if writeThumbnailCanceled(w, r, err) {
				return
			}
			if err == nil && ok {
				s.writeKoboJPEG(w, r, cover.Bytes)
				return
			}
		}
		if writeThumbnailCanceled(w, r, nil) {
			return
		}
		if s.kobo != nil {
			if raw, ok := s.kobo.ReadCachedComicCover(i.book, koboDevice(r)); ok {
				s.writeKoboJPEG(w, r, raw)
				return
			}
		}
	}
	if writeThumbnailCanceled(w, r, nil) {
		return
	}
	s.writeKoboPlaceholderJPEG(w)
}

func (s *Server) koboOfflineAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"AccessToken": "offline", "RefreshToken": "offline", "TokenType": "Bearer",
		"UserKey": koboDevice(r).ID, "TrackingId": koboDevice(r).ID,
	})
}

func (s *Server) koboOfflineProfile(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"UserKey": koboDevice(r).ID, "IsAnonymous": false})
}

func (s *Server) koboOfflineEmptyList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, []any{})
}

func (s *Server) koboOfflineTests(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"Result": "Success", "TestKey": "", "Tests": []any{}})
}

func (s *Server) koboOfflineEvent(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{})
}

func (s *Server) koboFallbackOK(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{})
}

func discardKoboCompatBody(w http.ResponseWriter, r *http.Request) {
	if r != nil && r.Body != nil {
		_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 64<<10))
	}
}

// matchKoboRootCompatPath performs a zero-allocation exact match on Kobo-only
// stateless auxiliary paths (Reading Services & eReader static asset paths)
// that Kobo firmware requests at the origin root after stripping /kobo/{token}.
func matchKoboRootCompatPath(p string) (status int, jsonPayload string, matched bool) {
	switch {
	case p == "/ereader" || strings.HasPrefix(p, "/ereader/") ||
		p == "/userguide" || strings.HasPrefix(p, "/userguide/") ||
		p == "/dictionaries" || strings.HasPrefix(p, "/dictionaries/"):
		return http.StatusNotFound, "", true
	case p == "/api/v1/ReadingSessions":
		return http.StatusOK, `{"result":"Success"}`, true
	case p == "/api/UserStorage/Metadata" || strings.HasPrefix(p, "/api/UserStorage/Metadata/"):
		return http.StatusOK, `[]`, true
	}
	if rest, ok := strings.CutPrefix(p, "/api/v3/content/"); ok {
		if rest == "checkforchanges" {
			return http.StatusOK, `[]`, true
		}
		if contentID, tail, ok := strings.Cut(rest, "/"); ok && contentID != "" && contentID != "." && contentID != ".." {
			if tail == "annotations" {
				return http.StatusOK, `{"annotations":[]}`, true
			}
			if afterAnn, ok := strings.CutPrefix(tail, "annotations/"); ok {
				if annID, attTail, ok := strings.Cut(afterAnn, "/"); ok && annID != "" && annID != "." && annID != ".." &&
					(attTail == "attachments" || strings.HasPrefix(attTail, "attachments/")) {
					return http.StatusOK, `{}`, true
				}
			}
		}
	}
	return 0, "", false
}

func writeKoboCompatResponse(w http.ResponseWriter, r *http.Request, status int, jsonPayload string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	discardKoboCompatBody(w, r)
	if status == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r == nil || r.Method != http.MethodHead {
		_, _ = io.WriteString(w, jsonPayload)
	}
}

func (s *Server) koboNotFound(w http.ResponseWriter, r *http.Request) {
	writeKoboCompatResponse(w, r, http.StatusNotFound, "")
}

func (s *Server) koboReadingServicesCheckForChanges(w http.ResponseWriter, r *http.Request) {
	writeKoboCompatResponse(w, r, http.StatusOK, `[]`)
}

func (s *Server) koboReadingServicesAnnotations(w http.ResponseWriter, r *http.Request) {
	if contentID := chi.URLParam(r, "contentID"); contentID == "" || contentID == "." || contentID == ".." {
		s.koboFallbackOK(w, r)
		return
	}
	writeKoboCompatResponse(w, r, http.StatusOK, `{"annotations":[]}`)
}

func (s *Server) koboReadingServicesAttachments(w http.ResponseWriter, r *http.Request) {
	contentID := chi.URLParam(r, "contentID")
	annID := chi.URLParam(r, "annotationID")
	if contentID == "" || contentID == "." || contentID == ".." || annID == "" || annID == "." || annID == ".." {
		s.koboFallbackOK(w, r)
		return
	}
	writeKoboCompatResponse(w, r, http.StatusOK, `{}`)
}

func (s *Server) koboReadingServicesSessions(w http.ResponseWriter, r *http.Request) {
	writeKoboCompatResponse(w, r, http.StatusOK, `{"result":"Success"}`)
}

func (s *Server) koboReadingServicesUserStorage(w http.ResponseWriter, r *http.Request) {
	writeKoboCompatResponse(w, r, http.StatusOK, `[]`)
}

func sanitizeKoboOAuthState(raw string) string {
	if raw == "" {
		return ""
	}
	var cleaned strings.Builder
	cleaned.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\r' || raw[i] == '\n' {
			continue
		}
		cleaned.WriteByte(raw[i])
	}
	return url.QueryEscape(cleaned.String())
}

func (s *Server) koboOfflineOpenIDConfig(w http.ResponseWriter, r *http.Request) {
	base := s.koboEndpoint(r)
	writeJSON(w, http.StatusOK, map[string]string{
		"authorization_endpoint": base + "/oauth/authorize",
		"token_endpoint":         base + "/oauth/token",
		"userinfo_endpoint":      base + "/oauth/userinfo",
	})
}

func (s *Server) koboOfflineOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	state := sanitizeKoboOAuthState(r.URL.Query().Get("state"))
	http.Redirect(w, r, "kobo://UserAuthenticated?code=offline&state="+state, http.StatusFound)
}

func (s *Server) koboOfflineOAuthToken(w http.ResponseWriter, r *http.Request) {
	discardKoboCompatBody(w, r)
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  "offline",
		"refresh_token": "offline",
		"expires_in":    31536000,
		"token_type":    "Bearer",
	})
}

func (s *Server) koboOfflineOAuthUserInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"sub": koboDevice(r).ID,
	})
}

func decodeKoboCursor(value string) (string, bool) {
	if len(value) > 2048 {
		return "", false
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.RawURLEncoding, base64.URLEncoding} {
		raw, err := encoding.DecodeString(value)
		if err == nil && json.Valid(raw) && len(raw) > 0 && raw[0] == '{' {
			return string(raw), true
		}
	}
	return "", false
}
