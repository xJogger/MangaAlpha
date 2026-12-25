package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const (
	DefaultSweepRemoteCoverLimit = 5
	MaxSweepRemoteCoverLimit     = 10000
)

func DefaultLibrarySweepPref(libraryID string) LibrarySweepPref {
	return LibrarySweepPref{
		LibraryID:            libraryID,
		Remembered:           false,
		ExtractLocalCover:    false,
		ExtractRemoteCover:   false,
		RemoteCoverLimit:     DefaultSweepRemoteCoverLimit,
		ScanMemberLibraryIDs: []string{},
	}
}

// ValidateSweepRemoteCoverLimit normalizes and validates the remote cover limit for sweep runs and preferences.
// When extractRemote is true, limit must be -1 (unlimited) or 1..10000.
// When extractRemote is false, 0 normalizes to DefaultSweepRemoteCoverLimit (5) while any non-zero value
// must still be -1 or 1..10000 so previously chosen defaults remain valid.
func ValidateSweepRemoteCoverLimit(extractRemote bool, limit int) (int, error) {
	if !extractRemote && limit == 0 {
		return DefaultSweepRemoteCoverLimit, nil
	}
	if limit == -1 || (limit >= 1 && limit <= MaxSweepRemoteCoverLimit) {
		return limit, nil
	}
	return 0, errors.New("remoteCoverLimit must be -1 (unlimited) or 1..10000")
}

func (s *Store) LibrarySweepPref(ctx context.Context, libraryID string) (LibrarySweepPref, error) {
	var (
		item          LibrarySweepPref
		rememberedInt int
		localInt      int
		remoteInt     int
		membersJSON   string
	)
	err := s.db.QueryRowContext(ctx, `
SELECT library_id,remembered,extract_local_cover,extract_remote_cover,remote_cover_limit,
 scan_member_ids_json,updated_at
FROM library_sweep_prefs WHERE library_id=?`, libraryID).Scan(
		&item.LibraryID, &rememberedInt, &localInt, &remoteInt, &item.RemoteCoverLimit,
		&membersJSON, &item.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultLibrarySweepPref(libraryID), nil
	}
	if err != nil {
		return LibrarySweepPref{}, err
	}
	item.Remembered = rememberedInt != 0
	item.ExtractLocalCover = localInt != 0
	item.ExtractRemoteCover = remoteInt != 0
	if item.RemoteCoverLimit == 0 {
		item.RemoteCoverLimit = DefaultSweepRemoteCoverLimit
	}
	_ = json.Unmarshal([]byte(membersJSON), &item.ScanMemberLibraryIDs)
	if item.ScanMemberLibraryIDs == nil {
		item.ScanMemberLibraryIDs = []string{}
	}
	return item, nil
}

func (s *Store) LibrarySweepPrefs(ctx context.Context) (map[string]LibrarySweepPref, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT library_id,remembered,extract_local_cover,extract_remote_cover,remote_cover_limit,
 scan_member_ids_json,updated_at
FROM library_sweep_prefs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]LibrarySweepPref)
	for rows.Next() {
		var (
			item          LibrarySweepPref
			rememberedInt int
			localInt      int
			remoteInt     int
			membersJSON   string
		)
		if err := rows.Scan(
			&item.LibraryID, &rememberedInt, &localInt, &remoteInt, &item.RemoteCoverLimit,
			&membersJSON, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		item.Remembered = rememberedInt != 0
		item.ExtractLocalCover = localInt != 0
		item.ExtractRemoteCover = remoteInt != 0
		if item.RemoteCoverLimit == 0 {
			item.RemoteCoverLimit = DefaultSweepRemoteCoverLimit
		}
		_ = json.Unmarshal([]byte(membersJSON), &item.ScanMemberLibraryIDs)
		if item.ScanMemberLibraryIDs == nil {
			item.ScanMemberLibraryIDs = []string{}
		}
		out[item.LibraryID] = item
	}
	return out, rows.Err()
}

func (s *Store) UpsertLibrarySweepPref(ctx context.Context, item LibrarySweepPref) (LibrarySweepPref, error) {
	item.LibraryID = strings.TrimSpace(item.LibraryID)
	if item.LibraryID == "" {
		return LibrarySweepPref{}, errors.New("libraryId is required")
	}
	lib, err := s.LibraryBasic(ctx, item.LibraryID)
	if err != nil {
		return LibrarySweepPref{}, err
	}
	if lib.UnionParentID != "" {
		return LibrarySweepPref{}, errors.New("sweep preferences are only supported for top-level libraries")
	}
	if lib.IsRemoteMount() {
		item.ExtractLocalCover = false
		item.ExtractRemoteCover = false
	}
	limit, err := ValidateSweepRemoteCoverLimit(item.ExtractRemoteCover, item.RemoteCoverLimit)
	if err != nil {
		return LibrarySweepPref{}, err
	}
	cleanMembers := cleanStringSliceCaseSensitive(item.ScanMemberLibraryIDs)
	if cleanMembers == nil {
		cleanMembers = []string{}
	}
	if lib.EffectiveProvider() == ProviderUnion && len(cleanMembers) > 0 {
		allowed := make(map[string]bool, len(lib.UnionLayers))
		for _, layer := range lib.UnionLayers {
			allowed[layer.MemberLibraryID] = true
		}
		filtered := make([]string, 0, len(cleanMembers))
		for _, mid := range cleanMembers {
			if allowed[mid] {
				filtered = append(filtered, mid)
			}
		}
		cleanMembers = filtered
	} else if lib.EffectiveProvider() != ProviderUnion {
		cleanMembers = []string{}
	}
	membersBytes, _ := json.Marshal(cleanMembers)
	rememberedInt := 0
	if item.Remembered {
		rememberedInt = 1
	}
	localInt := 0
	if item.ExtractLocalCover {
		localInt = 1
	}
	remoteInt := 0
	if item.ExtractRemoteCover {
		remoteInt = 1
	}
	now := nowText()
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
INSERT INTO library_sweep_prefs(
 library_id,remembered,extract_local_cover,extract_remote_cover,remote_cover_limit,
 scan_member_ids_json,updated_at
) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(library_id) DO UPDATE SET
 remembered=excluded.remembered,
 extract_local_cover=excluded.extract_local_cover,
 extract_remote_cover=excluded.extract_remote_cover,
 remote_cover_limit=excluded.remote_cover_limit,
 scan_member_ids_json=excluded.scan_member_ids_json,
 updated_at=excluded.updated_at`,
			item.LibraryID, rememberedInt, localInt, remoteInt, limit, string(membersBytes), now)
		return execErr
	}); err != nil {
		return LibrarySweepPref{}, err
	}
	return s.LibrarySweepPref(ctx, item.LibraryID)
}
