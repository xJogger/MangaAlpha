package cd2watch

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	endpointGetSystemInfo  = "/clouddrive.CloudDriveFileSrv/GetSystemInfo"
	endpointGetMountPoints = "/clouddrive.CloudDriveFileSrv/GetMountPoints"
	endpointPushMessage    = "/clouddrive.CloudDriveFileSrv/PushMessage"

	grpcWebContentType = "application/grpc-web+proto"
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
	return u.String(), nil
}

// Client speaks pure standard-library HTTP/1.1 gRPC-Web to a CloudDrive2 instance.
type Client struct {
	baseURL      string
	token        string
	transport    *http.Transport
	unaryClient  *http.Client
	streamClient *http.Client
}

// NewClient constructs a pooled HTTP/1.1 gRPC-Web client for CloudDrive2.
func NewClient(baseURL, token string, insecureTLS bool) (*Client, error) {
	cleanURL, err := ValidateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: insecureTLS, //nolint:gosec // user-controlled LAN self-signed TLS toggle
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Client{
		baseURL:      cleanURL,
		token:        strings.TrimSpace(token),
		transport:    tr,
		unaryClient:  &http.Client{Transport: tr, Timeout: 15 * time.Second},
		streamClient: &http.Client{Transport: tr},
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
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, &GRPCStatusError{
				Code:    16,
				Message: fmt.Sprintf("HTTP %d", resp.StatusCode),
				Hint:    "请检查 CD2 API Token 是否有效且已勾选对应权限",
			}
		}
		return nil, fmt.Errorf("CD2 HTTP %d", resp.StatusCode)
	}
	if err := ParseGRPCStatusError(headerTrailers(resp.Header)); err != nil {
		return nil, err
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxGRPCWebFrameBytes+64*1024))
	if err != nil {
		return nil, err
	}
	var payload []byte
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
			continue
		}
		payload = frame.Payload
	}
	if err := ParseGRPCStatusError(headerTrailers(resp.Trailer)); err != nil {
		return nil, err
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
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return &GRPCStatusError{
				Code:    16,
				Message: fmt.Sprintf("HTTP %d", resp.StatusCode),
				Hint:    "请检查 CD2 API Token 是否已勾选 Push Messages 权限",
			}
		}
		return fmt.Errorf("CD2 PushMessage HTTP %d", resp.StatusCode)
	}
	if err := ParseGRPCStatusError(headerTrailers(resp.Header)); err != nil {
		return err
	}
	if onConnected != nil {
		onConnected()
	}

	for {
		frame, err := ReadGRPCWebFrame(resp.Body)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if tErr := ParseGRPCStatusError(headerTrailers(resp.Trailer)); tErr != nil {
					return tErr
				}
				return nil
			}
			return err
		}
		if frame.IsTrailers {
			if tErr := ParseGRPCStatusError(frame.Trailers); tErr != nil {
				return tErr
			}
			return nil
		}
		msg, err := DecodePushMessage(frame.Payload)
		if err != nil {
			return err
		}
		if onMessage != nil {
			onMessage(msg)
		}
	}
}
