package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func (s *Server) registerBookBangumiRoutes(r chi.Router, origin string) {
	r.Get("/books/{bookID}/bangumi/candidates", s.bookBangumiCandidates)
	r.Put("/books/{bookID}/bangumi/binding", func(w http.ResponseWriter, r *http.Request) {
		s.putBookBangumiBinding(w, r, origin)
	})
	r.Delete("/books/{bookID}/bangumi/binding", s.deleteBookBangumiBinding)
}

type bookBangumiCandidate struct {
	SubjectID         int64  `json:"subjectId"`
	Name              string `json:"name"`
	NameCN            string `json:"nameCn"`
	Date              string `json:"date"`
	ISBN              string `json:"isbn"`
	Summary           string `json:"summary"`
	CoverURL          string `json:"coverUrl"`
	RelationType      int    `json:"relationType"`
	RelationLabel     string `json:"relationLabel"`
	IsSeries          bool   `json:"isSeries"`
	NSFWKnown         bool   `json:"nsfwKnown"`
	Group             string `json:"group"`
	IsNSFW            bool   `json:"isNsfw"`
	Selected          bool   `json:"selected"`
	RelatedSeriesName string `json:"relatedSeriesName,omitempty"`
}

func (s *Server) bookBangumiParent(w http.ResponseWriter, r *http.Request, book database.Book) (int64, bool) {
	ctx := r.Context()
	series, err := s.store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		s.writeBookBangumiError(w, r, err)
		return 0, false
	}
	meta, err := s.store.SeriesMetadataByID(ctx, series)
	if err != nil {
		s.writeBookBangumiError(w, r, err)
		return 0, false
	}
	if meta.BgmSubjectID == nil {
		return 0, true
	}
	return *meta.BgmSubjectID, true
}

// Use the administrator's credentials to check official ratings independently
// of their bookshelf display preference. Book lookup still uses their scope.
func bookBangumiLookupContext(ctx context.Context) context.Context {
	scope, _ := database.UserScopeFromContext(ctx)
	scope.AllowNSFW, scope.ShowNSFW = true, true
	return database.WithUserScope(ctx, scope)
}

func (s *Server) bookBangumiCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	book, ok := s.adminV34Book(w, r)
	if !ok {
		return
	}
	parentID, ok := s.bookBangumiParent(w, r, book)
	if !ok {
		return
	}
	bm, _, err := s.store.BookMetadataByID(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	candidates := make([]bookBangumiCandidate, 0)
	var liveUnavailable bool
	if parentID > 0 {
		if s.bangumi == nil {
			writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi 服务暂不可用")
			return
		}
		refresh := r.URL.Query().Get("live") == "1"
		relations, err := s.bangumi.BookCandidates(bookBangumiLookupContext(r.Context()), parentID, refresh)
		if err != nil {
			if refresh || relations.Parent.SubjectID == 0 {
				writeError(w, http.StatusBadGateway, "BANGUMI_RELATIONS_UNAVAILABLE", "暂时无法读取 Bangumi 在线关联")
				return
			}
			liveUnavailable = true
		}
		seen := make(map[int64]bool)
		add := func(item bangumi.TankobonSubject, group, relatedSeries string) {
			if item.SubjectID > 0 && !seen[item.SubjectID] {
				candidates = append(candidates, bookBangumiCandidate{
					SubjectID: item.SubjectID, Name: item.Name, NameCN: item.NameCN, Date: item.Date,
					ISBN: item.ISBN, Summary: item.Summary, CoverURL: item.CoverURL, IsSeries: item.IsSeries,
					RelationType: item.RelationType, RelationLabel: item.RelationLabel, Group: group,
					IsNSFW: item.NSFW, NSFWKnown: item.NSFWKnown,
					Selected: item.SubjectID == bm.BgmSubjectID, RelatedSeriesName: relatedSeries,
				})
				seen[item.SubjectID] = true
			}
		}
		for _, item := range relations.Tankobons {
			add(item, "tankobon", "")
		}
		for _, item := range relations.Related {
			add(item, "related", "")
		}
		for _, item := range relations.Related {
			for _, child := range item.SubTankobons {
				title := item.NameCN
				if title == "" {
					title = item.Name
				}
				add(child, "related", title)
			}
		}
		relations.Parent.RelationLabel = "所属系列"
		add(relations.Parent, "parent", "")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"seriesBound": parentID > 0, "seriesSubjectId": parentID, "currentSubjectId": bm.BgmSubjectID,
		"candidates": candidates, "liveUnavailable": liveUnavailable,
	})
}

