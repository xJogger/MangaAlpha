package feedback

// INVARIANT(§5.6)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

const (
	// DefaultEndpoint is the locked official production feedback endpoint.
	// It is intentionally NEVER overridable via environment variables to prevent
	// container env tampering from exfiltrating diagnostic logs.
	DefaultEndpoint = "https://malpha.cc/api/feedback/v1"

	defaultHTTPTimeout    = 30 * time.Second
	maxWorkerResponseSize = 1 << 20 // 1 MiB
)

// APIError represents an error returned by the remote feedback Worker or transport layer.
type APIError struct {
	StatusCode    int
	Code          string
	Message       string
	RetryAfterSec int
	Err           error
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return defaultChineseStatusMessage(e.StatusCode, e.RetryAfterSec)
}

func (e *APIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// DiagnosticCode satisfies diagnostics.ClassifyError without exposing raw payloads.
func (e *APIError) DiagnosticCode() string {
	if e == nil {
		return "ERROR"
	}
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "AUTH_FAILED"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusServiceUnavailable:
		return "SERVICE_UNAVAILABLE"
	}
	if e.Code != "" {
		return diagnostics.SanitizeToken(strings.ToUpper(e.Code))
	}
	if e.Err != nil {
		return diagnostics.ClassifyError(e.Err)
	}
	return "FEEDBACK_API_ERROR"
}

// HTTPStatusFromError maps package errors to appropriate HTTP status codes for API handlers.
// HTTP 401 is strictly reserved for local MangaAlpha authentication so remote feedback
// code errors never kick administrators out of the admin session.
func HTTPStatusFromError(err error) int {
	if err == nil {
		return http.StatusOK
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return http.StatusUnprocessableEntity
		case http.StatusBadRequest,
			http.StatusNotFound,
			http.StatusConflict,
			http.StatusRequestEntityTooLarge,
			http.StatusUnprocessableEntity,
			http.StatusTooManyRequests,
			http.StatusServiceUnavailable:
			return apiErr.StatusCode
		default:
			if apiErr.StatusCode >= 500 {
				return http.StatusBadGateway
			}
			return http.StatusServiceUnavailable
		}
	}
	switch {
	case errors.Is(err, ErrInvalidCode),
		errors.Is(err, ErrValidation),
		errors.Is(err, ErrImageInvalid),
		errors.Is(err, ErrEmptyDiagnostics):
		return http.StatusBadRequest
	case errors.Is(err, ErrNotBound):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

type workerEnvelope struct {
	OK            *bool           `json:"ok"`
	Code          string          `json:"code"`
	Message       string          `json:"message"`
	RetryAfterSec int             `json:"retryAfterSec"`
	Data          json.RawMessage `json:"data,omitempty"`
}

func feedbackCheckRedirect(base func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if base != nil {
			if err := base(req, via); err != nil {
				return err
			}
		}
		if netguard.ShouldStripRedirectHeaders(req, via) {
			netguard.StripSensitiveRedirectHeaders(req.Header)
			req.Header.Del(HeaderFeedbackCode)
		}
		return nil
	}
}

func (s *Service) httpClient(ctx context.Context) *http.Client {
	if s.customHTTPClient != nil {
		return s.customHTTPClient
	}
	var proxyURL string
	if s.proxyURLProvider != nil {
		proxyURL = strings.TrimSpace(s.proxyURLProvider(ctx))
	}

	s.clientMu.Lock()
	if s.cachedClient != nil && s.cachedProxy == proxyURL {
		client := s.cachedClient
		s.clientMu.Unlock()
		return client
	}
	next := extmeta.NewSafeHTTPClient(proxyURL, s.timeout)
	next.CheckRedirect = feedbackCheckRedirect(next.CheckRedirect)
	prev := s.cachedClient
	s.cachedClient = next
	s.cachedProxy = proxyURL
	s.clientMu.Unlock()

	if prev != nil {
		prev.CloseIdleConnections()
	}
	return next
}

func (s *Service) clientHeaderValue() string {
	return fmt.Sprintf("%s (%s/%s)", s.appVersion, runtime.GOOS, runtime.GOARCH)
}

