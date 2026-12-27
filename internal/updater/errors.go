package updater

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"syscall"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/releasesig"
)

const (
	errReasonGitHubRateLimited   = "GitHub 接口匿名限流，请稍后重试或更换代理节点"
	errReasonUpstreamGateway     = "代理或远端网关返回错误"
	errMsgRollbackManualRecovery = "恢复旧程序失败，请手动从备份文件或官方发布页重新下载恢复"
)

var (
	// ErrRollbackFailed indicates automatic rollback after a failed swap or restart also failed.
	ErrRollbackFailed = errors.New("rollback to previous version failed")
	// ErrRollbackBackupMissing indicates the retained backup executable or release directory is missing during rollback.
	ErrRollbackBackupMissing = errors.New("rollback backup executable is missing")
	// ErrRollbackBackupCorrupted indicates the retained backup executable failed integrity verification during rollback.
	ErrRollbackBackupCorrupted = errors.New("rollback backup executable integrity check failed")

	// Path-free static Chinese apply pre-check errors preserved verbatim by FormatApplyFailure.
	errApplyExistingOldBackup        = newStaticApplyPrecheckError("上一次升级的旧程序文件仍然存在")
	errApplyUnsupportedUnixLayout    = newStaticApplyPrecheckError("不支持当前 Unix 自升级布局")
	errApplyCurrentDirChanged        = newStaticApplyPrecheckError("当前版本目录已被其他进程更改")
	errApplyInvalidReleaseTargetName = newStaticApplyPrecheckError("版本目录或程序文件名无效")
	errApplyTargetVersionDirExists   = newStaticApplyPrecheckError("目标版本目录已存在")
	errApplyCurrentLinkChanged       = newStaticApplyPrecheckError("当前版本链接已被其他进程更改")
)

type staticApplyPrecheckError struct {
	msg string
}

func (e *staticApplyPrecheckError) Error() string { return e.msg }

func newStaticApplyPrecheckError(msg string) error {
	return &staticApplyPrecheckError{msg: msg}
}

type githubHTTPStatusError struct {
	statusCode  int
	rateLimited bool
	stage       string
}

func newGitHubHTTPStatusError(stage string, resp *http.Response, body []byte) error {
	if resp == nil {
		return errors.New("empty HTTP response")
	}
	rateLimited := resp.StatusCode == http.StatusTooManyRequests
	if resp.StatusCode == http.StatusForbidden {
		if strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" {
			rateLimited = true
		} else if len(body) > 0 {
			lowerBody := strings.ToLower(string(body))
			if strings.Contains(lowerBody, "rate limit") || strings.Contains(lowerBody, "abuse detection") {
				rateLimited = true
			}
		}
	}
	return &githubHTTPStatusError{
		statusCode:  resp.StatusCode,
		rateLimited: rateLimited,
		stage:       stage,
	}
}

func (e *githubHTTPStatusError) Error() string {
	if e.stage != "" {
		return fmt.Sprintf("%s returned HTTP %d", e.stage, e.statusCode)
	}
	return fmt.Sprintf("GitHub release check returned HTTP %d", e.statusCode)
}

func (e *githubHTTPStatusError) isRateLimited() bool {
	return e.statusCode == http.StatusTooManyRequests || (e.statusCode == http.StatusForbidden && e.rateLimited)
}

func (e *githubHTTPStatusError) DiagnosticCode() string {
	if e.isRateLimited() {
		return "RATE_LIMITED"
	}
	switch e.statusCode {
	case http.StatusForbidden:
		return "HTTP_403"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "UPSTREAM_GATEWAY_ERROR"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusUnauthorized:
		return "AUTH_FAILED"
	default:
		return "HTTP_ERROR"
	}
}

// UpdateError reports a fixed operation description and an allowlisted reason.
// Do not pass external values such as paths, URLs, or subprocess output as the operation. INVARIANT(§5.12)
func UpdateError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return &updateError{operation: operation, cause: err}
}

type updateError struct {
	operation string
	cause     error
}

