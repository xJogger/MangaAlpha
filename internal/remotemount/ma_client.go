package remotemount

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

type maLibrariesResponse struct {
	InstanceID string              `json:"instanceId"`
	Libraries  []maLibraryListItem `json:"libraries"`
}

type maLibraryListItem struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ProviderType    string `json:"providerType"`
	SeriesCount     int    `json:"seriesCount"`
	BookCount       int    `json:"bookCount"`
	CatalogRevision int64  `json:"catalogRevision"`
}

type maSnapshotResponse struct {
	InstanceID       string             `json:"instanceId"`
	LibraryID        string             `json:"libraryId"`
	LibraryName      string             `json:"libraryName"`
	Cursor           string             `json:"cursor"`
	NextCursor       string             `json:"nextCursor"`
	CatalogRevision  int64              `json:"catalogRevision"`
	FullSnapshot     bool               `json:"fullSnapshot"`
	CursorReset      bool               `json:"cursorReset"`
	Unchanged        bool               `json:"unchanged"`
	HasMore          bool               `json:"hasMore"`
	Series           []maSnapshotSeries `json:"series"`
	DeletedSeriesIDs []string           `json:"deletedSeriesIds"`
}

type maSnapshotSeries struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	RelativePath  string              `json:"relativePath"`
	OneShot       bool                `json:"oneShot"`
	CoverRevision string              `json:"coverRevision"`
	UpdatedAt     string              `json:"updatedAt"`
	Metadata      *maSnapshotMetadata `json:"metadata"`
	Books         []maSnapshotBook    `json:"books"`
}

type maSnapshotMetadata struct {
	Title        string            `json:"title"`
	Summary      string            `json:"summary"`
	Status       string            `json:"status"`
	Publisher    string            `json:"publisher"`
	Language     string            `json:"language"`
	AgeRating    *int              `json:"ageRating"`
	IsNSFW       bool              `json:"isNsfw"`
	BgmSubjectID int64             `json:"bgmSubjectId"`
	Genres       []string          `json:"genres"`
	Tags         []string          `json:"tags"`
	Authors      []database.Author `json:"authors"`
}

type maSnapshotBook struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Title          string  `json:"title"`
	Size           int64   `json:"size"`
	SHA1           string  `json:"sha1"`
	NumberSort     float64 `json:"numberSort"`
	PageCount      int     `json:"pageCount"`
	FileCreatedAt  string  `json:"fileCreatedAt"`
	FileModifiedAt string  `json:"fileModifiedAt"`
	UpdatedAt      string  `json:"updatedAt"`
	ReadingDirHint string  `json:"readingDirHint"`
}

type maSSEEvent struct {
	ID    string
	Event string
	Data  string
}

type maErrorEnvelope struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func applyMAAuthHeaders(req *http.Request, acct database.RemoteAccount, localInstanceID string) {
	incoming := IncomingMountChainFromContext(req.Context())
	local := strings.TrimSpace(localInstanceID)
	var chain string
	switch {
	case incoming != "" && local != "":
		chain = incoming + "," + local
	case incoming != "":
		chain = incoming
	case local != "":
		chain = local
	}
	if chain != "" {
		req.Header.Set(HeaderMAMountChain, chain)
	}
	switch acct.AuthMode {
	case database.RemoteAuthModeAPIKey:
		if acct.Secret != "" {
			req.Header.Set("X-API-Key", acct.Secret)
		}
	case database.RemoteAuthModeBearer:
		if acct.Secret != "" {
			req.Header.Set("Authorization", "Bearer "+acct.Secret)
		}
	case database.RemoteAuthModeBasic:
		if acct.Username != "" || acct.Secret != "" {
			req.SetBasicAuth(acct.Username, acct.Secret)
		}
	}
}

func (m *Manager) localInstanceID(ctx context.Context) (string, error) {
	if m == nil || m.store == nil {
		return "", nil
	}
	return m.store.InstanceIdentityID(ctx)
}

