package database

// INVARIANT(§1.3)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const (
	PrimaryAdminUserID = "admin"
	RoleAdmin          = "admin"
	RoleUser           = "user"
)

var (
	ErrDuplicateUsername         = errors.New("username already exists")
	ErrCannotModifyAdmin         = errors.New("primary administrator cannot be disabled or deleted")
	ErrUserDisabled              = errors.New("user account is disabled")
	ErrNSFWNotAllowed            = errors.New("NSFW access is not granted for this user")
	ErrAdminOnlyLibraryForbidden = errors.New("admin-only remote mount libraries cannot be assigned to non-admin users")
	ErrLibraryNotMountable       = errors.New("only physical libraries can be granted downstream mount access")
)

type User struct {
	ID                  string   `json:"id"`
	Username            string   `json:"username"`
	Role                string   `json:"role"` // "admin" | "user"
	Enabled             bool     `json:"enabled"`
	AllLibraries        bool     `json:"allLibraries"`
	AllowedLibraryIDs   []string `json:"allowedLibraryIds"`
	HiddenLibraryIDs    []string `json:"hiddenLibraryIds"`
	MountableLibraryIDs []string `json:"mountableLibraryIds"`
	AdminOnlyLibraryIDs []string `json:"-"`
	AllowNSFW           bool     `json:"allowNsfw"`
	ShowNSFW            bool     `json:"showNsfw"`
	CreatedAt           string   `json:"createdAt"`
	UpdatedAt           string   `json:"updatedAt"`
	SessionCount        int      `json:"sessionCount,omitempty"`
	APIKeyCount         int      `json:"apiKeyCount,omitempty"`
}

func (u User) IsAdmin() bool {
	return strings.EqualFold(u.Role, RoleAdmin)
}

func (u User) EffectiveShowNSFW() bool {
	return u.AllowNSFW && u.ShowNSFW
}

func (u User) Scope() UserScope {
	libs := cleanStringSliceCaseSensitive(u.AllowedLibraryIDs)
	slices.Sort(libs)
	allowedSet := make(map[string]bool, len(libs))
	for _, id := range libs {
		allowedSet[id] = true
	}
	hiddenSet := make(map[string]struct{}, len(u.HiddenLibraryIDs))
	for _, id := range u.HiddenLibraryIDs {
		hiddenSet[id] = struct{}{}
	}
	mountLibs := cleanStringSliceCaseSensitive(u.MountableLibraryIDs)
	slices.Sort(mountLibs)
	mountableSet := make(map[string]bool, len(mountLibs))
	for _, id := range mountLibs {
		mountableSet[id] = true
	}
	adminOnlyLibs := cleanStringSliceCaseSensitive(u.AdminOnlyLibraryIDs)
	slices.Sort(adminOnlyLibs)
	var adminOnlySet map[string]bool
	if len(adminOnlyLibs) > 0 {
		adminOnlySet = make(map[string]bool, len(adminOnlyLibs))
		for _, id := range adminOnlyLibs {
			adminOnlySet[id] = true
		}
	}
	return UserScope{
		UserID:              u.ID,
		Username:            u.Username,
		IsAdmin:             u.IsAdmin(),
		AllowNSFW:           u.AllowNSFW,
		ShowNSFW:            u.ShowNSFW,
		AllLibraries:        u.AllLibraries || u.IsAdmin(),
		AllowedLibraryIDs:   libs,
		HiddenLibraries:     hiddenSet,
		MountableLibraryIDs: mountLibs,
		AdminOnlyLibraryIDs: adminOnlyLibs,
		allowedSet:          allowedSet,
		mountableSet:        mountableSet,
		adminOnlySet:        adminOnlySet,
	}
}

type UserScope struct {
	UserID              string
	Username            string
	IsAdmin             bool
	AllowNSFW           bool
	ShowNSFW            bool
	AllLibraries        bool
	AllowedLibraryIDs   []string
	HiddenLibraries     map[string]struct{}
	MountableLibraryIDs []string
	AdminOnlyLibraryIDs []string
	allowedSet          map[string]bool
	mountableSet        map[string]bool
	adminOnlySet        map[string]bool
}

func (sc UserScope) EffectiveShowNSFW() bool {
	return sc.AllowNSFW && sc.ShowNSFW
}

func (sc UserScope) AllowsLibrary(libraryID string) bool {
	if sc.IsAdmin {
		return true
	}
	if sc.adminOnlySet != nil && sc.adminOnlySet[libraryID] {
		return false
	}
	if len(sc.AdminOnlyLibraryIDs) > 0 && slices.Contains(sc.AdminOnlyLibraryIDs, libraryID) {
		return false
	}
	if sc.AllLibraries {
		return true
	}
	if sc.allowedSet != nil {
		return sc.allowedSet[libraryID]
	}
	return slices.Contains(sc.AllowedLibraryIDs, libraryID)
}

// AllowsLibraryWithProvider enforces both user library authorization and
// providercap.Capabilities.AdminOnlyVisibility (blocking remote_ma for non-admins even when AllLibraries=true).
func (sc UserScope) AllowsLibraryWithProvider(libraryID, providerType string) bool {
	if !sc.IsAdmin && providercap.Spec(providerType).AdminOnlyVisibility {
		return false
	}
	return sc.AllowsLibrary(libraryID)
}

func (sc UserScope) DisplaysLibrary(libraryID string) bool {
	_, hidden := sc.HiddenLibraries[libraryID]
	return sc.AllowsLibrary(libraryID) && !hidden
}

// DisplaysLibraryWithProvider enforces AllowsLibraryWithProvider plus personal hidden-library filtering.
func (sc UserScope) DisplaysLibraryWithProvider(libraryID, providerType string) bool {
	if !sc.IsAdmin && providercap.Spec(providerType).AdminOnlyVisibility {
		return false
	}
	return sc.DisplaysLibrary(libraryID)
}

// FilterLibraries returns the subset of libs visible to sc, enforcing AdminOnlyVisibility
// and optional personal hidden-library filtering.
func (sc UserScope) FilterLibraries(libs []Library, includeHidden bool) []Library {
	out := make([]Library, 0, len(libs))
	for _, lib := range libs {
		if includeHidden {
			if !sc.AllowsLibraryWithProvider(lib.ID, lib.ProviderType) {
				continue
			}
		} else {
			if !sc.DisplaysLibraryWithProvider(lib.ID, lib.ProviderType) {
				continue
			}
		}
		out = append(out, lib)
	}
	return out
}

