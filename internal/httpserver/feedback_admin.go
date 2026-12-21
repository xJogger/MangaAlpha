package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/feedback"
)

const (
	maxFeedbackBindJSONBytes    = 4 << 10
	maxFeedbackMultipartBytes   = 14 << 20
	maxFeedbackCategoryBytes    = 64
	maxFeedbackTitleBytes       = 2 << 10
	maxFeedbackDescriptionBytes = 32 << 10
	maxFeedbackFlagBytes        = 32
	maxFeedbackIdempotencyBytes = 256
)

func (s *Server) getFeedbackStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.feedback == nil {
		writeError(w, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "官方反馈服务尚未初始化")
		return
	}
	forceRefresh := parseFeedbackRefreshParam(r.URL.Query().Get("refresh"))
	st, err := s.feedback.StatusWithRefresh(r.Context(), forceRefresh)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func parseFeedbackRefreshParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		return true
	default:
		return false
	}
}

func (s *Server) bindFeedbackCode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.feedback == nil {
		writeError(w, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "官方反馈服务尚未初始化")
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFeedbackBindJSONBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "请求体过大")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "请求体 JSON 格式无效")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "请求体 JSON 格式无效")
		return
	}

	st, err := s.feedback.Bind(r.Context(), req.Code)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) unbindFeedbackCode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.feedback == nil {
		writeError(w, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "官方反馈服务尚未初始化")
		return
	}
	if err := s.feedback.Unbind(r.Context()); err != nil {
		writeFeedbackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bound":     false,
		"portalUrl": feedback.DefaultPortalURL,
	})
}

func (s *Server) putFeedbackTelemetry(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.feedback == nil {
		writeError(w, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "官方反馈服务尚未初始化")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFeedbackBindJSONBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "请求体过大")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "请求体 JSON 格式无效")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "请求体 JSON 格式无效")
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "enabled 布尔参数不能为空")
		return
	}

	st, err := s.feedback.SetAutoTelemetryPreference(r.Context(), *req.Enabled)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) getFeedbackTelemetryPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.feedback == nil {
		writeError(w, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "官方反馈服务尚未初始化")
		return
	}
	preview, err := s.feedback.PreviewTelemetry(r.Context())
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) submitFeedback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.feedback == nil {
		writeError(w, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "官方反馈服务尚未初始化")
		return
	}
	if s.feedbackSubmitSem != nil {
		select {
		case s.feedbackSubmitSem <- struct{}{}:
			defer func() { <-s.feedbackSubmitSem }()
		default:
			writeError(w, http.StatusTooManyRequests, "FEEDBACK_IN_FLIGHT", "上一条反馈正在提交中，请稍候完成再试")
			return
		}
	}

	// Stream multipart parts directly into bounded memory via MultipartReader so
	// Android gomobile processes never attempt to spill temp files into /tmp. INVARIANT(§5.6)
	r.Body = http.MaxBytesReader(w, r.Body, maxFeedbackMultipartBytes)
	reader, err := r.MultipartReader()
	if err != nil {
		writeFeedbackMultipartError(w, err)
		return
	}

	input := feedback.SubmitInput{
		Category:           feedback.CategoryBug,
		IncludeDiagnostics: true,
	}

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeFeedbackMultipartError(w, err)
			return
		}
		formName := part.FormName()
		switch formName {
		case "category":
			val, ok := readBoundedFeedbackField(w, part, maxFeedbackCategoryBytes, "INVALID_REQUEST", "反馈分类参数过长")
			if !ok {
				return
			}
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				input.Category = feedback.Category(trimmed)
			}
		case "title":
			val, ok := readBoundedFeedbackField(w, part, maxFeedbackTitleBytes, "VALIDATION_ERROR", "反馈标题长度超出限制")
			if !ok {
				return
			}
			input.Title = val
		case "description":
			val, ok := readBoundedFeedbackField(w, part, maxFeedbackDescriptionBytes, "VALIDATION_ERROR", "问题描述长度超出限制")
			if !ok {
				return
			}
			input.Description = val
		case "includeDiagnostics":
			val, ok := readBoundedFeedbackField(w, part, maxFeedbackFlagBytes, "INVALID_REQUEST", "诊断开关参数无效")
			if !ok {
				return
			}
			parsed, valid := parseFeedbackDiagnosticsFlag(val)
			if !valid {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "includeDiagnostics 参数仅支持 true/false/1/0")
				return
			}
			input.IncludeDiagnostics = parsed
		case "idempotencyKey":
			val, ok := readBoundedFeedbackField(w, part, maxFeedbackIdempotencyBytes, "INVALID_REQUEST", "幂等键长度超出限制")
			if !ok {
				return
			}
			input.IdempotencyKey = strings.TrimSpace(val)
		case "images", "image":
			filename := part.FileName()
			if len(input.Images) >= feedback.MaxSubmitImages {
				var probe [1]byte
				n, readErr := part.Read(probe[:])
				_ = part.Close()
				if readErr != nil && readErr != io.EOF {
					writeFeedbackMultipartError(w, readErr)
					return
				}
				if n == 0 {
					continue
				}
				writeError(w, http.StatusBadRequest, "TOO_MANY_IMAGES", fmt.Sprintf("单次最多上传 %d 张图片", feedback.MaxSubmitImages))
				return
			}
			raw, readErr := io.ReadAll(io.LimitReader(part, feedback.MaxImageBytes+1))
			_ = part.Close()
			if readErr != nil {
				writeFeedbackMultipartError(w, readErr)
				return
			}
			if len(raw) == 0 {
				continue
			}
			if len(raw) > feedback.MaxImageBytes {
				writeError(w, http.StatusRequestEntityTooLarge, "IMAGE_TOO_LARGE", "单张图片不能超过 3 MiB")
				return
			}
			input.Images = append(input.Images, feedback.RawImage{
				Filename: filename,
				Data:     raw,
			})
		default:
			_ = part.Close()
		}
	}

	res, err := s.feedback.Submit(r.Context(), input)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func readBoundedFeedbackField(w http.ResponseWriter, part io.ReadCloser, maxBytes int64, errCode, errMsg string) (string, bool) {
	raw, err := io.ReadAll(io.LimitReader(part, maxBytes+1))
	_ = part.Close()
	if err != nil {
		writeFeedbackMultipartError(w, err)
		return "", false
	}
	if int64(len(raw)) > maxBytes {
		writeError(w, http.StatusBadRequest, errCode, errMsg)
		return "", false
	}
	return string(raw), true
}

