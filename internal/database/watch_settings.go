package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const (
	// SettingCD2WatchConfig stores ONLY non-sensitive CloudDrive2 watch configuration JSON.
	// The API token is stored separately in SettingCD2WatchTokenSecret so Store.Settings()
	// automatically excludes it via NOT LIKE '%\_secret'.
	SettingCD2WatchConfig      = "cd2_watch_config"
	SettingCD2WatchTokenSecret = "cd2_watch_token_secret" //nolint:gosec // G101: SQLite settings table key name, not a hardcoded secret
)

var (
	ErrLibraryWatchUnsupportedProvider = errors.New("仅本地目录书库支持开启本地实时监听")
	ErrLibraryWatchUnsupportedCrypt    = errors.New("加密书库不支持实时单目录监听，请使用定时或手动全量扫库")
)

// CD2WatchMapping maps a CloudDrive2 POSIX prefix to a target physical MangaAlpha library.
type CD2WatchMapping struct {
	CD2Prefix string `json:"cd2Prefix"`
	LibraryID string `json:"libraryId"`
}

// CD2WatchConfig holds non-secret CloudDrive2 gRPC-Web PushMessage subscription settings.
// Secret bearer token MUST NEVER be added to this struct. INVARIANT(§5.6)
type CD2WatchConfig struct {
	Enabled     bool              `json:"enabled"`
	BaseURL     string            `json:"baseUrl"`
	InsecureTLS bool              `json:"insecureTls"`
	Mappings    []CD2WatchMapping `json:"mappings"`
}

func normalizeCD2WatchConfig(cfg CD2WatchConfig) CD2WatchConfig {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cleanMappings := make([]CD2WatchMapping, 0, len(cfg.Mappings))
	seen := make(map[string]struct{}, len(cfg.Mappings))
	for _, m := range cfg.Mappings {
		prefix := normalizeCD2Prefix(m.CD2Prefix)
		libID := strings.TrimSpace(m.LibraryID)
		if prefix == "" || libID == "" {
			continue
		}
		key := prefix + "\x00" + libID
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleanMappings = append(cleanMappings, CD2WatchMapping{
			CD2Prefix: prefix,
			LibraryID: libID,
		})
	}
	cfg.Mappings = cleanMappings
	return cfg
}

func normalizeCD2Prefix(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	cleaned := path.Clean(s)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

// GetCD2WatchConfig loads the non-secret CloudDrive2 watcher configuration.
func (s *Store) GetCD2WatchConfig(ctx context.Context) (CD2WatchConfig, error) {
	raw, err := s.GetSetting(ctx, SettingCD2WatchConfig)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return CD2WatchConfig{Mappings: []CD2WatchMapping{}}, nil
		}
		return CD2WatchConfig{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return CD2WatchConfig{Mappings: []CD2WatchMapping{}}, nil
	}
	var cfg CD2WatchConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return CD2WatchConfig{}, err
	}
	if cfg.Mappings == nil {
		cfg.Mappings = []CD2WatchMapping{}
	}
	return normalizeCD2WatchConfig(cfg), nil
}

// GetCD2WatchToken loads the CloudDrive2 bearer token from its isolated secret setting key.
func (s *Store) GetCD2WatchToken(ctx context.Context) (string, error) {
	raw, err := s.GetSetting(ctx, SettingCD2WatchTokenSecret)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(raw), nil
}

// HasCD2WatchToken reports whether a non-empty CloudDrive2 bearer token is stored.
func (s *Store) HasCD2WatchToken(ctx context.Context) (bool, error) {
	tok, err := s.GetCD2WatchToken(ctx)
	if err != nil {
		return false, err
	}
	return tok != "", nil
}

// SaveCD2WatchConfig atomically persists non-secret config to cd2_watch_config and,
// when requested, updates or clears cd2_watch_token_secret. Leaving token nil/empty
// without clearToken preserves any previously saved token.
func (s *Store) SaveCD2WatchConfig(ctx context.Context, cfg CD2WatchConfig, token *string, clearToken bool) (CD2WatchConfig, error) {
	norm := normalizeCD2WatchConfig(cfg)
	encoded, err := json.Marshal(norm)
	if err != nil {
		return CD2WatchConfig{}, err
	}
	now := nowText()
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := upsertSetting(ctx, tx, SettingCD2WatchConfig, string(encoded), now); err != nil {
			return err
		}
		if clearToken {
			if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, SettingCD2WatchTokenSecret); err != nil {
				return err
			}
			return nil
		}
		if token != nil && strings.TrimSpace(*token) != "" {
			if err := upsertSetting(ctx, tx, SettingCD2WatchTokenSecret, strings.TrimSpace(*token), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return CD2WatchConfig{}, err
	}
	return norm, nil
}

// SetLibraryWatchEnabled toggles watch_enabled on a library inside a transaction.
// Only non-encrypted provider_type='local' libraries may enable watch_enabled.
func (s *Store) SetLibraryWatchEnabled(ctx context.Context, libraryID string, enabled bool) error {
	now := nowText()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var provider string
		var cryptEnabled int
		if err := tx.QueryRowContext(ctx, `SELECT provider_type, crypt_enabled FROM libraries WHERE id=?`, libraryID).Scan(&provider, &cryptEnabled); err != nil {
			return err
		}
		if enabled && !providercap.Spec(provider).SupportsLocalFSWatch {
			return ErrLibraryWatchUnsupportedProvider
		}
		if enabled && cryptEnabled != 0 {
			return ErrLibraryWatchUnsupportedCrypt
		}
		_, err := tx.ExecContext(ctx, `UPDATE libraries SET watch_enabled=?, updated_at=? WHERE id=?`, enabled, now, libraryID)
		return err
	})
}