// CanMountLibrary reports whether the user is explicitly authorized to expose libraryID
// to downstream MangaAlpha remote mounts. Admins are always allowed; normal users fail closed
// unless they both have library access and explicit can_mount=1 authorization.
func (sc UserScope) CanMountLibrary(libraryID string) bool {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return false
	}
	if sc.IsAdmin {
		return true
	}
	if !sc.AllowsLibrary(libraryID) {
		return false
	}
	if sc.mountableSet != nil {
		return sc.mountableSet[libraryID]
	}
	return slices.Contains(sc.MountableLibraryIDs, libraryID)
}

func (sc UserScope) VisibilityKey() string {
	nsfwFlag := "0"
	if sc.EffectiveShowNSFW() {
		nsfwFlag = "1"
	}
	var authorized string
	switch {
	case sc.IsAdmin:
		authorized = "all"
	case sc.AllLibraries:
		// Separate non-admin all_libraries=1 cache buckets from admin so admin-only
		// remote_ma libraries never leak across shared shelf caches (INVARIANT §1.3).
		authorized = "user_all"
	default:
		authorized = "none"
		if len(sc.AllowedLibraryIDs) > 0 {
			allowed := cleanStringSliceCaseSensitive(sc.AllowedLibraryIDs)
			slices.Sort(allowed)
			authorized = "libs:" + libraryIDsCacheHash(allowed)
		}
	}
	key := authorized + ":" + nsfwFlag
	if len(sc.HiddenLibraries) > 0 {
		key += ":hidden:" + libraryIDsCacheHash(slices.Sorted(maps.Keys(sc.HiddenLibraries)))
	}
	return key
}

func libraryIDsCacheHash(ids []string) string {
	encoded, _ := json.Marshal(ids)
	return sha256Hex(string(encoded))
}

type userScopeContextKey struct{}

func WithUserScope(ctx context.Context, scope UserScope) context.Context {
	if scope.UserID == "" {
		scope.UserID = PrimaryAdminUserID
	}
	if !scope.AllLibraries && !scope.IsAdmin && scope.allowedSet == nil && len(scope.AllowedLibraryIDs) > 0 {
		libs := cleanStringSliceCaseSensitive(scope.AllowedLibraryIDs)
		slices.Sort(libs)
		scope.AllowedLibraryIDs = libs
		scope.allowedSet = make(map[string]bool, len(libs))
		for _, id := range libs {
			scope.allowedSet[id] = true
		}
	}
	if !scope.IsAdmin && scope.mountableSet == nil && len(scope.MountableLibraryIDs) > 0 {
		mountLibs := cleanStringSliceCaseSensitive(scope.MountableLibraryIDs)
		slices.Sort(mountLibs)
		scope.MountableLibraryIDs = mountLibs
		scope.mountableSet = make(map[string]bool, len(mountLibs))
		for _, id := range mountLibs {
			scope.mountableSet[id] = true
		}
	}
	if !scope.IsAdmin && scope.adminOnlySet == nil && len(scope.AdminOnlyLibraryIDs) > 0 {
		adminOnly := cleanStringSliceCaseSensitive(scope.AdminOnlyLibraryIDs)
		slices.Sort(adminOnly)
		scope.AdminOnlyLibraryIDs = adminOnly
		scope.adminOnlySet = make(map[string]bool, len(adminOnly))
		for _, id := range adminOnly {
			scope.adminOnlySet[id] = true
		}
	}
	return context.WithValue(ctx, userScopeContextKey{}, scope)
}

func WithUserID(ctx context.Context, userID string) context.Context {
	if sc, ok := UserScopeFromContext(ctx); ok {
		sc.UserID = normalizeUserID(userID)
		return context.WithValue(ctx, userScopeContextKey{}, sc)
	}
	return WithUserScope(ctx, UserScope{
		UserID:       normalizeUserID(userID),
		IsAdmin:      userID == "" || userID == PrimaryAdminUserID,
		AllLibraries: true,
		AllowNSFW:    true,
	})
}

func UserScopeFromContext(ctx context.Context) (UserScope, bool) {
	if ctx == nil {
		return UserScope{}, false
	}
	sc, ok := ctx.Value(userScopeContextKey{}).(UserScope)
	return sc, ok
}

func UserIDFromContext(ctx context.Context) string {
	if sc, ok := UserScopeFromContext(ctx); ok && strings.TrimSpace(sc.UserID) != "" {
		return sc.UserID
	}
	return PrimaryAdminUserID
}

func normalizeUserID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return PrimaryAdminUserID
	}
	return id
}

func newUserID() (string, error) {
	return "u_" + id.NewTSID(), nil
}

// VisibilityCacheKey returns a cache-key fragment representing the effective library + NSFW
// visibility of ctx (so users with identical visibility can safely share catalog caches).
func (s *Store) VisibilityCacheKey(ctx context.Context) string {
	if sc, ok := UserScopeFromContext(ctx); ok {
		return sc.VisibilityKey()
	}
	if s.ShowNSFW(ctx) {
		return "all:1"
	}
	return "all:0"
}

func (s *Store) loadAdminOnlyLibraryIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, provider_type FROM libraries WHERE provider_type<>'' ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var lid, provider string
		if err := rows.Scan(&lid, &provider); err != nil {
			return nil, err
		}
		if providercap.Spec(normalizeScannedProvider(provider)).AdminOnlyVisibility {
			out = append(out, lid)
		}
	}
	return out, rows.Err()
}

