package oneonefive

// INVARIANT(§2.6, §3.4)

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/OpenListTeam/115-sdk-go"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	UserAgent        = "fake-komga-115/0.1"
	DefaultRateBurst = 1
	MinRateBurst     = 1
	MaxRateBurst     = 20
)

// ClampRateBurst clamps the 115 token-bucket burst size into the safe [1, 20] window.
func ClampRateBurst(v int) int {
	if v < MinRateBurst {
		return MinRateBurst
	}
	if v > MaxRateBurst {
		return MaxRateBurst
	}
	return v
}

type File struct {
	ID         string    `json:"id"`
	ParentID   string    `json:"parentId"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	PickCode   string    `json:"pickCode"`
	SHA1       string    `json:"sha1"`
	IsDir      bool      `json:"isDir"`
	CreatedAt  time.Time `json:"createdAt"`
	ModifiedAt time.Time `json:"modifiedAt"`
	Incomplete bool      `json:"incomplete"`
}

type Folder struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	PickCode string `json:"pickCode"`
}

type PathSegment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type FolderDetail struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	PickCode   string        `json:"pickCode"`
	IsDir      bool          `json:"isDir"`
	ModifiedAt time.Time     `json:"modifiedAt"`
	Paths      []PathSegment `json:"paths"`
}

var ErrNotFound = errors.New("115 folder or file not found")

// IsNotFoundError reports whether an error from 115 indicates a missing file or folder.
func IsNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"not exist",
		"not found",
		"不存在",
		"已删除",
		"code: 990002",
		"code: 50038",
		"code: 20018",
		"code: 20130827",
		"code: 400002",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// NormalizeAbsPath normalizes a 115 absolute path to clean forward-slash form starting with "/".
func NormalizeAbsPath(raw string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return "/"
	}
	cleaned = path.Clean("/" + cleaned)
	if cleaned == "" || cleaned == "." {
		return "/"
	}
	return cleaned
}

// FolderDetailFromResp converts a 115 SDK GetFolderInfoResp into FolderDetail,
// appending (FileID, FileName) to the parent-only Paths chain with deduplication
// so containment checks and scanner/ingest path alignment work even at library root.
func FolderDetailFromResp(info *sdk.GetFolderInfoResp) FolderDetail {
	if info == nil {
		return FolderDetail{}
	}
	fileID := strings.TrimSpace(info.FileID)
	fileName := strings.TrimSpace(info.FileName)
	seen := make(map[string]struct{}, len(info.Paths)+1)
	segments := make([]PathSegment, 0, len(info.Paths)+1)
	for _, seg := range info.Paths {
		segID := strings.TrimSpace(seg.FileID)
		segName := strings.TrimSpace(seg.FileName)
		if segID == "" {
			continue
		}
		if _, dup := seen[segID]; dup {
			continue
		}
		seen[segID] = struct{}{}
		segments = append(segments, PathSegment{ID: segID, Name: segName})
	}
	if fileID != "" {
		if _, dup := seen[fileID]; !dup {
			segments = append(segments, PathSegment{ID: fileID, Name: fileName})
		}
	}
	var modified time.Time
	if raw := strings.TrimSpace(info.UTime); raw != "" {
		if ts, err := strconv.ParseInt(raw, 10, 64); err == nil && ts > 0 {
			modified = time.Unix(ts, 0).UTC()
		}
	}
	return FolderDetail{
		ID:         fileID,
		Name:       fileName,
		PickCode:   strings.TrimSpace(info.PickCode),
		IsDir:      strings.TrimSpace(info.FileCategory) != "1",
		ModifiedAt: modified,
		Paths:      segments,
	}
}

// FullAbsPath returns the normalized absolute path from 115 root ("/").
func (f FolderDetail) FullAbsPath() string {
	var parts []string
	for _, seg := range f.Paths {
		if seg.ID == "0" {
			continue
		}
		name := strings.Trim(strings.ReplaceAll(strings.TrimSpace(seg.Name), "\\", "/"), "/")
		if name == "" {
			continue
		}
		parts = append(parts, name)
	}
	if len(parts) == 0 {
		return "/"
	}
	return "/" + path.Join(parts...)
}

// ParentID returns the immediate parent folder CID, or "0" at root.
func (f FolderDetail) ParentID() string {
	if len(f.Paths) >= 2 {
		if pid := strings.TrimSpace(f.Paths[len(f.Paths)-2].ID); pid != "" {
			return pid
		}
	}
	return "0"
}

// RelativePathInLibrary verifies that this folder belongs to the given 115 library
// (matching rootCID anywhere in the full path chain, including self) and computes
// the exact series.relative_path aligned with scanner.scan115 and RootCID=="0" handling.
func (f FolderDetail) RelativePathInLibrary(rootCID, libraryName string) (string, bool) {
	rootCID = strings.TrimSpace(rootCID)
	libraryName = strings.TrimSpace(libraryName)
	if rootCID == "" {
		return "", false
	}
	if rootCID == "0" {
		rootName := libraryName
		if rootName == "" {
			rootName = "115"
		}
		parts := []string{rootName}
		for _, seg := range f.Paths {
			if seg.ID == "0" {
				continue
			}
			name := strings.Trim(strings.ReplaceAll(strings.TrimSpace(seg.Name), "\\", "/"), "/")
			if name != "" {
				parts = append(parts, name)
			}
		}
		return path.Join(parts...), true
	}

	rootIdx := -1
	for i, seg := range f.Paths {
		if seg.ID == rootCID {
			rootIdx = i
			break
		}
	}
	if rootIdx < 0 {
		return "", false
	}
	rootName := strings.Trim(strings.ReplaceAll(strings.TrimSpace(f.Paths[rootIdx].Name), "\\", "/"), "/")
	if rootName == "" {
		rootName = libraryName
	}
	parts := []string{rootName}
	for _, seg := range f.Paths[rootIdx+1:] {
		name := strings.Trim(strings.ReplaceAll(strings.TrimSpace(seg.Name), "\\", "/"), "/")
		if name != "" {
			parts = append(parts, name)
		}
	}
	return path.Join(parts...), true
}

type Download struct {
	URL       string
	UserAgent string
}

type ConnectionInfo struct {
	UserID   int64  `json:"userId"`
	UserName string `json:"userName"`
	VIP      string `json:"vip"`
}

type Client struct {
	store  *database.Store
	logger *slog.Logger
	http   *http.Client

	mu      sync.RWMutex
	sdk     *sdk.Client
	limiter *netlimit.DualChannelLimiter
}

// newOneOneFiveTransport clones a dedicated pooled Transport (MaxIdleConnsPerHost >= 16)
// reused across 115 SDK requests to avoid per-call handshake storms.
func newOneOneFiveTransport() *http.Transport {
	var tr *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.MaxIdleConns = 64
	tr.MaxIdleConnsPerHost = 16
	tr.IdleConnTimeout = 90 * time.Second
	return tr
}

func New(store *database.Store, logger *slog.Logger) *Client {
	c := &Client{
		store:  store,
		logger: logger,
		http: &http.Client{
			Timeout:   45 * time.Second,
			Transport: newOneOneFiveTransport(),
		},
	}
	c.Reload(context.Background())
	return c
}

func (c *Client) Reload(ctx context.Context) {
	account, err := c.store.Account(ctx)
	if err != nil {
		c.logger.Error("load 115 account", "error", err)
		return
	}
	requestRate := c.store.Float64Setting(ctx, "api_rate_per_second", 1)
	if requestRate <= 0 {
		requestRate = 1
	}
	burst := ClampRateBurst(int(c.store.Int64Setting(ctx, "api_rate_burst", DefaultRateBurst)))
	client := sdk.New(
		sdk.WithAccessToken(account.AccessToken),
		sdk.WithRefreshToken(account.RefreshToken),
		sdk.WithOnRefreshToken(func(accessToken, refreshToken string) {
			if err := c.store.SaveAccount(context.Background(), accessToken, refreshToken); err != nil {
				c.logger.Error("persist refreshed 115 token", "error", err)
			}
		}),
	)
	client.SetHttpClient(c.http).SetUserAgent(UserAgent)
	// Default burst=1 on the shared DualChannelLimiter (configurable via api_rate_burst, clamped to [1, 20])
	// to prevent unbounded bursts triggering upstream 115 risk-control throttling while letting foreground reads preempt scans.
	c.mu.Lock()
	c.sdk = client
	c.limiter = netlimit.NewDualChannelLimiter(requestRate, burst)
	c.mu.Unlock()
}

// LimiterBurst reports the active token-bucket burst size of the shared 115 rate limiter.
func (c *Client) LimiterBurst() int {
	c.mu.RLock()
	limiter := c.limiter
	c.mu.RUnlock()
	if limiter == nil {
		return DefaultRateBurst
	}
	return limiter.Burst()
}

// SaveAndTest verifies candidate tokens via an ephemeral SDK client before saving and
// reloading, ensuring failed checks never mutate or pollute the live c.sdk session.
func (c *Client) SaveAndTest(ctx context.Context, accessToken, refreshToken string) (ConnectionInfo, error) {
	if refreshToken == "" {
		return ConnectionInfo{}, errors.New("refresh token is required")
	}
	currentAccess, currentRefresh := accessToken, refreshToken
	client := sdk.New(
		sdk.WithAccessToken(accessToken),
		sdk.WithRefreshToken(refreshToken),
		sdk.WithOnRefreshToken(func(newAccess, newRefresh string) {
			currentAccess, currentRefresh = newAccess, newRefresh
		}),
	)
	client.SetHttpClient(c.http).SetUserAgent(UserAgent)
	if accessToken == "" {
		if _, err := client.RefreshToken(ctx); err != nil {
			return ConnectionInfo{}, fmt.Errorf("refresh token: %w", err)
		}
	}
	info, err := client.UserInfo(ctx)
	if err != nil {
		return ConnectionInfo{}, fmt.Errorf("get user info: %w", err)
	}
	if err := c.store.SaveAccount(ctx, currentAccess, currentRefresh); err != nil {
		return ConnectionInfo{}, err
	}
	c.Reload(ctx)
	return ConnectionInfo{
		UserID: info.UserID, UserName: info.UserName, VIP: info.VipInfo.LevelName,
	}, nil
}

func (c *Client) Test(ctx context.Context) (ConnectionInfo, error) {
	client, err := c.current()
	if err != nil {
		return ConnectionInfo{}, err
	}
	account, err := c.store.Account(ctx)
	if err != nil {
		return ConnectionInfo{}, err
	}
	if account.AccessToken == "" {
		if err := c.wait(ctx); err != nil {
			return ConnectionInfo{}, err
		}
		if _, err := client.RefreshToken(ctx); err != nil {
			return ConnectionInfo{}, fmt.Errorf("refresh token: %w", err)
		}
	}
	if err := c.wait(ctx); err != nil {
		return ConnectionInfo{}, err
	}
	info, err := client.UserInfo(ctx)
	if err != nil {
		return ConnectionInfo{}, fmt.Errorf("get user info: %w", err)
	}
	return ConnectionInfo{
		UserID:   info.UserID,
		UserName: info.UserName,
		VIP:      info.VipInfo.LevelName,
	}, nil
}

func (c *Client) RefreshToken(ctx context.Context) error {
	client, err := c.current()
	if err != nil {
		return err
	}
	if err := c.wait(ctx); err != nil {
		return err
	}
	_, err = client.RefreshToken(ctx)
	return err
}

func (c *Client) FolderInfo(ctx context.Context, cid string) (Folder, error) {
	if cid == "0" {
		return Folder{ID: "0", Name: "115"}, nil
	}
	client, err := c.current()
	if err != nil {
		return Folder{}, err
	}
	if err := c.wait(ctx); err != nil {
		return Folder{}, err
	}
	info, err := client.GetFolderInfo(ctx, cid)
	if err != nil {
		return Folder{}, err
	}
	return Folder{ID: info.FileID, Name: info.FileName, PickCode: info.PickCode}, nil
}

func (c *Client) FolderInfoWithPaths(ctx context.Context, cid string) (FolderDetail, error) {
	cid = strings.TrimSpace(cid)
	if cid == "" || cid == "0" {
		return FolderDetail{
			ID:    "0",
			Name:  "115",
			IsDir: true,
			Paths: []PathSegment{{ID: "0", Name: "115"}},
		}, nil
	}
	client, err := c.current()
	if err != nil {
		return FolderDetail{}, err
	}
	if err := c.wait(ctx); err != nil {
		return FolderDetail{}, err
	}
	info, err := client.GetFolderInfo(ctx, cid)
	if err != nil {
		return FolderDetail{}, err
	}
	return FolderDetailFromResp(info), nil
}

func (c *Client) FolderInfoByPath(ctx context.Context, absPath string) (FolderDetail, error) {
	clean := NormalizeAbsPath(absPath)
	if clean == "/" {
		return FolderDetail{
			ID:    "0",
			Name:  "115",
			IsDir: true,
			Paths: []PathSegment{{ID: "0", Name: "115"}},
		}, nil
	}
	client, err := c.current()
	if err != nil {
		return FolderDetail{}, err
	}
	if err := c.wait(ctx); err != nil {
		return FolderDetail{}, err
	}
	info, err := client.GetFolderInfoByPath(ctx, clean)
	if err != nil {
		return FolderDetail{}, err
	}
	return FolderDetailFromResp(info), nil
}

func (c *Client) ListDirectory(ctx context.Context, cid string) ([]File, error) {
	client, err := c.current()
	if err != nil {
		return nil, err
	}
	return collectDirectoryPages(ctx, cid, func(ctx context.Context, cid string, limit, offset int64) (*sdk.GetFilesResp, error) {
		if err := c.wait(ctx); err != nil {
			return nil, err
		}
		return client.GetFiles(ctx, &sdk.GetFilesReq{
			CID:     cid,
			Limit:   limit,
			Offset:  offset,
			ASC:     true,
			O:       "file_name",
			ShowDir: true,
			Cur:     1,
		})
	})
}

func collectDirectoryPages(
	ctx context.Context,
	cid string,
	fetch func(ctx context.Context, cid string, limit, offset int64) (*sdk.GetFilesResp, error),
) ([]File, error) {
	const pageSize int64 = 1150
	var out []File
	var expectedCount int64
	for offset := int64(0); ; {
		response, err := fetch(ctx, cid, pageSize, offset)
		if err != nil {
			return nil, err
		}
		if response == nil {
			return nil, fmt.Errorf("115 directory listing for %s returned nil response", cid)
		}
		if response.Count > expectedCount {
			expectedCount = response.Count
		}
		if len(response.Data) == 0 {
			if expectedCount > 0 && int64(len(out)) < expectedCount {
				return nil, fmt.Errorf("115 directory listing for %s stopped early (%d/%d entries)", cid, len(out), expectedCount)
			}
			break
		}
		for _, item := range response.Data {
			out = append(out, File{
				ID:         item.Fid,
				ParentID:   item.Pid,
				Name:       item.Fn,
				Size:       item.FS,
				PickCode:   item.Pc,
				SHA1:       item.Sha1,
				IsDir:      item.Fc == "0",
				CreatedAt:  time.Unix(item.UpPt, 0).UTC(),
				ModifiedAt: time.Unix(item.Upt, 0).UTC(),
				Incomplete: item.Fta != "" && item.Fta != "1",
			})
		}
		offset += int64(len(response.Data))
		if expectedCount > 0 {
			if int64(len(out)) >= expectedCount {
				break
			}
		} else if int64(len(response.Data)) < pageSize {
			break
		}
	}
	return out, nil
}

func (c *Client) DownloadURL(ctx context.Context, fileID, pickCode, userAgent string) (Download, error) {
	client, err := c.current()
	if err != nil {
		return Download{}, err
	}
	if userAgent == "" {
		userAgent = UserAgent
	}
	if err := c.wait(ctx); err != nil {
		return Download{}, err
	}
	response, err := client.DownURL(ctx, pickCode, userAgent)
	if err != nil {
		return Download{}, err
	}
	item, ok := response[fileID]
	if !ok || item.URL.URL == "" {
		return Download{}, errors.New("115 returned no download URL for file")
	}
	return Download{URL: item.URL.URL, UserAgent: userAgent}, nil
}

func (c *Client) current() (*sdk.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.sdk == nil {
		return nil, errors.New("115 client is not configured")
	}
	return c.sdk, nil
}

func (c *Client) wait(ctx context.Context) error {
	c.mu.RLock()
	limiter := c.limiter
	c.mu.RUnlock()
	if limiter == nil {
		return nil
	}
	return limiter.Wait(ctx)
}