func (e *updateError) Error() string {
	return fmt.Sprintf("%s（%s）", e.operation, updateErrorReason(e.cause))
}

func (e *updateError) Unwrap() error { return e.cause }

func updateErrorReason(err error) string {
	var staticPrecheck *staticApplyPrecheckError
	if errors.As(err, &staticPrecheck) {
		return staticPrecheck.msg
	}
	switch {
	case errors.Is(err, os.ErrPermission):
		return "权限不足"
	case errors.Is(err, os.ErrNotExist):
		return "文件或目录不存在"
	case errors.Is(err, os.ErrExist):
		return "文件或目录已存在"
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT),
		errors.Is(err, ErrInsufficientDiskSpace), database.IsDiskFullError(err),
		(runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(112)) || errors.Is(err, syscall.Errno(39)))):
		return "磁盘空间不足"
	case errors.Is(err, syscall.EIO):
		return "磁盘 I/O 错误"
	case errors.Is(err, ErrRollbackBackupMissing):
		return "旧版本备份文件缺失，请手动重新下载官方正式版恢复"
	case errors.Is(err, ErrRollbackBackupCorrupted):
		return "旧版本备份文件已损坏，请手动重新下载官方正式版恢复"
	case errors.Is(err, ErrRollbackFailed):
		return "自动回滚失败，请手动恢复旧版本或重新下载官方正式版"
	case errors.Is(err, context.Canceled):
		return "操作已取消"
	case errors.Is(err, errUpdateChecksumMismatch):
		return "SHA-256 校验不匹配"
	case errors.Is(err, errReleaseSignatureMissing):
		return "镜像校验签名文件缺失，已拒绝下载"
	case errors.Is(err, errReleaseSignatureInvalid):
		return "发布包 Ed25519 签名校验失败，已拒绝安装"
	case errors.Is(err, errUntrustedSignedMirrorURL):
		return "加速镜像地址未通过安全白名单校验"
	case errors.Is(err, errMirrorAssetRejected):
		return "目标文件不符合官方加速镜像安全策略"
	case errors.Is(err, releasesig.ErrMirrorAssetTooLarge):
		return "安装包体积超过官方镜像安全上限"
	case errors.Is(err, errReleaseAssetPending):
		return "新版本安装包仍在构建发布中，请稍后重试"
	case errors.Is(err, errInvalidReleaseTag):
		return "远端返回了非正式发布版本标签"
	}

	var statusErr *githubHTTPStatusError
	if errors.As(err, &statusErr) {
		if statusErr.isRateLimited() {
			return errReasonGitHubRateLimited
		}
		switch statusErr.statusCode {
		case http.StatusForbidden, http.StatusUnauthorized:
			return "远端拒绝访问"
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return errReasonUpstreamGateway
		case http.StatusNotFound:
			return "所需资源不存在"
		}
	}

	if err != nil {
		lower := strings.ToLower(err.Error())
		switch {
		case strings.Contains(lower, "http 429"),
			strings.Contains(lower, "x-ratelimit-remaining: 0"),
			strings.Contains(lower, "rate limit"):
			return errReasonGitHubRateLimited
		case strings.Contains(lower, "http 403"):
			return "远端拒绝访问"
		case strings.Contains(lower, "http 502"),
			strings.Contains(lower, "http 503"),
			strings.Contains(lower, "http 504"):
			return errReasonUpstreamGateway
		}
	}

	switch diagnostics.ClassifyError(err) {
	case "TIMEOUT":
		return "操作超时"
	case "DNS_ERROR":
		return "域名解析失败"
	case "TLS_ERROR":
		return "TLS 校验失败"
	case "CONN_REFUSED", "CONN_RESET":
		return "网络连接中断或被拒绝"
	case "AUTH_FAILED":
		return "远端拒绝访问"
	case "NOT_FOUND":
		return "所需资源不存在"
	case "RATE_LIMITED":
		return errReasonGitHubRateLimited
	default:
		return "操作未完成"
	}
}