func (s *Store) loadUserLibraryAccess(ctx context.Context, userID string, allLibraries bool) ([]string, []string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT a.library_id, a.can_mount, coalesce(l.provider_type, '')
FROM user_library_access a
LEFT JOIN libraries l ON l.id = a.library_id
WHERE a.user_id=?
ORDER BY a.library_id ASC`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	allowed := make([]string, 0)
	mountable := make([]string, 0)
	for rows.Next() {
		var (
			lid          string
			canMount     int
			providerType string
		)
		if err := rows.Scan(&lid, &canMount, &providerType); err != nil {
			return nil, nil, err
		}
		caps := providercap.Spec(normalizeScannedProvider(providerType))
		if caps.AdminOnlyVisibility {
			continue
		}
		if !allLibraries {
			allowed = append(allowed, lid)
		}
		if canMount != 0 && caps.AllowedInDownstreamMountExport {
			mountable = append(mountable, lid)
		}
	}
	return allowed, mountable, rows.Err()
}

func loadUserHiddenLibraryIDs(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, userID string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
SELECT h.library_id, coalesce(u.role, ''), coalesce(l.provider_type, '')
FROM user_hidden_libraries h
LEFT JOIN users u ON u.id = h.user_id
LEFT JOIN libraries l ON l.id = h.library_id
WHERE h.user_id=?
ORDER BY h.library_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id, role, providerType string
		if err := rows.Scan(&id, &role, &providerType); err != nil {
			return nil, err
		}
		if !strings.EqualFold(role, RoleAdmin) && providercap.Spec(normalizeScannedProvider(providerType)).AdminOnlyVisibility {
			continue
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	var (
		u            User
		enabledInt   int
		allLibsInt   int
		allowNSFWInt int
		showNSFWInt  int
	)
	err := s.db.QueryRowContext(ctx, `
SELECT id,username,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at
FROM users WHERE id=?`, strings.TrimSpace(id)).Scan(
		&u.ID, &u.Username, &u.Role, &enabledInt, &allLibsInt, &allowNSFWInt, &showNSFWInt,
		&u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return User{}, err
	}
	u.Enabled = enabledInt != 0
	u.AllLibraries = allLibsInt != 0 || u.IsAdmin()
	u.AllowNSFW = allowNSFWInt != 0 || u.IsAdmin()
	u.ShowNSFW = showNSFWInt != 0 && u.AllowNSFW
	u.AllowedLibraryIDs = []string{}
	u.MountableLibraryIDs = []string{}
	if !u.IsAdmin() {
		allowed, mountable, err := s.loadUserLibraryAccess(ctx, u.ID, u.AllLibraries)
		if err != nil {
			return User{}, err
		}
		u.AllowedLibraryIDs = allowed
		u.MountableLibraryIDs = mountable
		adminOnly, err := s.loadAdminOnlyLibraryIDs(ctx)
		if err != nil {
			return User{}, err
		}
		u.AdminOnlyLibraryIDs = adminOnly
	}
	u.HiddenLibraryIDs, err = loadUserHiddenLibraryIDs(ctx, s.db, u.ID)
	if err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Store) UserByUsername(ctx context.Context, username string) (User, string, error) {
	var (
		u            User
		passwordHash string
		enabledInt   int
		allLibsInt   int
		allowNSFWInt int
		showNSFWInt  int
	)
	err := s.db.QueryRowContext(ctx, `
SELECT id,username,password_hash,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at
FROM users WHERE username=? COLLATE NOCASE`, strings.TrimSpace(username)).Scan(
		&u.ID, &u.Username, &passwordHash, &u.Role, &enabledInt, &allLibsInt, &allowNSFWInt, &showNSFWInt,
		&u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return User{}, "", err
	}
	u.Enabled = enabledInt != 0
	u.AllLibraries = allLibsInt != 0 || u.IsAdmin()
	u.AllowNSFW = allowNSFWInt != 0 || u.IsAdmin()
	u.ShowNSFW = showNSFWInt != 0 && u.AllowNSFW
	u.AllowedLibraryIDs = []string{}
	u.MountableLibraryIDs = []string{}
	if !u.IsAdmin() {
		allowed, mountable, err := s.loadUserLibraryAccess(ctx, u.ID, u.AllLibraries)
		if err != nil {
			return User{}, "", err
		}
		u.AllowedLibraryIDs = allowed
		u.MountableLibraryIDs = mountable
		adminOnly, err := s.loadAdminOnlyLibraryIDs(ctx)
		if err != nil {
			return User{}, "", err
		}
		u.AdminOnlyLibraryIDs = adminOnly
	}
	u.HiddenLibraryIDs, err = loadUserHiddenLibraryIDs(ctx, s.db, u.ID)
	if err != nil {
		return User{}, "", err
	}
	return u, passwordHash, nil
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT u.id,u.username,u.role,u.enabled,u.all_libraries,u.allow_nsfw,u.show_nsfw,u.created_at,u.updated_at,
 (SELECT count(*) FROM auth_sessions s WHERE s.user_id=u.id AND s.expires_at>?) AS sess_cnt,
 (SELECT count(*) FROM auth_api_keys k WHERE k.user_id=u.id) AS key_cnt
FROM users u
ORDER BY CASE WHEN u.role='admin' THEN 0 ELSE 1 END, u.created_at ASC, u.id ASC`, nowText())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0)
	byID := make(map[string]int)
	for rows.Next() {
		var (
			u            User
			enabledInt   int
			allLibsInt   int
			allowNSFWInt int
			showNSFWInt  int
		)
		if err := rows.Scan(
			&u.ID, &u.Username, &u.Role, &enabledInt, &allLibsInt, &allowNSFWInt, &showNSFWInt,
			&u.CreatedAt, &u.UpdatedAt, &u.SessionCount, &u.APIKeyCount,
		); err != nil {
			return nil, err
		}
		u.Enabled = enabledInt != 0
		u.AllLibraries = allLibsInt != 0 || u.IsAdmin()
		u.AllowNSFW = allowNSFWInt != 0 || u.IsAdmin()
		u.ShowNSFW = showNSFWInt != 0 && u.AllowNSFW
		u.AllowedLibraryIDs = []string{}
		u.HiddenLibraryIDs = []string{}
		u.MountableLibraryIDs = []string{}
		byID[u.ID] = len(out)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	aRows, err := s.db.QueryContext(ctx, `
SELECT a.user_id, a.library_id, a.can_mount, 0 AS hidden, coalesce(l.provider_type, '')
FROM user_library_access a
LEFT JOIN libraries l ON l.id = a.library_id
UNION ALL
SELECT h.user_id, h.library_id, 0, 1, coalesce(l.provider_type, '')
FROM user_hidden_libraries h
LEFT JOIN libraries l ON l.id = h.library_id
ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer aRows.Close()
	for aRows.Next() {
		var uid, lid, providerType string
		var canMount int
		var hidden bool
		if err := aRows.Scan(&uid, &lid, &canMount, &hidden, &providerType); err != nil {
			return nil, err
		}
		if idx, ok := byID[uid]; ok {
			caps := providercap.Spec(normalizeScannedProvider(providerType))
			if hidden {
				if !out[idx].IsAdmin() && caps.AdminOnlyVisibility {
					continue
				}
				out[idx].HiddenLibraryIDs = append(out[idx].HiddenLibraryIDs, lid)
			} else {
				if caps.AdminOnlyVisibility {
					continue
				}
				if !out[idx].AllLibraries {
					out[idx].AllowedLibraryIDs = append(out[idx].AllowedLibraryIDs, lid)
				}
				if canMount != 0 && !out[idx].IsAdmin() && caps.AllowedInDownstreamMountExport {
					out[idx].MountableLibraryIDs = append(out[idx].MountableLibraryIDs, lid)
				}
			}
		}
	}
	return out, aRows.Err()
}

type CreateUserInput struct {
	Username            string
	Password            string
	AllLibraries        bool
	AllowedLibraryIDs   []string
	MountableLibraryIDs []string
	AllowNSFW           bool
}

func (s *Store) CreateUser(ctx context.Context, in CreateUserInput) (User, error) {
	username := strings.TrimSpace(in.Username)
	if err := validateAdminUsername(username); err != nil {
		return User{}, err
	}
	if err := validateAdminPassword(in.Password); err != nil {
		return User{}, err
	}
	hash, err := hashPassword(in.Password)
	if err != nil {
		return User{}, err
	}
	id, err := newUserID()
	if err != nil {
		return User{}, err
	}
	now := nowText()
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return User{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var dup int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE username=? COLLATE NOCASE`, username).Scan(&dup); err != nil {
		return User{}, err
	}
	if dup > 0 {
		return User{}, ErrDuplicateUsername
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO users(id,username,password_hash,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at)
VALUES(?,?,?,'user',1,?,?,0,?,?)`,
		id, username, hash, boolInt(in.AllLibraries), boolInt(in.AllowNSFW), now, now,
	); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return User{}, ErrDuplicateUsername
		}
		return User{}, err
	}
	if !in.AllLibraries {
		if err := replaceUserLibraryAccessWithMountTx(ctx, tx, id, in.AllowedLibraryIDs, in.MountableLibraryIDs); err != nil {
			return User{}, err
		}
	} else if len(in.MountableLibraryIDs) > 0 {
		if err := replaceUserMountableLibrariesForAllTx(ctx, tx, id, in.MountableLibraryIDs); err != nil {
			return User{}, err
		}
	}
	if err := mtx.Commit(); err != nil {
		return User{}, err
	}
	s.clearBasicAuthCache()
	return s.UserByID(ctx, id)
}

type UpdateUserInput struct {
	Username            *string
	Enabled             *bool
	AllLibraries        *bool
	AllowedLibraryIDs   *[]string
	MountableLibraryIDs *[]string
	AllowNSFW           *bool
}

func (s *Store) UpdateUser(ctx context.Context, userID string, in UpdateUserInput) (User, error) {
	userID = strings.TrimSpace(userID)
	now := nowText()
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return User{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var cur User
	var enabledInt, allLibsInt, allowNSFWInt, showNSFWInt int
	err = tx.QueryRowContext(ctx, `
SELECT id,username,role,enabled,all_libraries,allow_nsfw,show_nsfw,created_at,updated_at
FROM users WHERE id=?`, userID).Scan(
		&cur.ID, &cur.Username, &cur.Role, &enabledInt, &allLibsInt, &allowNSFWInt, &showNSFWInt,
		&cur.CreatedAt, &cur.UpdatedAt,
	)
	if err != nil {
		return User{}, err
	}
	cur.Enabled = enabledInt != 0
	cur.AllLibraries = allLibsInt != 0
	cur.AllowNSFW = allowNSFWInt != 0
	cur.ShowNSFW = showNSFWInt != 0

	if cur.IsAdmin() {
		if in.Enabled != nil && !*in.Enabled {
			return User{}, ErrCannotModifyAdmin
		}
		if (in.AllLibraries != nil && !*in.AllLibraries) || (in.AllowNSFW != nil && !*in.AllowNSFW) {
			return User{}, ErrCannotModifyAdmin
		}
	}
	nextUsername := cur.Username
	if in.Username != nil {
		nextUsername = strings.TrimSpace(*in.Username)
		if err := validateAdminUsername(nextUsername); err != nil {
			return User{}, err
		}
	}
	nextEnabled := cur.Enabled
	if in.Enabled != nil {
		nextEnabled = *in.Enabled
	}
	nextAllLibs := cur.AllLibraries
	if in.AllLibraries != nil {
		nextAllLibs = *in.AllLibraries
	}
	nextAllowNSFW := cur.AllowNSFW
	if in.AllowNSFW != nil {
		nextAllowNSFW = *in.AllowNSFW
	}
	nextShowNSFW := cur.ShowNSFW
	if !nextAllowNSFW {
		nextShowNSFW = false
	}

	if !strings.EqualFold(nextUsername, cur.Username) {
		var dup int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM users WHERE username=? COLLATE NOCASE AND id<>?`, nextUsername, userID,
		).Scan(&dup); err != nil {
			return User{}, err
		}
		if dup > 0 {
			return User{}, ErrDuplicateUsername
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE users SET username=?,enabled=?,all_libraries=?,allow_nsfw=?,show_nsfw=?,updated_at=? WHERE id=?`,
		nextUsername, boolInt(nextEnabled), boolInt(nextAllLibs), boolInt(nextAllowNSFW), boolInt(nextShowNSFW), now, userID,
	); err != nil {
		return User{}, err
	}
	if cur.IsAdmin() && nextUsername != cur.Username {
		_, _ = tx.ExecContext(ctx, `UPDATE auth_admin SET username=?,updated_at=? WHERE id=1`, nextUsername, now)
	}
	if nextUsername != cur.Username {
		if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET username=? WHERE user_id=?`, nextUsername, userID); err != nil {
			return User{}, err
		}
	}
	if !nextEnabled {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id=?`, userID); err != nil {
			return User{}, err
		}
	}
	if !cur.IsAdmin() {
		switch {
		case nextAllLibs:
			if in.MountableLibraryIDs != nil {
				if err := replaceUserMountableLibrariesForAllTx(ctx, tx, userID, *in.MountableLibraryIDs); err != nil {
					return User{}, err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=? AND can_mount=0`, userID); err != nil {
					return User{}, err
				}
			}
		case in.AllowedLibraryIDs != nil:
			var mountIDs []string
			if in.MountableLibraryIDs != nil {
				mountIDs = *in.MountableLibraryIDs
			} else {
				mountIDs, err = loadUserMountableLibraryIDsTx(ctx, tx, userID)
				if err != nil {
					return User{}, err
				}
			}
			if err := replaceUserLibraryAccessWithMountTx(ctx, tx, userID, *in.AllowedLibraryIDs, mountIDs); err != nil {
				return User{}, err
			}
		case in.MountableLibraryIDs != nil:
			if cur.AllLibraries {
				if _, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=?`, userID); err != nil {
					return User{}, err
				}
			} else if err := updateUserExistingLibraryMountFlagsTx(ctx, tx, userID, *in.MountableLibraryIDs); err != nil {
				return User{}, err
			}
		case cur.AllLibraries:
			if _, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=?`, userID); err != nil {
				return User{}, err
			}
		}
	}
	if !nextAllLibs && !cur.IsAdmin() {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM user_hidden_libraries
WHERE user_id=? AND library_id NOT IN (SELECT library_id FROM user_library_access WHERE user_id=?)`, userID, userID); err != nil {
			return User{}, err
		}
	}
	if err := mtx.Commit(); err != nil {
		return User{}, err
	}
	s.clearBasicAuthCache()
	return s.UserByID(ctx, userID)
}

func (s *Store) ResetUserPassword(ctx context.Context, userID, newPassword string) error {
	userID = strings.TrimSpace(userID)
	if err := validateAdminPassword(newPassword); err != nil {
		return err
	}
	cur, err := s.UserByID(ctx, userID)
	if err != nil {
		return err
	}
	if cur.IsAdmin() {
		return ErrCannotModifyAdmin
	}
	hash, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	now := nowText()
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash=?,updated_at=? WHERE id=? AND role<>?`, hash, now, userID, RoleAdmin)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id=?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_api_keys WHERE user_id=?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_client_connections WHERE user_id=?`, userID); err != nil {
		return err
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	s.clearBasicAuthCache()
	return nil
}

func (s *Store) SetUserShowNSFW(ctx context.Context, userID string, show bool) (bool, error) {
	prefs, err := s.SetUserPreferences(ctx, userID, &show, nil)
	return prefs.ShowNSFW, err
}

func (s *Store) SetUserHiddenLibraries(ctx context.Context, userID string, hiddenIDs []string) ([]string, error) {
	prefs, err := s.SetUserPreferences(ctx, userID, nil, &hiddenIDs)
	return prefs.HiddenLibraryIDs, err
}

type UserPreferences struct {
	AllowNSFW        bool     `json:"allowNsfw"`
	ShowNSFW         bool     `json:"showNsfw"`
	HiddenLibraryIDs []string `json:"hiddenLibraryIds"`
	LowBandwidthMode *bool    `json:"lowBandwidthMode,omitempty"`
}

// SetUserPreferences applies the supplied preferences together and returns their effective values.
func (s *Store) SetUserPreferences(ctx context.Context, userID string, show *bool, hiddenIDs *[]string) (UserPreferences, error) {
	return s.UpdateUserPreferences(ctx, userID, show, hiddenIDs, nil, false)
}

func (s *Store) UpdateUserPreferences(ctx context.Context, userID string, show *bool, hiddenIDs *[]string, lowBandwidth *bool, clearLowBandwidth bool) (UserPreferences, error) {
	userID = normalizeUserID(userID)
	if show == nil && hiddenIDs == nil && lowBandwidth == nil && !clearLowBandwidth {
		u, err := s.UserByID(ctx, userID)
		if err != nil {
			return UserPreferences{}, err
		}
		mode, _, err := s.UserLowBandwidth(ctx, userID)
		return UserPreferences{AllowNSFW: u.AllowNSFW, ShowNSFW: u.ShowNSFW, HiddenLibraryIDs: u.HiddenLibraryIDs, LowBandwidthMode: mode}, err
	}
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return UserPreferences{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var prefs UserPreferences
	if err := tx.QueryRowContext(ctx, `