func parseFeedbackDiagnosticsFlag(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "true", "1":
		return true, true
	case "false", "0":
		return false, true
	default:
		return false, false
	}
}

func writeFeedbackMultipartError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "反馈提交体积超出 14 MiB 上限")
		return
	}
	writeError(w, http.StatusBadRequest, "INVALID_MULTIPART", "反馈表单格式无效，请使用 multipart/form-data 提交")
}

func writeFeedbackError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) {
		writeError(w, 499, "REQUEST_CANCELED", "请求已取消")
		return
	}
	var apiErr *feedback.APIError
	if errors.As(err, &apiErr) {
		status := feedback.HTTPStatusFromError(err)
		code := strings.TrimSpace(apiErr.Code)
		if code == "" {
			if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
				code = feedbackErrorCodeForStatus(apiErr.StatusCode)
			} else {
				code = feedbackErrorCodeForStatus(status)
			}
		}
		if apiErr.RetryAfterSec > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(apiErr.RetryAfterSec))
		}
		body := map[string]any{
			"error":   diagnostics.SanitizeToken(code),
			"message": diagnostics.SanitizeText(apiErr.Error()),
		}
		if apiErr.RetryAfterSec > 0 {
			body["retryAfterSec"] = apiErr.RetryAfterSec
		}
		writeJSON(w, status, body)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeError(w, http.StatusGatewayTimeout, "REQUEST_TIMEOUT", "连接官方反馈服务超时，请稍后重试")
		return
	}

	status := feedback.HTTPStatusFromError(err)
	switch {
	case errors.Is(err, feedback.ErrInvalidCode):
		writeError(w, status, "INVALID_CODE", diagnostics.SanitizeText(err.Error()))
	case errors.Is(err, feedback.ErrValidation):
		writeError(w, status, "VALIDATION_ERROR", diagnostics.SanitizeText(err.Error()))
	case errors.Is(err, feedback.ErrImageInvalid):
		writeError(w, status, "IMAGE_INVALID", diagnostics.SanitizeText(err.Error()))
	case errors.Is(err, feedback.ErrNotBound):
		writeError(w, status, "FEEDBACK_NOT_BOUND", diagnostics.SanitizeText(err.Error()))
	case errors.Is(err, feedback.ErrEmptyDiagnostics):
		writeError(w, status, "EMPTY_DIAGNOSTICS", diagnostics.SanitizeText(err.Error()))
	default:
		writeError(w, status, "FEEDBACK_ERROR", "反馈服务处理失败，请稍后重试")
	}
}

func feedbackErrorCodeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_REQUEST"
	case http.StatusUnauthorized:
		return "UNAUTHORIZED"
	case http.StatusForbidden:
		return "FORBIDDEN"
	case http.StatusConflict:
		return "CONFLICT"
	case http.StatusUnprocessableEntity:
		return "UNPROCESSABLE_ENTITY"
	case http.StatusRequestEntityTooLarge:
		return "PAYLOAD_TOO_LARGE"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusServiceUnavailable:
		return "SERVICE_UNAVAILABLE"
	default:
		return "FEEDBACK_API_ERROR"
	}
}
