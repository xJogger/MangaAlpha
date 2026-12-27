package cd2watch

// INVARIANT(§2.6, §5.15)

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
)

const (
	endpointGetSystemInfo  = "/clouddrive.CloudDriveFileSrv/GetSystemInfo"
	endpointGetMountPoints = "/clouddrive.CloudDriveFileSrv/GetMountPoints"
	endpointPushMessage    = "/clouddrive.CloudDriveFileSrv/PushMessage"

	grpcWebContentType = "application/grpc-web+proto"

	defaultStreamResponseHeaderTimeout = 30 * time.Second
)

var ErrInvalidBaseURL = errors.New("invalid CloudDrive2 base URL")

// ValidateBaseURL validates a CloudDrive2 endpoint URL.
// Only http/https schemes with a host are permitted; LAN and loopback IPs are explicitly allowed.
func ValidateBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: baseUrl is required", ErrInvalidBaseURL)
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "", fmt.Errorf("%w: control characters are not allowed", ErrInvalidBaseURL)
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidBaseURL, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: only http and https schemes are supported", ErrInvalidBaseURL)
	}
	if strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("%w: host is required", ErrInvalidBaseURL)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: embedded credentials in URL are not allowed", ErrInvalidBaseURL)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: query and fragment are not allowed", ErrInvalidBaseURL)
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	cleaned := u.String()
	if _, err := netguard.ValidatePinnedOriginURL(
		cleaned,
		netguard.WithAllowPrivateLAN(true),
		netguard.WithAllowLoopback(true),
	); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidBaseURL, err)
	}
	return cleaned, nil
}

// Client speaks pure standard-library HTTP/1.1 gRPC-Web to a CloudDrive2 instance.
type Client struct {
	baseURL      string
	token        string
	transport    *http.Transport
	unaryClient  *http.Client
	streamClient *http.Client
}

// noHTTPRedirect blocks 3xx auto-redirects so CloudDrive2 Bearer tokens are never leaked.
func noHTTPRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func validateGRPCWebContentType(h http.Header) error {
	rawCT := strings.TrimSpace(h.Get("Content-Type"))
	if rawCT == "" {
		return errors.New("CD2 响应缺少 Content-Type（期望 application/grpc-web*），请核对地址与端口是否为 CloudDrive2 gRPC-Web 接口")
	}
	mediaType, _, err := mime.ParseMediaType(rawCT)
	if err != nil {
		return fmt.Errorf("CD2 响应 Content-Type 非法（%q，期望 application/grpc-web*）", rawCT)
	}
	if !strings.HasPrefix(strings.ToLower(mediaType), "application/grpc-web") {
		return fmt.Errorf("CD2 响应 Content-Type 为 %q（期望 application/grpc-web*），请核对地址是否为 CloudDrive2 接口而非普通网页或反代错误页", mediaType)
	}
	return nil
}

func hasExplicitGRPCStatusOK(trailers map[string]string) bool {
	if len(trailers) == 0 {
		return false
	}
	return strings.TrimSpace(trailers["grpc-status"]) == "0"
}

// NewClient constructs a pooled HTTP/1.1 gRPC-Web client for CloudDrive2.
func NewClient(baseURL, token string, insecureTLS bool) (*Client, error) {
	return newClientWithOptions(baseURL, token, insecureTLS, defaultStreamResponseHeaderTimeout, nil)
}

func newClientWithOptions(
	baseURL, token string,
	insecureTLS bool,
	responseHeaderTimeout time.Duration,
	resolver netguard.IPResolver,
) (*Client, error) {
	cleanURL, err := ValidateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if responseHeaderTimeout <= 0 {
		responseHeaderTimeout = defaultStreamResponseHeaderTimeout
	}
	dialCtx, err := netguard.MakePinnedDialContext(
		cleanURL,
		&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		},
		resolver,
		netguard.WithAllowPrivateLAN(true),
		netguard.WithAllowLoopback(true),
	)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:       nil,
		DialContext: dialCtx,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: insecureTLS, //nolint:gosec // user-controlled LAN self-signed TLS toggle
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Client{
		baseURL:      cleanURL,
		token:        strings.TrimSpace(token),
		transport:    tr,
		unaryClient:  &http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: noHTTPRedirect},
		streamClient: &http.Client{Transport: tr, CheckRedirect: noHTTPRedirect},
	}, nil
}

// CloseIdleConnections releases idle transport connections.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

