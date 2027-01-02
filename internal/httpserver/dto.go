package httpserver

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

type searchFallbackDTO struct {
	Applied       bool   `json:"applied"`
	OriginalQuery string `json:"originalQuery"`
	FallbackQuery string `json:"fallbackQuery"`
	StrippedSteps int    `json:"strippedSteps"`
}

type pageResponse[T any] struct {
	Content          []T                `json:"content"`
	Pageable         pageable           `json:"pageable"`
	TotalElements    int64              `json:"totalElements"`
	TotalPages       int                `json:"totalPages"`
	Last             bool               `json:"last"`
	Size             int                `json:"size"`
	Number           int                `json:"number"`
	Sort             sortObject         `json:"sort"`
	NumberOfElements int                `json:"numberOfElements"`
	First            bool               `json:"first"`
	Empty            bool               `json:"empty"`
	SearchFallback   *searchFallbackDTO `json:"searchFallback,omitempty"`
}

func newSearchFallbackDTO(fb database.SearchFallbackInfo) *searchFallbackDTO {
	if !fb.FallbackApplied {
		return nil
	}
	return &searchFallbackDTO{
		Applied:       true,
		OriginalQuery: fb.OriginalQuery,
		FallbackQuery: fb.FallbackQuery,
		StrippedSteps: fb.StrippedSteps,
	}
}

func applySearchFallbackHeaders(w http.ResponseWriter, fb database.SearchFallbackInfo) {
	if !fb.FallbackApplied {
		return
	}
	w.Header().Set("X-MA-Search-Fallback-Applied", "1")
	w.Header().Set("X-MA-Search-Fallback-Query", url.QueryEscape(fb.FallbackQuery))
}

func applySearchFallbackResponse[T any](w http.ResponseWriter, resp *pageResponse[T], fb database.SearchFallbackInfo) {
	if !fb.FallbackApplied {
		return
	}
	applySearchFallbackHeaders(w, fb)
	resp.SearchFallback = newSearchFallbackDTO(fb)
}

type pageable struct {
	Sort       sortObject `json:"sort"`
	Offset     int        `json:"offset"`
	PageNumber int        `json:"pageNumber"`
	PageSize   int        `json:"pageSize"`
	Paged      bool       `json:"paged"`
	Unpaged    bool       `json:"unpaged"`
}

type sortObject struct {
	Empty    bool `json:"empty"`
	Sorted   bool `json:"sorted"`
	Unsorted bool `json:"unsorted"`
}

func makePage[T any](content []T, page, size int, total int64, unpaged bool) pageResponse[T] {
	if page < 0 {
		page = 0
	}
	if size <= 0 {
		size = 20
	}
	totalPages := int((total + int64(size) - 1) / int64(size))
	offset := min(page, math.MaxInt/size) * size
	if unpaged {
		page = 0
		size = len(content)
		offset = 0
		totalPages = 1
		if total == 0 {
			totalPages = 0
		}
	}
	sortInfo := sortObject{Empty: true, Unsorted: true}
	return pageResponse[T]{
		Content: content,
		Pageable: pageable{
			Sort: sortInfo, Offset: offset, PageNumber: page, PageSize: size,
			Paged: !unpaged, Unpaged: unpaged,
		},
		TotalElements: total, TotalPages: totalPages,
		Last: totalPages == 0 || page >= totalPages-1, Size: size, Number: page, Sort: sortInfo,
		NumberOfElements: len(content), First: page == 0, Empty: len(content) == 0,
	}
}

func bookReadProgressDTO(progress database.BookReadProgress) map[string]any {
	page := 1
	if progress.Page != nil && *progress.Page > 0 {
		page = *progress.Page
	}
	ts := progress.UpdatedAt.UTC()
	if progress.ReadDate != nil {
		ts = progress.ReadDate.UTC()
	}
	readDateStr := ts.Format(time.RFC3339Nano)
	lastModStr := progress.UpdatedAt.UTC().Format(time.RFC3339Nano)
	return map[string]any{
		"completed":    progress.Completed,
		"page":         page,
		"readDate":     readDateStr,
		"created":      readDateStr,
		"lastModified": lastModStr,
		"deviceId":     "",
		"deviceName":   "",
	}
}

func formatBytes(value int64) string {
	if value < 1024 {
		return fmt.Sprintf("%d B", value)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	size := float64(value)
	for _, unit := range units {
		size /= 1024
		if size < 1024 || unit == "TB" {
			return fmt.Sprintf("%.1f %s", math.Round(size*10)/10, unit)
		}
	}
	return fmt.Sprintf("%d B", value)
}