func (s *Server) putBookBangumiBinding(w http.ResponseWriter, r *http.Request, origin string) {
	book, ok := s.adminV34Book(w, r)
	if !ok {
		return
	}
	parentID, ok := s.bookBangumiParent(w, r, book)
	if !ok {
		return
	}
	if parentID <= 0 {
		s.writeBookBangumiError(w, r, database.ErrBookBangumiSeriesUnbound)
		return
	}
	var body struct {
		SubjectID int64 `json:"subjectId"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.SubjectID <= 0 {
		writeError(w, http.StatusBadRequest, "INVALID_BANGUMI_SUBJECT", "请选择有效的 Bangumi 书籍条目")
		return
	}
	if s.bangumi == nil {
		writeError(w, http.StatusServiceUnavailable, "BANGUMI_UNAVAILABLE", "Bangumi 服务暂不可用")
		return
	}
	item, found, err := s.bangumi.FindBookCandidate(bookBangumiLookupContext(r.Context()), parentID, body.SubjectID, r.URL.Query().Get("live") == "1")
	switch {
	case !found && err == nil, !found && errors.Is(err, bangumi.ErrSubjectNotFound):
		writeError(w, http.StatusBadRequest, "UNRELATED_BANGUMI_SUBJECT", "请选择所属系列的 Bangumi 关联书籍")
	case err != nil || !item.NSFWKnown:
		writeError(w, http.StatusBadGateway, "BANGUMI_SUBJECT_UNVERIFIED", "暂时无法核验该 Bangumi 书籍的关联或官方分级")
	default:
		s.setBookBangumiBinding(w, r, book, parentID, database.BookScrapedMetadata{
			Title: "", Summary: item.Summary, ReleaseDate: item.Date, ISBN: item.ISBN,
			BgmSubjectID: item.SubjectID, BgmIsNSFW: item.NSFW, BgmCoverURL: item.CoverURL, MatchOrigin: origin,
		})
	}
}

func (s *Server) deleteBookBangumiBinding(w http.ResponseWriter, r *http.Request) {
	book, ok := s.adminV34Book(w, r)
	if ok {
		s.setBookBangumiBinding(w, r, book, 0, database.BookScrapedMetadata{})
	}
}

func (s *Server) setBookBangumiBinding(w http.ResponseWriter, r *http.Request, book database.Book, parentID int64, meta database.BookScrapedMetadata) {
	if err := s.store.SetBookBangumiBinding(r.Context(), book, parentID, meta); err != nil {
		s.writeBookBangumiError(w, r, err)
		return
	}
	if s.thumbs != nil {
		s.thumbs.InvalidateBangumiCoverFailures()
	}
	origin := meta.MatchOrigin
	if meta.BgmSubjectID == 0 {
		origin = database.BookMatchManualUnmatched
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"bookId": book.PublicID(), "subjectId": meta.BgmSubjectID, "matchOrigin": origin, "isNsfw": meta.BgmIsNSFW})
}

func (s *Server) writeBookBangumiError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
	case errors.Is(err, database.ErrBookBangumiSeriesUnbound):
		writeError(w, http.StatusConflict, "BANGUMI_SERIES_UNBOUND", err.Error())
	case errors.Is(err, database.ErrBookBangumiNSFWConflict):
		writeError(w, http.StatusConflict, "BANGUMI_NSFW_CONFLICT", err.Error())
	case errors.Is(err, database.ErrMetadataChanged):
		writeError(w, http.StatusConflict, "BANGUMI_SERIES_CHANGED", "所属系列的绑定已变化，请重新选择 Bangumi 单卷")
	default:
		s.writeDBError(w, r, err)
	}
}