SELECT (allow_nsfw<>0 OR role=? COLLATE NOCASE), show_nsfw, low_bandwidth_mode FROM users WHERE id=?`, RoleAdmin, userID).
		Scan(&prefs.AllowNSFW, &prefs.ShowNSFW, &prefs.LowBandwidthMode); err != nil {
		return UserPreferences{}, err
	}
	prefs.ShowNSFW = prefs.AllowNSFW && prefs.ShowNSFW
	now := nowText()
	if show != nil {
		if *show && !prefs.AllowNSFW {
			return UserPreferences{}, ErrNSFWNotAllowed
		}
		if err := setUserShowNSFWTx(ctx, tx, userID, *show, now); err != nil {
			return UserPreferences{}, err
		}
		prefs.ShowNSFW = *show
	}
	if hiddenIDs != nil {
		if err := replaceUserHiddenLibrariesTx(ctx, tx, userID, *hiddenIDs, now); err != nil {
			return UserPreferences{}, err
		}
	}
	if clearLowBandwidth || lowBandwidth != nil {
		if clearLowBandwidth {
			lowBandwidth = nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET low_bandwidth_mode=?,updated_at=? WHERE id=?`, lowBandwidth, now, userID); err != nil {
			return UserPreferences{}, err
		}
		prefs.LowBandwidthMode = lowBandwidth
	}
	prefs.HiddenLibraryIDs, err = loadUserHiddenLibraryIDs(ctx, tx, userID)
	if err != nil {
		return UserPreferences{}, err
	}
	if err := mtx.Commit(); err != nil {
		return UserPreferences{}, err
	}
	return prefs, nil
}

