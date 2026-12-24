package bangumi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	relationTypeAdaptation         = 1
	relationTypeSeries             = 1002
	relationTypeTankobon           = 1003
	relationTypeAlbum              = 1004
	relationTypePrequel            = 1005
	relationTypeSequel             = 1006
	relationTypeSideStory          = 1007
	relationTypeParentStory        = 1008
	relationTypeVersion            = 1010
	relationTypeCharacter          = 1011
	relationTypeSameSetting        = 1012
	relationTypeAlternativeSetting = 1013
	relationTypeCollaboration      = 1014
	relationTypeAlternativeVersion = 1015
	relationTypeOther              = 1099
)

// Book relation labels from bangumi/common/subject_relations.yml.
var bookRelationLabels = map[int]struct{ cn, en string }{
	relationTypeAdaptation:         {"改编", "Adaptation"},
	relationTypeSeries:             {"系列", "Series"},
	relationTypeTankobon:           {"单行本", "Offprint"},
	relationTypeAlbum:              {"画集", "Album"},
	relationTypePrequel:            {"前传", "Prequel"},
	relationTypeSequel:             {"续集", "Sequel"},
	relationTypeSideStory:          {"番外篇", "Side Story"},
	relationTypeParentStory:        {"主线故事", "Parent Story"},
	relationTypeVersion:            {"不同版本", "Version"},
	relationTypeCharacter:          {"角色出演", "Character"},
	relationTypeSameSetting:        {"相同世界观", "Same setting"},
	relationTypeAlternativeSetting: {"不同世界观", "Alternative setting"},
	relationTypeCollaboration:      {"联动", "Collaboration"},
	relationTypeAlternativeVersion: {"不同演绎", "Alternative Version"},
	relationTypeOther:              {"其他", "Other"},
}

func RelationTypeLabel(relType int) string {
	return bookRelationLabels[relType].cn
}

func RelationTypeFromLabel(label string) int {
	label = ToSimplified(strings.TrimSpace(label))
	for id, names := range bookRelationLabels {
		if label == names.cn || strings.EqualFold(label, names.en) {
			return id
		}
	}
	return 0
}

var automaticBookRelations = []int{relationTypeTankobon, relationTypeAlbum, relationTypePrequel, relationTypeSideStory, relationTypeOther}

func isSupplementRelation(kind int) bool {
	return kind != relationTypeTankobon && slices.Contains(automaticBookRelations, kind)
}

func legacyArchiveFormat(version string) bool {
	current, _ := strconv.Atoi(currentImportFormatVersion)
	actual, _ := strconv.Atoi(version)
	return actual < current
}

// SeriesBookRelations holds the direct book relations and one level of offprints
// beneath related series. The parent title aliases are used for subtitle comparison.
// Versions holds relation_type=1010 ("不同版本") entries separately from Related so
// ordinary matching never touches 1010 while explicit high-spec edition queries can
// conditionally penetrate matching version series. INVARIANT(§5.7)
type SeriesBookRelations struct {
	Tankobons []TankobonSubject
	Related   []TankobonSubject
	Versions  []TankobonSubject
	Parent    TankobonSubject
}

