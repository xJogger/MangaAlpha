package extmeta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	SyncPhaseReleaseAPI = "release_api"
	SyncPhaseDownload   = "download"
)

// SyncPhaseError tags an external metadata sync error with the failed stage
// ("release_api" or "download"), optionally retaining the initial release_api
// error when automatic fallback to downloadUrl also failed.
type SyncPhaseError struct {
	Phase         string
	Err           error
	ReleaseAPIErr error
}

func (e *SyncPhaseError) Error() string {
	if e == nil {
		return ""
	}
	if e.ReleaseAPIErr != nil {
		return fmt.Sprintf("release_api failed (%v); fallback download failed (%v)", e.ReleaseAPIErr, e.Err)
	}
	if e.Phase != "" && e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Phase, e.Err)
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Phase
}

func (e *SyncPhaseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func describeSyncPhaseCause(err error, phase string) string {
	if err == nil {
		return "未知错误"
	}
	var httpErr *HTTPStatusError
	if errors.As(err, &httpErr) {
		switch phase {
		case SyncPhaseReleaseAPI:
			if httpErr.IsRateLimited() {
				return fmt.Sprintf("GitHub Release API 触发匿名限流（HTTP %d）", httpErr.StatusCode)
			}
			switch httpErr.StatusCode {
			case http.StatusForbidden:
				return "GitHub Release API 返回 HTTP 403（可能触发限流或访问受限）"
			case http.StatusNotFound:
				return "Release API 返回 HTTP 404（未找到发布版本）"
			default:
				if httpErr.StatusCode >= 500 && httpErr.StatusCode <= 599 {
					return fmt.Sprintf("Release API 服务或网关异常（HTTP %d）", httpErr.StatusCode)
				}
				return fmt.Sprintf("Release API 返回 HTTP %d", httpErr.StatusCode)
			}
		case SyncPhaseDownload:
			if httpErr.IsRateLimited() {
				return fmt.Sprintf("元数据下载触发限流（HTTP %d）", httpErr.StatusCode)
			}
			switch httpErr.StatusCode {
			case http.StatusForbidden:
				return "元数据下载返回 HTTP 403（访问受限）"
			case http.StatusNotFound:
				return "元数据下载返回 HTTP 404（目标文件不存在）"
			default:
				if httpErr.StatusCode >= 500 && httpErr.StatusCode <= 599 {
					return fmt.Sprintf("元数据下载服务或网关异常（HTTP %d）", httpErr.StatusCode)
				}
				return fmt.Sprintf("元数据下载返回 HTTP %d", httpErr.StatusCode)
			}
		}
	}
	switch diagnostics.ClassifyError(err) {
	case "TIMEOUT":
		if phase == SyncPhaseReleaseAPI {
			return "请求 Release API 超时"
		}
		return "下载元数据文件超时"
	case "DNS_ERROR":
		if phase == SyncPhaseReleaseAPI {
			return "无法解析 Release API 域名"
		}
		return "无法解析元数据下载域名"
	case "TLS_ERROR":
		if phase == SyncPhaseReleaseAPI {
			return "与 Release API 建立 TLS 连接失败"
		}
		return "与下载服务器建立 TLS 连接失败"
	case "CONN_REFUSED":
		if phase == SyncPhaseReleaseAPI {
			return "连接 Release API 被拒绝"
		}
		return "连接下载服务器被拒绝"
	case "CONN_RESET":
		if phase == SyncPhaseReleaseAPI {
			return "请求 Release API 连接中断"
		}
		return "下载元数据文件时连接中断"
	case "SSRF_BLOCKED":
		return "目标地址被网络安全策略拦截"
	case "INVALID_PROXY_URL":
		return "网络代理 URL 无效"
	case "CANCELED":
		return "请求已取消"
	default:
		if phase == SyncPhaseReleaseAPI {
			return "检查版本失败"
		}
		return "下载文件失败"
	}
}

// DescribeError returns a user-facing message that contains only safe, categorized details.
func DescribeError(err error) string {
	var phaseErr *SyncPhaseError
	var httpErr *HTTPStatusError
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSSRFBlocked):
		return "目标地址被网络安全策略拦截。若路由器使用非标准 Fake-IP 地址段或将域名解析为局域网地址，请在网络代理设置中配置显式代理。"
	case errors.Is(err, ErrInvalidProxyURL):
		return "网络代理设置中的代理 URL 无效，请检查协议、主机和端口。"
	case errors.Is(err, ErrInvalidManifest):
		return "元数据仓库清单 JSON 无效，请使用 repo.json 的原始文件链接（Raw）。"
	case errors.Is(err, ErrInvalidConfig), errors.Is(err, ErrInvalidURL):
		return "元数据配置无效，请检查数据源设置。"
	case errors.Is(err, ErrCircuitOpen):
		return "上游封面请求触发熔断，请稍后重试。"
	case errors.As(err, &phaseErr):
		if errors.Is(phaseErr.Err, context.Canceled) {
			return "元数据请求已取消。"
		}
		if phaseErr.ReleaseAPIErr != nil {
			apiDesc := describeSyncPhaseCause(phaseErr.ReleaseAPIErr, SyncPhaseReleaseAPI)
			dlDesc := describeSyncPhaseCause(phaseErr.Err, SyncPhaseDownload)
			return fmt.Sprintf("版本检查阶段（release_api）失败：%s；自动回退至直链下载阶段（download）仍失败：%s。请在「元数据刮削」页配置网络代理或稍后重试。", apiDesc, dlDesc)
		}
		switch phaseErr.Phase {
		case SyncPhaseReleaseAPI:
			apiDesc := describeSyncPhaseCause(phaseErr.Err, SyncPhaseReleaseAPI)
			return fmt.Sprintf("版本检查阶段（release_api）失败：%s，请在「元数据刮削」页配置网络代理或稍后重试。", apiDesc)
		case SyncPhaseDownload:
			dlDesc := describeSyncPhaseCause(phaseErr.Err, SyncPhaseDownload)
			return fmt.Sprintf("直链下载阶段（download）失败：%s，请在「元数据刮削」页配置网络代理或稍后重试。", dlDesc)
		}
	case errors.As(err, &httpErr):
		if httpErr.IsRateLimited() {
			return fmt.Sprintf("上游返回 HTTP %d（触发限流），请配置网络代理或稍后重试。", httpErr.StatusCode)
		}
		return fmt.Sprintf("上游返回 HTTP %d，请检查元数据链接或稍后重试。", httpErr.StatusCode)
	case errors.Is(err, ErrUnavailable):
		return "元数据源暂不可用。"
	case errors.Is(err, ErrTooManyRedirects):
		return "上游重定向次数过多，请检查元数据链接。"
	case errors.As(err, &syntaxErr), errors.As(err, &typeErr):
		return "上游元数据 JSON 格式无效。"
	case errors.Is(err, os.ErrNotExist):
		return "找不到元数据文件，请检查数据源设置。"
	case errors.Is(err, os.ErrPermission):
		return "无法访问元数据文件，请检查文件权限。"
	}
	switch diagnostics.ClassifyError(err) {
	case "CANCELED":
		return "元数据请求已取消。"
	case "TIMEOUT":
		return "元数据请求超时，请检查网络或代理设置后重试。"
	case "DNS_ERROR":
		return "无法解析上游域名，请检查 DNS 或代理设置。"
	case "TLS_ERROR":
		return "与上游建立 TLS 连接失败，请检查证书或代理设置。"
	case "CONN_REFUSED":
		return "连接被拒绝，请检查上游服务和代理是否可用。"
	case "CONN_RESET":
		return "连接中断，请检查网络或代理设置后重试。"
	case "CHECKSUM_MISMATCH":
		return "元数据下载的校验和不匹配，请重新下载。"
	case "DB_ERROR":
		return "无法读取或索引元数据数据库，请检查数据源格式。"
	default:
		return "元数据操作失败，请检查数据源和网络设置。"
	}
}

func metadataDiagnostic(stage, action, level string, err error, proxyURL string) diagnostics.Event {
	event := diagnostics.Event{
		Component: "extmeta",
		Stage:     stage,
		Action:    action,
		Level:     level,
		Code:      diagnostics.ClassifyError(err),
		Meta:      make(map[string]any),
	}
	if err != nil {
		// Error strings can contain arbitrary upstream data. Use a fixed description
		// as the input to the log sanitizers.
		event.Detail = diagnostics.SanitizeText(bangumi.SanitizeProxyError(errors.New(DescribeError(err)), proxyURL))
	}
	var httpErr *HTTPStatusError
	if errors.As(err, &httpErr) {
		event.Meta["httpStatus"] = httpErr.StatusCode
	}
	return event
}