func setUserShowNSFWTx(ctx context.Context, tx *sql.Tx, userID string, show bool, now string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET show_nsfw=?,updated_at=? WHERE id=?`, boolInt(show), now, userID); err != nil {
		return err
	}
	if userID == PrimaryAdminUserID {
		return upsertSetting(ctx, tx, "show_nsfw", strconv.FormatBool(show), now)
	}
	return nil
}

func replaceUserHiddenLibrariesTx(ctx context.Context, tx *sql.Tx, userID string, hiddenIDs []string, now string) error {
	current, err := func() ([]string, error) {
		rawCurrentRows, err := tx.QueryContext(ctx, `SELECT library_id FROM user_hidden_libraries WHERE user_id=? ORDER BY library_id`, userID)
		if err != nil {
			return nil, err
		}
		defer rawCurrentRows.Close()
		out := make([]string, 0)
		for rawCurrentRows.Next() {
			var lid string
			if err := rawCurrentRows.Scan(&lid); err != nil {
				return nil, err
			}
			out = append(out, lid)
		}
		return out, rawCurrentRows.Err()
	}()
	if err != nil {
		return err
	}

	ids, _ := json.Marshal(cleanStringSliceCaseSensitive(hiddenIDs))
	rows, err := tx.QueryContext(ctx, `
SELECT u.role, l.id, coalesce(l.provider_type, '')
FROM users u
CROSS JOIN json_each(?) ids
CROSS JOIN libraries l ON l.id=ids.value
WHERE u.id=? AND (u.role=? COLLATE NOCASE OR u.all_libraries<>0 OR EXISTS (
  SELECT 1 FROM user_library_access a WHERE a.user_id=u.id AND a.library_id=l.id
))
ORDER BY l.id`, string(ids), userID, RoleAdmin)
	if err != nil {
		return err
	}
	defer rows.Close()
	target := make([]string, 0)
	for rows.Next() {
		var role, lid, prov string
		if err := rows.Scan(&role, &lid, &prov); err != nil {
			return err
		}
		if !strings.EqualFold(role, RoleAdmin) && providercap.Spec(normalizeScannedProvider(prov)).AdminOnlyVisibility {
			continue
		}
		target = append(target, lid)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	if slices.Equal(current, target) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_hidden_libraries WHERE user_id=?`, userID); err != nil {
		return err
	}
	if len(target) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO user_hidden_libraries(user_id, library_id, created_at) VALUES(?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, lid := range target {
		if _, err := stmt.ExecContext(ctx, userID, lid, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) KickUserSessions(ctx context.Context, userID string) (int64, error) {
	trimmed := strings.TrimSpace(userID)
	res, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id=?`, trimmed)
	if err != nil {
		return 0, err
	}
	s.clearBasicIssuedSessionsForUser(trimmed)
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) DeleteUser(ctx context.Context, userID string) error {
	userID = strings.TrimSpace(userID)
	cur, err := s.UserByID(ctx, userID)
	if err != nil {
		return err
	}
	if cur.IsAdmin() || userID == PrimaryAdminUserID {
		return ErrCannotModifyAdmin
	}
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	stmts := []string{
		`DELETE FROM auth_sessions WHERE user_id=?`, `DELETE FROM auth_api_keys WHERE user_id=?`,
		`DELETE FROM auth_client_connections WHERE user_id=?`, `DELETE FROM book_read_progress WHERE user_id=?`,
		`DELETE FROM book_page_progress WHERE user_id=?`, `DELETE FROM book_read_progress_tombstones WHERE user_id=?`, `DELETE FROM virtual_chapter_progress WHERE user_id=?`, `DELETE FROM virtual_chapter_progress_tombstones WHERE user_id=?`, `DELETE FROM virtual_chapter_progress_write_order WHERE user_id=?`,
		`DELETE FROM collections WHERE user_id=?`, `DELETE FROM readlists WHERE user_id=?`,
		`DELETE FROM client_settings WHERE user_id=?`, `DELETE FROM bangumi_tracker_records WHERE user_id=?`,
		`DELETE FROM user_bangumi_trackers WHERE user_id=?`, `DELETE FROM user_library_access WHERE user_id=?`,
		`DELETE FROM users WHERE id=?`,
	}
	orphanFavAssets, err := deleteUserPageFavoritesTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt, userID); err != nil {
			return err
		}
	}
	if err := mtx.Commit(); err != nil {
		return err
	}
	s.runPageFavoriteAssetCleanup(orphanFavAssets)
	s.clearBasicAuthCache()
	return nil
}

// SetUserLibraryAccessWithMount atomically updates a non-admin user's allowed libraries
// and per-library can_mount authorizations. For restricted users (all_libraries=0),
// can_mount=1 is only granted for libraries present in allowedLibraryIDs (fail-closed).
func (s *Store) SetUserLibraryAccessWithMount(ctx context.Context, userID string, allowedLibraryIDs, mountableLibraryIDs []string) (User, error) {
	userID = strings.TrimSpace(userID)
	mtx, err := s.beginTx(ctx)
	if err != nil {
		return User{}, err
	}
	defer mtx.Rollback()
	tx := mtx.tx

	var role string
	var allLibsInt int
	if err := tx.QueryRowContext(ctx, `SELECT role, all_libraries FROM users WHERE id=?`, userID).Scan(&role, &allLibsInt); err != nil {
		return User{}, err
	}
	if strings.EqualFold(role, RoleAdmin) {
		return User{}, ErrCannotModifyAdmin
	}
	if allLibsInt != 0 {
		if err := replaceUserMountableLibrariesForAllTx(ctx, tx, userID, mountableLibraryIDs); err != nil {
			return User{}, err
		}
	} else {
		if err := replaceUserLibraryAccessWithMountTx(ctx, tx, userID, allowedLibraryIDs, mountableLibraryIDs); err != nil {
			return User{}, err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM user_hidden_libraries
WHERE user_id=? AND library_id NOT IN (SELECT library_id FROM user_library_access WHERE user_id=?)`, userID, userID); err != nil {
			return User{}, err
		}
	}
	if err := mtx.Commit(); err != nil {
		return User{}, err
	}
	s.clearBasicAuthCache()
	return s.UserByID(ctx, userID)
}