func verifyMAInstanceID(localID, headerID, bodyID string) (string, error) {
	upstreamID := strings.TrimSpace(bodyID)
	if upstreamID == "" {
		upstreamID = strings.TrimSpace(headerID)
	}
	if localID != "" && upstreamID != "" && strings.EqualFold(localID, upstreamID) {
		return upstreamID, ErrSelfMountLoop
	}
	return upstreamID, nil
}

type sanitizedTransientError struct {
	msg    string
	causes []error
}

func (e *sanitizedTransientError) Error() string   { return e.msg }
func (e *sanitizedTransientError) Unwrap() []error { return e.causes }

// wrapRemoteDoError wraps transport/stream errors with ErrTransientUpstream and
// sanitizes the error text while preserving context.Canceled / context.DeadlineExceeded
// in the unwrap chain so callers never log canceled reads as 502 ERRORs. INVARIANT(§5.3)
func wrapRemoteDoError(err error) error {
	if err == nil {
		return nil
	}
	causes := make([]error, 1, 3)
	causes[0] = ErrTransientUpstream
	if errors.Is(err, context.Canceled) {
		causes = append(causes, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		causes = append(causes, context.DeadlineExceeded)
	}
	return &sanitizedTransientError{
		msg:    ErrTransientUpstream.Error() + ": " + diagnostics.SanitizeText(err.Error()),
		causes: causes,
	}
}

func classifyMAHTTPError(statusCode int, body []byte) error {
	var env maErrorEnvelope
	if len(body) > 0 && json.Unmarshal(body, &env) == nil {
		code := env.Code
		if code == "" {
			code = env.Error
		}
		switch code {
		case "REMOTE_MOUNT_CYCLE_DETECTED":
			return ErrMountCycleDetected
		case "REMOTE_SELF_MOUNT_LOOP":
			return ErrSelfMountLoop
		case "ARCHIVE_PASSWORD_REQUIRED":
			return ErrUpstreamPasswordRequired
		case "ARCHIVE_PASSWORD_INVALID":
			return ErrUpstreamPasswordInvalid
		case "EPUB_DRM_UNSUPPORTED", "EPUB_REFLOW_UNSUPPORTED":
			return ErrUpstreamEPUBUnsupported
		}
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return fmt.Errorf("%w: remote_ma upstream HTTP %d", ErrUpstreamAuthFailed, statusCode)
	}
	if statusCode == http.StatusNotFound {
		return fmt.Errorf("%w: remote_ma upstream HTTP 404", ErrRemoteNotFound)
	}
	if isTransientHTTPStatus(statusCode) {
		return fmt.Errorf("%w: remote_ma upstream HTTP %d", ErrTransientUpstream, statusCode)
	}
	return fmt.Errorf("remote_ma upstream HTTP %d", statusCode)
}

func (m *Manager) maListLibraries(ctx context.Context, acct database.RemoteAccount, rt *accountRuntime) ([]RemoteTarget, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return nil, err
	}
	if err := rt.waitRate(ctx); err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/mount/libraries"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.controlClient.Do(req)
	if err != nil {
		return nil, wrapRemoteDoError(err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseSize))
	if readErr != nil {
		return nil, wrapRemoteDoError(readErr)
	}
	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return nil, loopErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, classifyMAHTTPError(resp.StatusCode, body)
	}

	var payload maLibrariesResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode remote_ma libraries response: %w", err)
	}
	upstreamID, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), payload.InstanceID)
	if loopErr != nil {
		return nil, loopErr
	}
	if upstreamID != "" && acct.ID != "" && acct.RemoteInstanceID != upstreamID && m.store != nil {
		_ = m.store.UpdateRemoteAccountInstanceID(ctx, acct.ID, upstreamID)
	}

	targets := make([]RemoteTarget, 0, len(payload.Libraries))
	for _, item := range payload.Libraries {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		targets = append(targets, RemoteTarget{
			ID:          strings.TrimSpace(item.ID),
			Name:        nonEmptyString(strings.TrimSpace(item.Name), strings.TrimSpace(item.ID)),
			Kind:        database.RemoteAccountKindMangaAlpha,
			SeriesCount: item.SeriesCount,
			BookCount:   item.BookCount,
		})
	}
	return targets, nil
}