func (c *Client) newGRPCWebRequest(ctx context.Context, endpoint string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+endpoint, bytes.NewReader(EncodeGRPCWebFrame(nil)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", grpcWebContentType)
	req.Header.Set("Accept", grpcWebContentType)
	req.Header.Set("X-Grpc-Web", "1")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

func headerTrailers(h http.Header) map[string]string {
	status := strings.TrimSpace(h.Get("Grpc-Status"))
	if status == "" {
		return nil
	}
	return map[string]string{
		"grpc-status":  status,
		"grpc-message": strings.TrimSpace(h.Get("Grpc-Message")),
	}
}

func (c *Client) callUnary(ctx context.Context, endpoint string) ([]byte, error) {
	req, err := c.newGRPCWebRequest(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	resp, err := c.unaryClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return nil, fmt.Errorf("CD2 返回 HTTP %d 重定向，已拒绝自动跳转以防凭据泄露；请核对地址协议（如改用 https://）与端口", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, &GRPCStatusError{
				Code:    16,
				Message: fmt.Sprintf("HTTP %d", resp.StatusCode),
				Hint:    "请检查 CD2 API Token 是否有效且已勾选对应权限",
			}
		}
		return nil, fmt.Errorf("CD2 HTTP %d", resp.StatusCode)
	}
	hdrTrailers := headerTrailers(resp.Header)
	if err := ParseGRPCStatusError(hdrTrailers); err != nil {
		return nil, err
	}
	if err := validateGRPCWebContentType(resp.Header); err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, err
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxGRPCWebFrameBytes+64*1024))
	if err != nil {
		return nil, err
	}
	var payload []byte
	sawDataFrame := false
	sawOKTrailer := hasExplicitGRPCStatusOK(hdrTrailers)
	pos := 0
	for pos < len(raw) {
		frame, consumed, err := DecodeGRPCWebFrame(raw[pos:])
		if err != nil {
			return nil, err
		}
		pos += consumed
		if frame.IsTrailers {
			if err := ParseGRPCStatusError(frame.Trailers); err != nil {
				return nil, err
			}
			if hasExplicitGRPCStatusOK(frame.Trailers) {
				sawOKTrailer = true
			}
			continue
		}
		sawDataFrame = true
		payload = frame.Payload
	}
	respTrailers := headerTrailers(resp.Trailer)
	if err := ParseGRPCStatusError(respTrailers); err != nil {
		return nil, err
	}
	if hasExplicitGRPCStatusOK(respTrailers) {
		sawOKTrailer = true
	}
	if !sawDataFrame && !sawOKTrailer {
		return nil, errors.New("CD2 返回空 HTTP 200 响应（无有效 gRPC-Web 数据帧且无 grpc-status: 0），请核对地址与反代配置")
	}
	return payload, nil
}

// GetSystemInfo calls /clouddrive.CloudDriveFileSrv/GetSystemInfo.
func (c *Client) GetSystemInfo(ctx context.Context) (CloudDriveSystemInfo, error) {
	payload, err := c.callUnary(ctx, endpointGetSystemInfo)
	if err != nil {
		return CloudDriveSystemInfo{}, err
	}
	return DecodeSystemInfo(payload)
}

// GetMountPoints calls /clouddrive.CloudDriveFileSrv/GetMountPoints.
func (c *Client) GetMountPoints(ctx context.Context) ([]MountPoint, error) {
	payload, err := c.callUnary(ctx, endpointGetMountPoints)
	if err != nil {
		return nil, err
	}
	return DecodeMountPointsResult(payload)
}

// SubscribePushMessages opens the server-streaming /clouddrive.CloudDriveFileSrv/PushMessage
// endpoint and invokes onMessage for each decoded CloudDrivePushMessage until stream end or ctx cancel.
// onConnected (if non-nil) is invoked immediately after HTTP 200 headers are verified.
// Rejects 3xx redirects and empty 200 streams without grpc-status: 0.
func (c *Client) SubscribePushMessages(
	ctx context.Context,
	onConnected func(),
	onMessage func(CloudDrivePushMessage),
) error {
	req, err := c.newGRPCWebRequest(ctx, endpointPushMessage)
	if err != nil {
		return err
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return fmt.Errorf("CD2 PushMessage 返回 HTTP %d 重定向，已拒绝自动跳转以防凭据泄露；请核对地址协议（如改用 https://）与端口", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return &GRPCStatusError{
				Code:    16,
				Message: fmt.Sprintf("HTTP %d", resp.StatusCode),
				Hint:    "请检查 CD2 API Token 是否已勾选 Push Messages 权限",
			}
		}
		return fmt.Errorf("CD2 PushMessage HTTP %d", resp.StatusCode)
	}
	hdrTrailers := headerTrailers(resp.Header)
	if err := ParseGRPCStatusError(hdrTrailers); err != nil {
		return err
	}
	if err := validateGRPCWebContentType(resp.Header); err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return err
	}
	if onConnected != nil {
		onConnected()
	}

	sawDataFrame := false
	sawOKTrailer := hasExplicitGRPCStatusOK(hdrTrailers)
	for {
		frame, err := ReadGRPCWebFrame(resp.Body)
		if err != nil {
			if errors.Is(err, io.EOF) {
				respTrailers := headerTrailers(resp.Trailer)
				if tErr := ParseGRPCStatusError(respTrailers); tErr != nil {
					return tErr
				}
				if hasExplicitGRPCStatusOK(respTrailers) {
					sawOKTrailer = true
				}
				if !sawDataFrame && !sawOKTrailer {
					return errors.New("CD2 PushMessage 返回空 HTTP 200 响应后立即关闭（无有效消息帧且无 grpc-status: 0）")
				}
				return nil
			}
			return err
		}
		if frame.IsTrailers {
			if tErr := ParseGRPCStatusError(frame.Trailers); tErr != nil {
				return tErr
			}
			if hasExplicitGRPCStatusOK(frame.Trailers) {
				sawOKTrailer = true
			}
			if !sawDataFrame && !sawOKTrailer {
				return errors.New("CD2 PushMessage 收到空尾帧且缺少 grpc-status: 0")
			}
			return nil
		}
		msg, err := DecodePushMessage(frame.Payload)
		if err != nil {
			return err
		}
		sawDataFrame = true
		if onMessage != nil {
			onMessage(msg)
		}
	}
}