// SetUserLibraryCanMount toggles can_mount for a single user/library pair.
// For restricted users (all_libraries=0), enabling can_mount requires existing access to libraryID.
func (s *Store) SetUserLibraryCanMount(ctx context.Context, userID, libraryID string, canMount bool) error {
	userID = strings.TrimSpace(userID)
	resolvedLibID := strings.TrimSpace(libraryID)
	if res, err := s.ResolveLibraryID(ctx, resolvedLibID); err == nil && res != "" {
		resolvedLibID = res
	}
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var role string
		var allLibsInt int
		if err := tx.QueryRowContext(ctx, `SELECT role, all_libraries FROM users WHERE id=?`, userID).Scan(&role, &allLibsInt); err != nil {
			return err
		}
		if strings.EqualFold(role, RoleAdmin) {
			return nil
		}
		var providerType string
		if err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, resolvedLibID).Scan(&providerType); err != nil {
			return err
		}
		caps := providercap.Spec(normalizeScannedProvider(providerType))
		if caps.AdminOnlyVisibility {
			return ErrAdminOnlyLibraryForbidden
		}
		if canMount && !caps.AllowedInDownstreamMountExport {
			return ErrLibraryNotMountable
		}
		if allLibsInt != 0 {
			if canMount {
				_, err := tx.ExecContext(ctx, `
INSERT INTO user_library_access(user_id,library_id,can_mount) VALUES(?,?,1)
ON CONFLICT(user_id,library_id) DO UPDATE SET can_mount=1`, userID, resolvedLibID)
				return err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=? AND library_id=?`, userID, resolvedLibID)
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE user_library_access SET can_mount=? WHERE user_id=? AND library_id=?`,
			boolInt(canMount), userID, resolvedLibID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 && canMount {
			return sql.ErrNoRows
		}
		return nil
	}); err != nil {
		return err
	}
	s.clearBasicAuthCache()
	return nil
}