func (m *Manager) maFetchSnapshotPage(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	targetID, cursor string,
	limit int,
) (maSnapshotResponse, string, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return maSnapshotResponse{}, "", err
	}
	if err := rt.waitRate(ctx); err != nil {
		return maSnapshotResponse{}, "", err
	}
	if limit <= 0 {
		limit = defaultSnapshotLimit
	}
	q := url.Values{}
	if strings.TrimSpace(cursor) != "" {
		q.Set("cursor", strings.TrimSpace(cursor))
	}
	q.Set("limit", strconv.Itoa(limit))
	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/mount/libraries/" + url.PathEscape(strings.TrimSpace(targetID)) + "/snapshot?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return maSnapshotResponse{}, "", err
	}
	req.Header.Set("Accept", "application/json")
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.controlClient.Do(req)
	if err != nil {
		return maSnapshotResponse{}, "", wrapRemoteDoError(err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseSize))
	if readErr != nil {
		return maSnapshotResponse{}, "", wrapRemoteDoError(readErr)
	}
	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return maSnapshotResponse{}, "", loopErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return maSnapshotResponse{}, "", classifyMAHTTPError(resp.StatusCode, body)
	}

	payload, err := decodeMASnapshotJSON(body)
	if err != nil {
		return maSnapshotResponse{}, "", err
	}
	upstreamID, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), payload.InstanceID)
	if loopErr != nil {
		return maSnapshotResponse{}, "", loopErr
	}
	return payload, upstreamID, nil
}

func decodeMASnapshotJSON(raw []byte) (maSnapshotResponse, error) {
	var payload maSnapshotResponse
	if err := json.Unmarshal(raw, &payload); err != nil {
		return maSnapshotResponse{}, fmt.Errorf("decode remote_ma snapshot: %w", err)
	}
	return payload, nil
}

func (m *Manager) maFetchBookPages(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	remoteBookID string,
) ([]VirtualPage, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return nil, err
	}
	if err := rt.waitRate(ctx); err != nil {
		return nil, err
	}

	base := strings.TrimRight(acct.BaseURL, "/")
	escapedID := url.PathEscape(strings.TrimSpace(remoteBookID))
	pagesURL := base + "/api/v1/books/" + escapedID + "/pages"
	pages, statusCode, err := m.maFetchPagesEndpoint(ctx, acct, rt, localID, pagesURL)
	if err == nil {
		return pages, nil
	}
	if statusCode != http.StatusNotFound && statusCode != http.StatusMethodNotAllowed && statusCode != http.StatusNotImplemented {
		return nil, err
	}

	if err := rt.waitRate(ctx); err != nil {
		return nil, err
	}
	manifestURL := base + "/api/v1/books/" + escapedID + "/manifest"
	manifestPages, _, manifestErr := m.maFetchPagesEndpoint(ctx, acct, rt, localID, manifestURL)
	if manifestErr != nil {
		return nil, manifestErr
	}
	return manifestPages, nil
}

func (m *Manager) maFetchPagesEndpoint(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	localID, endpoint string,
) ([]VirtualPage, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.controlClient.Do(req)
	if err != nil {
		return nil, 0, wrapRemoteDoError(err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseSize))
	if readErr != nil {
		return nil, resp.StatusCode, wrapRemoteDoError(readErr)
	}
	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return nil, resp.StatusCode, loopErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, classifyMAHTTPError(resp.StatusCode, body)
	}
	pages, err := parseMAPagesOrManifestJSON(body)
	return pages, resp.StatusCode, err
}