func (s *Service) doJSONRequest(
	ctx context.Context,
	method string,
	path string,
	canonicalCode string,
	contentType string,
	body io.Reader,
	extraHeaders map[string]string,
) (json.RawMessage, error) {
	reqURL := s.endpoint + path
	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return nil, &APIError{
			StatusCode: 0,
			Code:       "REQUEST_BUILD_FAILED",
			Message:    "构造反馈服务请求失败",
			Err:        err,
		}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set(HeaderFeedbackCode, canonicalCode)
	req.Header.Set(HeaderClient, s.clientHeaderValue())
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extraHeaders {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := s.httpClient(ctx).Do(req)
	if err != nil {
		return nil, classifyTransportError(err)
	}
	defer resp.Body.Close()

	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseSize+1))
	if readErr != nil {
		if errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded) {
			return nil, classifyTransportError(readErr)
		}
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Code:       "RESPONSE_READ_FAILED",
			Message:    "读取官方反馈服务响应失败，请稍后重试",
			Err:        readErr,
		}
	}
	if len(rawBody) > maxWorkerResponseSize {
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Code:       "RESPONSE_TOO_LARGE",
			Message:    "官方反馈服务响应体过大",
		}
	}

	var env workerEnvelope
	parsedJSON := json.Unmarshal(rawBody, &env) == nil
	retryAfter := env.RetryAfterSec
	if retryAfter <= 0 {
		retryAfter = parseRetryAfterHeader(resp.Header.Get("Retry-After"), s.now())
	}

	isErrStatus := resp.StatusCode < 200 || resp.StatusCode >= 300
	isErrEnvelope := parsedJSON && env.OK != nil && !*env.OK
	if isErrStatus || isErrEnvelope {
		statusCode := resp.StatusCode
		if statusCode >= 200 && statusCode < 300 {
			statusCode = http.StatusBadRequest
		}
		code := diagnostics.SanitizeToken(env.Code)
		msg := buildChineseAPIErrorMessage(statusCode, code, env.Message, retryAfter)
		return nil, &APIError{
			StatusCode:    statusCode,
			Code:          code,
			Message:       msg,
			RetryAfterSec: retryAfter,
		}
	}

	if !parsedJSON {
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Code:       "INVALID_RESPONSE",
			Message:    "官方反馈服务返回了无法解析的响应",
		}
	}

	// Support both flat payload ({ok:true, ...}) and nested payload ({ok:true, data:{...}}).
	trimmedData := bytesTrimSpace(env.Data)
	if len(trimmedData) > 0 && trimmedData[0] == '{' {
		return trimmedData, nil
	}
	return json.RawMessage(rawBody), nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func classifyTransportError(err error) *APIError {
	if errors.Is(err, context.Canceled) {
		return &APIError{Code: "CANCELED", Message: "请求已取消", Err: err}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &APIError{Code: "TIMEOUT", Message: "连接官方反馈服务超时，请检查网络或代理设置", Err: err}
	}
	if errors.Is(err, extmeta.ErrInvalidProxyURL) {
		return &APIError{Code: "INVALID_PROXY_URL", Message: "网络代理地址格式无效，请检查代理配置", Err: err}
	}
	if errors.Is(err, extmeta.ErrSSRFBlocked) {
		return &APIError{Code: "SSRF_BLOCKED", Message: "连接目标被安全策略拦截", Err: err}
	}
	return &APIError{
		Code:    diagnostics.ClassifyError(err),
		Message: "无法连接官方反馈服务，请检查网络或代理设置",
		Err:     err,
	}
}

func parseRetryAfterHeader(raw string, now time.Time) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil {
		if secs > 0 {
			return secs
		}
		return 0
	}
	if ts, err := http.ParseTime(s); err == nil {
		delta := int(ts.Sub(now).Seconds())
		if delta > 0 {
			return delta
		}
	}
	return 0
}

func buildChineseAPIErrorMessage(statusCode int, code, rawMsg string, retryAfterSec int) string {
	cleanMsg := diagnostics.SanitizeText(rawMsg)
	if cleanMsg != "" && containsNonASCII(cleanMsg) {
		return cleanMsg
	}
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "INVALID_CODE", "CODE_NOT_FOUND", "UNAUTHORIZED":
		return "反馈码无效或不存在，请核对后重新绑定"
	case "CODE_REVOKED", "CODE_DISABLED", "FORBIDDEN":
		return "当前反馈码已被禁用或无权限，请联系维护者"
	case "RATE_LIMITED", "QUOTA_EXCEEDED":
		if retryAfterSec > 0 {
			return fmt.Sprintf("提交过于频繁或已达今日配额，请在 %d 秒后重试", retryAfterSec)
		}
		return "提交过于频繁或已达当前配额上限，请稍后再试"
	case "SERVICE_UNAVAILABLE", "MAINTENANCE":
		return "官方反馈服务暂时维护或繁忙，请稍后再试"
	}
	base := defaultChineseStatusMessage(statusCode, retryAfterSec)
	if cleanMsg != "" && statusCode == http.StatusBadRequest {
		return base + "：" + cleanMsg
	}
	return base
}

func defaultChineseStatusMessage(statusCode, retryAfterSec int) string {
	switch statusCode {
	case http.StatusBadRequest:
		return "请求参数无效，请检查后重试"
	case http.StatusUnauthorized:
		return "反馈码无效或已失效，请检查并重新绑定"
	case http.StatusForbidden:
		return "当前反馈码已被禁用或无权限执行此操作"
	case http.StatusRequestEntityTooLarge:
		return "提交内容或附件体积超出限制"
	case http.StatusUnprocessableEntity:
		return "反馈内容校验未通过，请检查后重试"
	case http.StatusTooManyRequests:
		if retryAfterSec > 0 {
			return fmt.Sprintf("请求过于频繁，请在 %d 秒后重试", retryAfterSec)
		}
		return "请求过于频繁，请稍后重试"
	case http.StatusServiceUnavailable:
		return "官方反馈服务暂时维护或繁忙，请稍后重试"
	default:
		if statusCode >= 500 {
			return "官方反馈服务暂时不可用，请稍后重试"
		}
		return "官方反馈服务请求失败，请稍后重试"
	}
}

func containsNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func sanitizeEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultEndpoint
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return DefaultEndpoint
	}
	return strings.TrimRight(trimmed, "/")
}