func loadUserMountableLibraryIDsTx(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT a.library_id, coalesce(l.provider_type, '')
FROM user_library_access a
JOIN libraries l ON l.id = a.library_id
WHERE a.user_id=? AND a.can_mount<>0`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var lid, prov string
		if err := rows.Scan(&lid, &prov); err != nil {
			return nil, err
		}
		if !providercap.Spec(normalizeScannedProvider(prov)).AllowedInDownstreamMountExport {
			continue
		}
		out = append(out, lid)
	}
	return out, rows.Err()
}

func replaceUserLibraryAccessWithMountTx(ctx context.Context, tx *sql.Tx, userID string, libraryIDs, mountableIDs []string) error {
	cleanAllowed := cleanStringSliceCaseSensitive(libraryIDs)
	cleanMount := cleanStringSliceCaseSensitive(mountableIDs)
	mountSet := make(map[string]bool, len(cleanMount))
	for _, lid := range cleanMount {
		mountSet[lid] = true
		var prov string
		if err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, lid).Scan(&prov); err == nil {
			caps := providercap.Spec(normalizeScannedProvider(prov))
			if caps.AdminOnlyVisibility {
				return ErrAdminOnlyLibraryForbidden
			}
			if !caps.AllowedInDownstreamMountExport {
				return ErrLibraryNotMountable
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	validAllowed := make([]string, 0, len(cleanAllowed))
	for _, lid := range cleanAllowed {
		var prov string
		if err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, lid).Scan(&prov); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		if providercap.Spec(normalizeScannedProvider(prov)).AdminOnlyVisibility {
			return ErrAdminOnlyLibraryForbidden
		}
		validAllowed = append(validAllowed, lid)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, lid := range validAllowed {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO user_library_access(user_id,library_id,can_mount) VALUES(?,?,?)`,
			userID, lid, boolInt(mountSet[lid])); err != nil {
			return err
		}
	}
	return nil
}