// parseMAPagesOrManifestJSON decodes either Komga/MangaAlpha /pages arrays or RWPM/Divina /manifest payloads.
func parseMAPagesOrManifestJSON(raw []byte) ([]VirtualPage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty pages response")
	}

	type rawPage struct {
		Number    int    `json:"number"`
		Index     int    `json:"index"`
		FileName  string `json:"fileName"`
		Name      string `json:"name"`
		Title     string `json:"title"`
		Href      string `json:"href"`
		MediaType string `json:"mediaType"`
		Type      string `json:"type"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	}

	var list []rawPage
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("decode pages array: %w", err)
		}
	} else {
		var manifest struct {
			Pages        []rawPage `json:"pages"`
			ReadingOrder []rawPage `json:"readingOrder"`
		}
		if err := json.Unmarshal(trimmed, &manifest); err != nil {
			return nil, fmt.Errorf("decode manifest object: %w", err)
		}
		if len(manifest.Pages) > 0 {
			list = manifest.Pages
		} else {
			list = manifest.ReadingOrder
		}
	}

	out := make([]VirtualPage, 0, len(list))
	for i, item := range list {
		idx := item.Number
		if idx <= 0 {
			idx = item.Index
		}
		if idx <= 0 {
			idx = i + 1
		}
		mediaType := nonEmptyString(strings.TrimSpace(item.MediaType), strings.TrimSpace(item.Type))
		name := nonEmptyString(strings.TrimSpace(item.FileName), strings.TrimSpace(item.Name))
		if name == "" {
			name = strings.TrimSpace(item.Title)
		}
		if name == "" && strings.TrimSpace(item.Href) != "" {
			if u, uErr := url.Parse(strings.TrimSpace(item.Href)); uErr == nil {
				base := strings.TrimSpace(u.Path)
				if slash := strings.LastIndexByte(base, '/'); slash >= 0 {
					base = base[slash+1:]
				}
				name = base
			}
		}
		if mediaType == "" && name != "" {
			mediaType = mimeTypeFromName(name)
		}
		if mediaType == "" {
			mediaType = "image/jpeg"
		}
		if name == "" {
			name = fmt.Sprintf("%04d%s", idx, extFromMimeType(mediaType))
		}
		w := max(0, item.Width)
		h := max(0, item.Height)
		out = append(out, VirtualPage{
			Index:     idx,
			Name:      name,
			MediaType: mediaType,
			Width:     w,
			Height:    h,
		})
	}
	return out, nil
}

func (m *Manager) maFetchBookPageBytes(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	remoteBookID string,
	pageNum int,
) ([]byte, string, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return nil, "", err
	}
	if err := rt.waitRate(ctx); err != nil {
		return nil, "", err
	}

	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/books/" +
		url.PathEscape(strings.TrimSpace(remoteBookID)) + "/pages/" + strconv.Itoa(pageNum) + "?updateProgress=0"

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.mediaClient.Do(req)
	if err != nil {
		return nil, "", wrapRemoteDoError(err)
	}
	defer resp.Body.Close()

	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return nil, "", loopErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, "", classifyMAHTTPError(resp.StatusCode, errBody)
	}

	idleReader := netguard.NewIdleTimeoutReader(resp.Body, mediaReadIdleTimeout, cancel)
	defer idleReader.Close()

	data, err := io.ReadAll(io.LimitReader(idleReader, maxRemoteImageBytes+1))
	if err != nil {
		return nil, "", wrapRemoteDoError(err)
	}
	if len(data) > maxRemoteImageBytes {
		return nil, "", fmt.Errorf("%w: page exceeds max bytes", ErrInvalidRemoteImage)
	}
	mediaType, err := validateRemoteImageData(data)
	if err != nil {
		return nil, "", err
	}
	return data, mediaType, nil
}

func (m *Manager) maFetchCoverBytes(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	seriesOrBook, remoteID, ifNoneMatch string,
) (VirtualCoverData, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return VirtualCoverData{}, err
	}
	if err := rt.waitRate(ctx); err != nil {
		return VirtualCoverData{}, err
	}

	cleanID := strings.TrimSpace(remoteID)
	cleanID = strings.TrimPrefix(cleanID, PrefixRMASeries)
	cleanID = strings.TrimPrefix(cleanID, PrefixRMABook)
	if cleanID == "" {
		return VirtualCoverData{}, errors.New("empty remote cover ID")
	}
	resource := "series"
	if strings.EqualFold(strings.TrimSpace(seriesOrBook), "book") {
		resource = "books"
	}
	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/" + resource + "/" + url.PathEscape(cleanID) + "/thumbnail"

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return VirtualCoverData{}, err
	}
	applyMAAuthHeaders(req, acct, localID)
	if inm := strings.TrimSpace(ifNoneMatch); inm != "" {
		req.Header.Set("If-None-Match", inm)
	}

	resp, err := rt.mediaClient.Do(req)
	if err != nil {
		return VirtualCoverData{}, wrapRemoteDoError(err)
	}
	defer resp.Body.Close()

	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return VirtualCoverData{}, loopErr
	}
	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return VirtualCoverData{ETag: etag, NotModified: true}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return VirtualCoverData{}, classifyMAHTTPError(resp.StatusCode, errBody)
	}

	idleReader := netguard.NewIdleTimeoutReader(resp.Body, mediaReadIdleTimeout, cancel)
	defer idleReader.Close()

	data, err := io.ReadAll(io.LimitReader(idleReader, maxRemoteImageBytes+1))
	if err != nil {
		return VirtualCoverData{}, wrapRemoteDoError(err)
	}
	if len(data) > maxRemoteImageBytes {
		return VirtualCoverData{}, fmt.Errorf("%w: cover exceeds max bytes", ErrInvalidRemoteImage)
	}
	mediaType, err := validateRemoteImageData(data)
	if err != nil {
		return VirtualCoverData{}, err
	}
	return VirtualCoverData{
		Data:        data,
		ContentType: mediaType,
		ETag:        etag,
	}, nil
}

func (m *Manager) maUnlockBook(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	remoteBookID, password string,
) (int, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return 0, err
	}
	if err := rt.waitRate(ctx); err != nil {
		return 0, err
	}
	rawBody, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return 0, err
	}
	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/books/" +
		url.PathEscape(strings.TrimSpace(remoteBookID)) + "/unlock"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.controlClient.Do(req)
	if err != nil {
		return 0, wrapRemoteDoError(err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if readErr != nil {
		return 0, wrapRemoteDoError(readErr)
	}
	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return 0, loopErr
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return 0, ErrUpstreamUnlockRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, classifyMAHTTPError(resp.StatusCode, body)
	}
	var result struct {
		OK        bool `json:"ok"`
		PageCount int  `json:"pageCount"`
	}
	if len(bytes.TrimSpace(body)) > 0 {
		_ = json.Unmarshal(body, &result)
	}
	return result.PageCount, nil
}

type idleStreamCloser struct {
	idle      io.ReadCloser
	respBody  io.Closer
	stopClose func() bool
	cancel    context.CancelFunc
}

func (c *idleStreamCloser) Read(p []byte) (int, error) {
	return c.idle.Read(p)
}

func (c *idleStreamCloser) Close() error {
	c.cancel()
	if c.stopClose != nil {
		c.stopClose()
	}
	err1 := c.idle.Close()
	err2 := c.respBody.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

func (m *Manager) maOpenBookFileStream(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	remoteBookID, fallbackName string,
) (VirtualBookStream, error) {
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return VirtualBookStream{}, err
	}
	if err := rt.waitRate(ctx); err != nil {
		return VirtualBookStream{}, err
	}

	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/books/" +
		url.PathEscape(strings.TrimSpace(remoteBookID)) + "/file"
	reqCtx, cancel := context.WithCancel(ctx)
	stopClose := context.AfterFunc(m.baseContext(), cancel)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		stopClose()
		cancel()
		return VirtualBookStream{}, err
	}
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.mediaClient.Do(req)
	if err != nil {
		stopClose()
		cancel()
		return VirtualBookStream{}, wrapRemoteDoError(err)
	}
	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		_ = resp.Body.Close()
		stopClose()
		cancel()
		return VirtualBookStream{}, loopErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		stopClose()
		cancel()
		return VirtualBookStream{}, classifyMAHTTPError(resp.StatusCode, errBody)
	}

	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	var modTime time.Time
	if lm := strings.TrimSpace(resp.Header.Get("Last-Modified")); lm != "" {
		if parsed, pErr := http.ParseTime(lm); pErr == nil {
			modTime = parsed.UTC()
		}
	}
	idleReader := netguard.NewIdleTimeoutReader(resp.Body, mediaReadIdleTimeout, cancel)
	return VirtualBookStream{
		Body: &idleStreamCloser{
			idle:      idleReader,
			respBody:  resp.Body,
			stopClose: stopClose,
			cancel:    cancel,
		},
		ContentType: contentType,
		FileName:    strings.TrimSpace(fallbackName),
		Size:        resp.ContentLength,
		ModTime:     modTime,
	}, nil
}

type sseEventBuilder struct {
	id    string
	event string
	data  strings.Builder
}

func (b *sseEventBuilder) applyLine(line string) {
	if strings.HasPrefix(line, ":") {
		return
	}
	field, value, hasColon := strings.Cut(line, ":")
	if !hasColon {
		return
	}
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "id":
		if !strings.ContainsRune(value, 0) {
			b.id = value
		}
	case "event":
		b.event = value
	case "data":
		if b.data.Len() > 0 {
			b.data.WriteByte('\n')
		}
		b.data.WriteString(value)
	}
}

func (b *sseEventBuilder) flush(ctx context.Context, eventCh chan<- maSSEEvent) error {
	if b.id == "" && b.event == "" && b.data.Len() == 0 {
		return nil
	}
	ev := maSSEEvent{
		ID:    strings.TrimSpace(b.id),
		Event: strings.TrimSpace(b.event),
		Data:  strings.TrimSpace(b.data.String()),
	}
	b.id = ""
	b.event = ""
	b.data.Reset()
	if isSSEHeartbeatEvent(ev) && ev.ID == "" {
		return nil
	}
	select {
	case eventCh <- ev:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func readSSEEventStream(ctx context.Context, r io.Reader, eventCh chan<- maSSEEvent) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16<<10), 256<<10)

	var builder sseEventBuilder
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if err := builder.flush(ctx, eventCh); err != nil {
				return err
			}
			continue
		}
		builder.applyLine(line)
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := builder.flush(ctx, eventCh); err != nil {
		return err
	}
	return io.EOF
}

func (m *Manager) streamRemoteMAEvents(
	ctx context.Context,
	accountID, targetID, lastEventID string,
	eventCh chan<- maSSEEvent,
	onConnected func(),
) error {
	acct, rt, err := m.loadAccountRuntime(ctx, accountID)
	if err != nil {
		return err
	}
	localID, err := m.localInstanceID(ctx)
	if err != nil {
		return err
	}
	if err := rt.waitRate(ctx); err != nil {
		return err
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	endpoint := strings.TrimRight(acct.BaseURL, "/") + "/api/v1/mount/libraries/" +
		url.PathEscape(strings.TrimSpace(targetID)) + "/events"
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if trimmed := strings.TrimSpace(lastEventID); trimmed != "" {
		req.Header.Set("Last-Event-ID", trimmed)
	}
	applyMAAuthHeaders(req, acct, localID)

	resp, err := rt.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if _, loopErr := verifyMAInstanceID(localID, resp.Header.Get(HeaderMAInstanceID), ""); loopErr != nil {
		return loopErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return classifyMAHTTPError(resp.StatusCode, body)
	}
	if onConnected != nil {
		onConnected()
	}

	idleTimeout := m.cfg.sseReadIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = sseReadIdleTimeout
	}
	idleReader := netguard.NewIdleTimeoutReader(resp.Body, idleTimeout, streamCancel)
	defer idleReader.Close()

	return readSSEEventStream(ctx, idleReader, eventCh)
}