func loadArchiveRelatedRows(ctx context.Context, db *sql.DB, hasISBN bool, parents []int64, kinds []int) (map[int64][]TankobonSubject, error) {
	out := make(map[int64][]TankobonSubject)
	isbn := "''"
	if hasISBN {
		isbn = "coalesce(s.isbn,'')"
	}
	for chunk := range slices.Chunk(parents, 400) {
		args := make([]any, 0, len(chunk)+len(kinds))
		for _, id := range chunk {
			args = append(args, id)
		}
		query := `
SELECT r.subject_id, r.relation_type, s.id, coalesce(s.name,''), coalesce(s.name_cn,''),
 coalesce(s.release_date,''), coalesce(s.summary,''), ` + isbn + `,
 r.sort_order, coalesce(s.is_nsfw,0), coalesce(s.is_series,0)
FROM bgm_subject_relations r JOIN bgm_subjects s ON s.id=r.related_subject_id
WHERE r.subject_id IN ` + database.Placeholders(len(chunk))
		if len(kinds) > 0 {
			query += " AND r.relation_type IN " + database.Placeholders(len(kinds))
			for _, kind := range kinds {
				args = append(args, kind)
			}
		}
		if err := func() error {
			rows, err := db.QueryContext(ctx, query+" ORDER BY r.subject_id,r.sort_order,r.related_subject_id,r.relation_type", args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				var item TankobonSubject
				if err := rows.Scan(&id, &item.RelationType, &item.SubjectID, &item.Name, &item.NameCN,
					&item.Date, &item.Summary, &item.ISBN, &item.Order, &item.NSFW, &item.IsSeries); err != nil {
					return err
				}
				item.RelationLabel = RelationTypeLabel(item.RelationType)
				item.NSFWKnown = true
				item.CoverURL = CoverEndpointURL(item.SubjectID)
				out[id] = append(out[id], item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func loadArchiveBookRelations(ctx context.Context, db *sql.DB, hasISBN bool, parents []int64, automatic bool) (map[int64]SeriesBookRelations, error) {
	var kinds []int
	if automatic {
		kinds = append(slices.Clone(automaticBookRelations), relationTypeVersion)
	}
	rows, err := loadArchiveRelatedRows(ctx, db, hasISBN, parents, kinds)
	if err != nil {
		return nil, err
	}
	var childIDs []int64
	seen := make(map[int64]bool)
	for _, items := range rows {
		for _, item := range items {
			if item.IsSeries && item.RelationType != relationTypeTankobon && !seen[item.SubjectID] {
				childIDs = append(childIDs, item.SubjectID)
				seen[item.SubjectID] = true
			}
		}
	}
	children, err := loadArchiveTankobonsBatch(ctx, db, hasISBN, childIDs)
	if err != nil {
		return nil, err
	}
	roots, err := loadArchiveBookSubjects(ctx, db, hasISBN, parents)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]SeriesBookRelations, len(parents))
	for _, id := range parents {
		withParent := SeriesBookRelations{Parent: roots[id]}
		for _, item := range rows[id] {
			if item.RelationType == relationTypeTankobon {
				withParent.Tankobons = append(withParent.Tankobons, item)
				continue
			}
			var subvolumes []TankobonSubject
			for _, sub := range children[item.SubjectID] {
				if sub.SubjectID != id {
					subvolumes = append(subvolumes, sub)
				}
			}
			item.SubTankobons = subvolumes
			if automatic && item.RelationType == relationTypeVersion {
				withParent.Versions = append(withParent.Versions, item)
				continue
			}
			withParent.Related = append(withParent.Related, item)
		}
		out[id] = withParent
	}
	return out, nil
}

func loadArchiveBookSubjects(ctx context.Context, db *sql.DB, hasISBN bool, ids []int64) (map[int64]TankobonSubject, error) {
	out := make(map[int64]TankobonSubject, len(ids))
	for chunk := range slices.Chunk(ids, 400) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			const (
				queryWithISBN = `SELECT id,coalesce(name,''),coalesce(name_cn,''),coalesce(release_date,''),
 coalesce(summary,''),coalesce(isbn,''),coalesce(is_series,0),coalesce(is_nsfw,0) FROM bgm_subjects WHERE id IN (?...)`
				queryNoISBN = `SELECT id,coalesce(name,''),coalesce(name_cn,''),coalesce(release_date,''),
 coalesce(summary,''),'',coalesce(is_series,0),coalesce(is_nsfw,0) FROM bgm_subjects WHERE id IN (?...)`
			)
			tpl := queryNoISBN
			if hasISBN {
				tpl = queryWithISBN
			}
			rows, err := db.QueryContext(ctx, database.ExpandInPlaceholders(tpl, len(args)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item TankobonSubject
				if err := rows.Scan(&item.SubjectID, &item.Name, &item.NameCN, &item.Date, &item.Summary, &item.ISBN, &item.IsSeries, &item.NSFW); err != nil {
					return err
				}
				item.NSFWKnown = true
				item.CoverURL = CoverEndpointURL(item.SubjectID)
				out[item.SubjectID] = item
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *ArchiveIndex) bookRelations(ctx context.Context, id int64, automatic bool) (SeriesBookRelations, bool, error) {
	if a == nil {
		return SeriesBookRelations{}, false, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	hasRel := a.hasRelationsTable
	hasISBN := a.hasISBNCol
	needsReimport := a.status.NeedsTankobonReimport
	a.mu.RUnlock()
	if db == nil || !hasRel {
		return SeriesBookRelations{}, false, nil
	}
	items, err := loadArchiveBookRelations(ctx, db, hasISBN, []int64{id}, automatic)
	relations := items[id]
	return relations, relations.Parent.SubjectID > 0 && !needsReimport, err
}

func (s *Service) OfflineBookRelations(ctx context.Context, id int64) (SeriesBookRelations, error) {
	items, _, err := s.archive.bookRelations(ctx, id, true)
	return items, err
}

func (a *ArchiveIndex) bookSubject(ctx context.Context, id int64) (TankobonSubject, error) {
	if a == nil {
		return TankobonSubject{}, sql.ErrNoRows
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	hasISBN := a.hasISBNCol
	a.mu.RUnlock()
	if db != nil {
		rows, err := loadArchiveBookSubjects(ctx, db, hasISBN, []int64{id})
		if err != nil {
			return TankobonSubject{}, err
		}
		if item, known := rows[id]; known {
			return item, nil
		}
	}
	return TankobonSubject{}, sql.ErrNoRows
}

func (s *Service) bookSubject(ctx context.Context, id int64, refresh bool) (TankobonSubject, error) {
	if refresh {
		return s.live.bookSubject(ctx, id)
	}
	item, err := s.archive.bookSubject(ctx, id)
	if !errors.Is(err, sql.ErrNoRows) {
		return item, err
	}
	return s.live.bookSubject(ctx, id)
}

func (c *LiveClient) bookSubject(ctx context.Context, id int64) (TankobonSubject, error) {
	item, _, err := c.subject(ctx, id)
	if err != nil {
		return TankobonSubject{}, err
	}
	if item.Type != 1 {
		return TankobonSubject{}, ErrSubjectNotFound
	}
	candidate := mapAPISubject(item, nil)
	var info WikiInfo
	for _, field := range item.Infobox {
		var value string
		if json.Unmarshal(field.Value, &value) == nil {
			applyInfoboxSingle(&info, field.Key, value)
		}
	}
	return TankobonSubject{
		SubjectID: id, Name: candidate.Name, NameCN: candidate.NameCN, Date: candidate.ReleaseDate,
		Summary: candidate.Summary, ISBN: info.ISBN, CoverURL: candidate.CoverURL,
		IsSeries: candidate.IsSeries, NSFW: candidate.NSFW, NSFWKnown: item.NSFW != nil,
	}, nil
}

// BookCandidates uses the local snapshot when complete and hydrates explicit
// online refreshes with current subject details and ratings.
func (s *Service) BookCandidates(ctx context.Context, parentID int64, refresh bool) (SeriesBookRelations, error) {
	var local SeriesBookRelations
	if !refresh {
		var complete bool
		var err error
		local, complete, err = s.archive.bookRelations(ctx, parentID, false)
		if err != nil || complete {
			return local, err
		}
	}
	live, err := s.liveBookRelations(ctx, parentID, local, refresh, 0)
	if err != nil {
		return local, err
	}
	live.Parent = local.Parent
	if refresh || live.Parent.SubjectID == 0 {
		live.Parent, err = s.bookSubject(ctx, parentID, refresh)
		if err != nil {
			return local, err
		}
	}
	return live, nil
}

func (s *Service) liveBookRelations(ctx context.Context, parentID int64, local SeriesBookRelations, refresh bool, targetID int64) (SeriesBookRelations, error) {
	direct, err := s.live.subjectRelations(ctx, parentID, true)
	if err != nil {
		return SeriesBookRelations{}, err
	}
	if targetID > 0 {
		for _, item := range direct {
			if item.SubjectID == targetID {
				return SeriesBookRelations{Related: []TankobonSubject{item}}, nil
			}
		}
	}
	refreshDetails := refresh && targetID == 0
	known := make(map[int64]TankobonSubject)
	if !refresh {
		for _, items := range [][]TankobonSubject{local.Tankobons, local.Related} {
			for _, item := range items {
				known[item.SubjectID] = item
			}
		}
		liveIDs := make([]int64, 0, len(direct))
		for _, item := range direct {
			liveIDs = append(liveIDs, item.SubjectID)
		}
		offlineSubjects, err := s.archive.bookSubjects(ctx, liveIDs)
		if err != nil {
			return SeriesBookRelations{}, err
		}
		for id, item := range offlineSubjects {
			item.SubTankobons = known[id].SubTankobons
			known[id] = item
		}
	}
	var live SeriesBookRelations
	details := make(map[int64]TankobonSubject)
	hydrate := func(item, offline TankobonSubject) (TankobonSubject, error) {
		if !refreshDetails {
			return enrichLiveRelation(item, offline), nil
		}
		fresh, cached := details[item.SubjectID]
		if !cached {
			var err error
			fresh, err = s.live.bookSubject(ctx, item.SubjectID)
			if errors.Is(err, ErrSubjectNotFound) {
				// The related endpoint can expose a row whose detail requires
				// Bangumi authorization. Keep the online row for display.
				fresh = item
			} else if err != nil {
				return TankobonSubject{}, err
			}
			details[item.SubjectID] = fresh
		}
		fresh.RelationType, fresh.RelationLabel, fresh.Order = item.RelationType, item.RelationLabel, item.Order
		return fresh, nil
	}
	childCache := make(map[int64][]TankobonSubject)
	for _, item := range direct {
		offline := known[item.SubjectID]
		item, err = hydrate(item, offline)
		if err != nil {
			return SeriesBookRelations{}, err
		}
		if item.RelationType == relationTypeTankobon {
			live.Tankobons = append(live.Tankobons, item)
			continue
		}
		if item.IsSeries || (refresh && targetID > 0) || (!refresh && offline.SubjectID == 0 && isSupplementRelation(item.RelationType)) {
			children, fetched := childCache[item.SubjectID]
			if !fetched {
				children, err = s.live.subjectRelations(ctx, item.SubjectID, true)
				if err != nil && !errors.Is(err, ErrSubjectNotFound) {
					return local, err
				}
				childCache[item.SubjectID] = children
			}
			if children != nil {
				item.SubTankobons = nil
				offlineChildren := make(map[int64]TankobonSubject, len(offline.SubTankobons))
				for _, child := range offline.SubTankobons {
					offlineChildren[child.SubjectID] = child
				}
				for _, child := range children {
					if child.RelationType == relationTypeTankobon && child.SubjectID != parentID {
						if child.SubjectID == targetID {
							return SeriesBookRelations{Tankobons: []TankobonSubject{child}}, nil
						}
						volume, err := hydrate(child, offlineChildren[child.SubjectID])
						if err != nil {
							return SeriesBookRelations{}, err
						}
						item.SubTankobons = append(item.SubTankobons, volume)
					}
				}
			}
		}
		live.Related = append(live.Related, item)
	}
	return live, nil
}

func (a *ArchiveIndex) bookSubjects(ctx context.Context, ids []int64) (map[int64]TankobonSubject, error) {
	if a == nil {
		return nil, nil
	}
	a.ftsReadMu.RLock()
	defer a.ftsReadMu.RUnlock()
	a.mu.RLock()
	db := a.db
	hasISBN := a.hasISBNCol
	a.mu.RUnlock()
	if db == nil {
		return nil, nil
	}
	return loadArchiveBookSubjects(ctx, db, hasISBN, ids)
}

func enrichLiveRelation(item, offline TankobonSubject) TankobonSubject {
	if offline.SubjectID == 0 {
		return item
	}
	item.Name = firstNonEmpty(item.Name, offline.Name)
	item.NameCN = firstNonEmpty(item.NameCN, offline.NameCN)
	item.Date = firstNonEmpty(item.Date, offline.Date)
	item.Summary = firstNonEmpty(item.Summary, offline.Summary)
	item.ISBN, item.IsSeries, item.SubTankobons = offline.ISBN, offline.IsSeries, offline.SubTankobons
	if !item.NSFWKnown {
		item.NSFW, item.NSFWKnown = offline.NSFW, offline.NSFWKnown
	}
	return item
}

// FindBookCandidate validates membership in the current series and verifies the
// target's official book type and rating before it is eligible for a write.
func (s *Service) FindBookCandidate(ctx context.Context, parentID, subjectID int64, refresh bool) (TankobonSubject, bool, error) {
	var local SeriesBookRelations
	var candidate TankobonSubject
	var err error
	needsLive := refresh
	if !refresh {
		var complete bool
		local, complete, err = s.archive.bookRelations(ctx, parentID, false)
		if err != nil {
			return TankobonSubject{}, false, err
		}
		candidate = local.find(subjectID)
		needsLive = !complete && candidate.SubjectID == 0
	}
	if needsLive {
		if subjectID == parentID {
			candidate, err = s.bookSubject(ctx, subjectID, refresh)
			return candidate, err == nil, err
		}
		live, err := s.liveBookRelations(ctx, parentID, local, refresh, subjectID)
		if err != nil {
			return TankobonSubject{}, false, err
		}
		candidate = live.find(subjectID)
	}
	if candidate.SubjectID == 0 {
		return candidate, false, nil
	}
	if needsLive || !candidate.NSFWKnown {
		fresh, err := s.bookSubject(ctx, subjectID, refresh)
		fresh.RelationType, fresh.RelationLabel, fresh.Order = candidate.RelationType, candidate.RelationLabel, candidate.Order
		return fresh, true, err
	}
	return candidate, true, nil
}

func (r SeriesBookRelations) find(subjectID int64) TankobonSubject {
	if r.Parent.SubjectID == subjectID {
		return r.Parent
	}
	for _, item := range r.Tankobons {
		if item.SubjectID == subjectID {
			return item
		}
	}
	for _, item := range r.Related {
		if item.SubjectID == subjectID {
			return item
		}
		for _, child := range item.SubTankobons {
			if child.SubjectID == subjectID {
				return child
			}
		}
	}
	for _, item := range r.Versions {
		if item.SubjectID == subjectID {
			return item
		}
		for _, child := range item.SubTankobons {
			if child.SubjectID == subjectID {
				return child
			}
		}
	}
	return TankobonSubject{}
}