func replaceUserMountableLibrariesForAllTx(ctx context.Context, tx *sql.Tx, userID string, mountableIDs []string) error {
	cleanMount := cleanStringSliceCaseSensitive(mountableIDs)
	validMount := make([]string, 0, len(cleanMount))
	for _, lid := range cleanMount {
		var prov string
		if err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, lid).Scan(&prov); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		caps := providercap.Spec(normalizeScannedProvider(prov))
		if caps.AdminOnlyVisibility {
			return ErrAdminOnlyLibraryForbidden
		}
		if !caps.AllowedInDownstreamMountExport {
			return ErrLibraryNotMountable
		}
		validMount = append(validMount, lid)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, lid := range validMount {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO user_library_access(user_id,library_id,can_mount) VALUES(?,?,1)`,
			userID, lid); err != nil {
			return err
		}
	}
	return nil
}

func updateUserExistingLibraryMountFlagsTx(ctx context.Context, tx *sql.Tx, userID string, mountableIDs []string) error {
	cleanMount := cleanStringSliceCaseSensitive(mountableIDs)
	for _, lid := range cleanMount {
		var prov string
		if err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, lid).Scan(&prov); err == nil {
			caps := providercap.Spec(normalizeScannedProvider(prov))
			if caps.AdminOnlyVisibility {
				return ErrAdminOnlyLibraryForbidden
			}
			if !caps.AllowedInDownstreamMountExport {
				return ErrLibraryNotMountable
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE user_library_access SET can_mount=0 WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, lid := range cleanMount {
		if _, err := tx.ExecContext(ctx, `UPDATE user_library_access SET can_mount=1 WHERE user_id=? AND library_id=?`, userID, lid); err != nil {
			return err
		}
	}
	return nil
}

// LibraryMountAccessSummary reports delegated non-admin users who can browse and/or
// downstream-mount a physical library (reverse read-only projection of User Management).
type LibraryMountAccessSummary struct {
	Viewers  []string `json:"viewers"`
	Mounters []string `json:"mounters"`
}

// LibraryMountAccessSummaries computes read-only view/mount user lists for all eligible
// top-level physical libraries in a single batch SQL query (zero N+1).
func (s *Store) LibraryMountAccessSummaries(ctx context.Context, libs []Library) (map[string]LibraryMountAccessSummary, error) {
	out := make(map[string]LibraryMountAccessSummary)
	eligible := make([]string, 0, len(libs))
	mountable := make(map[string]bool, len(libs))
	for _, lib := range libs {
		if lib.UnionParentID != "" {
			continue
		}
		caps := lib.Caps()
		if caps.AdminOnlyVisibility {
			continue
		}
		eligible = append(eligible, lib.ID)
		mountable[lib.ID] = caps.AllowedInDownstreamMountExport
		out[lib.ID] = LibraryMountAccessSummary{
			Viewers:  []string{},
			Mounters: []string{},
		}
	}
	if len(eligible) == 0 {
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT u.id, u.username, u.all_libraries, coalesce(a.library_id, ''), coalesce(a.can_mount, 0)
FROM users u
LEFT JOIN user_library_access a ON a.user_id = u.id
WHERE u.enabled = 1 AND lower(u.role) <> ?
ORDER BY u.username COLLATE NOCASE ASC, u.id ASC`, RoleAdmin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type subUserAccess struct {
		username  string
		allLibs   bool
		allowed   map[string]bool
		mountable map[string]bool
	}
	var order []string
	users := make(map[string]*subUserAccess)
	for rows.Next() {
		var (
			uid, username, libID string
			allLibsInt, canMount int
		)
		if err := rows.Scan(&uid, &username, &allLibsInt, &libID, &canMount); err != nil {
			return nil, err
		}
		u, exists := users[uid]
		if !exists {
			u = &subUserAccess{
				username:  username,
				allLibs:   allLibsInt != 0,
				allowed:   make(map[string]bool),
				mountable: make(map[string]bool),
			}
			users[uid] = u
			order = append(order, uid)
		}
		if libID != "" {
			u.allowed[libID] = true
			if canMount != 0 {
				u.mountable[libID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, uid := range order {
		u := users[uid]
		for _, lid := range eligible {
			canView := u.allLibs || u.allowed[lid]
			if !canView {
				continue
			}
			sum := out[lid]
			sum.Viewers = append(sum.Viewers, u.username)
			if mountable[lid] && u.mountable[lid] {
				sum.Mounters = append(sum.Mounters, u.username)
			}
			out[lid] = sum
		}
	}
	return out, nil
}

// --- Per-User Bangumi Tracker Config ---

type UserBangumiTracker struct {
	UserID           string
	Enabled          bool
	AuthMode         string // "" | "pat" | "oauth"
	AccessToken      string
	RefreshToken     string
	ExpiresAt        string
	LastRefreshAt    string
	LastRefreshError string
	OAuthRedirectURI string
	BgmUserID        string
	BgmUsername      string
	BgmNickname      string
	NSFWMode         string // "skip" | "private"
	PrivateDefault   bool
	UpdatedAt        string
}

func (s *Store) UserBangumiTrackerConfig(ctx context.Context, userID string) (UserBangumiTracker, error) {
	userID = normalizeUserID(userID)
	var (
		cfg        UserBangumiTracker
		enabledInt int
		privInt    int
	)
	cfg.UserID = userID
	cfg.NSFWMode = "skip"
	err := s.db.QueryRowContext(ctx, `
SELECT enabled,auth_mode,access_token,refresh_token,expires_at,last_refresh_at,last_refresh_error,
 oauth_redirect_uri,bgm_user_id,bgm_username,bgm_nickname,nsfw_mode,private_default,updated_at
FROM user_bangumi_trackers WHERE user_id=?`, userID).Scan(
		&enabledInt, &cfg.AuthMode, &cfg.AccessToken, &cfg.RefreshToken, &cfg.ExpiresAt,
		&cfg.LastRefreshAt, &cfg.LastRefreshError, &cfg.OAuthRedirectURI,
		&cfg.BgmUserID, &cfg.BgmUsername, &cfg.BgmNickname, &cfg.NSFWMode, &privInt, &cfg.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	cfg.Enabled = enabledInt != 0
	cfg.PrivateDefault = privInt != 0
	if strings.TrimSpace(cfg.NSFWMode) == "" {
		cfg.NSFWMode = "skip"
	}
	return cfg, nil
}

func (s *Store) SaveUserBangumiTrackerConfig(ctx context.Context, cfg UserBangumiTracker) error {
	cfg.UserID = normalizeUserID(cfg.UserID)
	if strings.TrimSpace(cfg.NSFWMode) == "" {
		cfg.NSFWMode = "skip"
	}
	var enabledInt int
	err := s.db.QueryRowContext(ctx, `SELECT enabled FROM users WHERE id=?`, cfg.UserID).Scan(&enabledInt)
	if errors.Is(err, sql.ErrNoRows) {
		var userCount int
		_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&userCount)
		if userCount > 0 || cfg.UserID != PrimaryAdminUserID {
			return sql.ErrNoRows
		}
	} else if err != nil {
		return err
	} else if enabledInt == 0 {
		return sql.ErrNoRows
	}
	now := nowText()
	_, err = s.db.ExecContext(ctx, `
INSERT INTO user_bangumi_trackers(
 user_id,enabled,auth_mode,access_token,refresh_token,expires_at,last_refresh_at,last_refresh_error,
 oauth_redirect_uri,bgm_user_id,bgm_username,bgm_nickname,nsfw_mode,private_default,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(user_id) DO UPDATE SET
 enabled=excluded.enabled,
 auth_mode=excluded.auth_mode,
 access_token=excluded.access_token,
 refresh_token=excluded.refresh_token,
 expires_at=excluded.expires_at,
 last_refresh_at=excluded.last_refresh_at,
 last_refresh_error=excluded.last_refresh_error,
 oauth_redirect_uri=excluded.oauth_redirect_uri,
 bgm_user_id=excluded.bgm_user_id,
 bgm_username=excluded.bgm_username,
 bgm_nickname=excluded.bgm_nickname,
 nsfw_mode=excluded.nsfw_mode,
 private_default=excluded.private_default,
 updated_at=excluded.updated_at`,
		cfg.UserID, boolInt(cfg.Enabled), strings.TrimSpace(cfg.AuthMode),
		strings.TrimSpace(cfg.AccessToken), strings.TrimSpace(cfg.RefreshToken),
		strings.TrimSpace(cfg.ExpiresAt), strings.TrimSpace(cfg.LastRefreshAt),
		strings.TrimSpace(cfg.LastRefreshError), strings.TrimSpace(cfg.OAuthRedirectURI),
		strings.TrimSpace(cfg.BgmUserID), strings.TrimSpace(cfg.BgmUsername),
		strings.TrimSpace(cfg.BgmNickname), strings.TrimSpace(cfg.NSFWMode),
		boolInt(cfg.PrivateDefault), now,
	)
	return err
}

// UpdateUserBangumiTrackerOAuthRefresh conditionally persists refreshed OAuth tokens only if the
// owner still exists, is enabled, and still holds the exact refresh token that was exchanged.
func (s *Store) UpdateUserBangumiTrackerOAuthRefresh(ctx context.Context, prevRefreshToken string, cfg UserBangumiTracker) (bool, error) {
	cfg.UserID = normalizeUserID(cfg.UserID)
	now := nowText()
	res, err := s.db.ExecContext(ctx, `
UPDATE user_bangumi_trackers
SET access_token=?, refresh_token=?, expires_at=?, last_refresh_at=?, last_refresh_error=?,
    bgm_user_id=?, bgm_username=?, bgm_nickname=?, updated_at=?
WHERE user_id=? AND auth_mode='oauth' AND refresh_token=?
  AND (
    EXISTS (SELECT 1 FROM users u WHERE u.id=user_bangumi_trackers.user_id AND u.enabled=1)
    OR (user_bangumi_trackers.user_id='admin' AND NOT EXISTS (SELECT 1 FROM users))
  )`,
		strings.TrimSpace(cfg.AccessToken), strings.TrimSpace(cfg.RefreshToken),
		strings.TrimSpace(cfg.ExpiresAt), strings.TrimSpace(cfg.LastRefreshAt),
		strings.TrimSpace(cfg.LastRefreshError), strings.TrimSpace(cfg.BgmUserID),
		strings.TrimSpace(cfg.BgmUsername), strings.TrimSpace(cfg.BgmNickname),
		now, cfg.UserID, strings.TrimSpace(prevRefreshToken),
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListOAuthBangumiTrackerUserIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT t.user_id
FROM user_bangumi_trackers t
WHERE t.auth_mode='oauth' AND t.refresh_token<>''
  AND (
    EXISTS (SELECT 1 FROM users u WHERE u.id=t.user_id AND u.enabled=1)
    OR (t.user_id='admin' AND NOT EXISTS (SELECT 1 FROM users))
  )`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}
