package cd2watch

/*
CloudDrive2 gRPC-Web Protobuf Wire Contract (subset of official clouddrive.proto):

service CloudDriveFileSrv {
  rpc GetSystemInfo (google.protobuf.Empty) returns (CloudDriveSystemInfo);
  rpc GetMountPoints (google.protobuf.Empty) returns (GetMountPointsResult);
  rpc PushMessage (google.protobuf.Empty) returns (stream CloudDrivePushMessage);
}

Endpoints (HTTP/1.1 POST, Content-Type: application/grpc-web+proto, X-Grpc-Web: 1):
  /clouddrive.CloudDriveFileSrv/GetSystemInfo
  /clouddrive.CloudDriveFileSrv/GetMountPoints
  /clouddrive.CloudDriveFileSrv/PushMessage

message CloudDriveSystemInfo {
  bool IsLogin = 1;
  string UserName = 2;
  bool SystemReady = 3;
  string SystemMessage = 4;
}

message MountPoint {
  string mountPoint = 1;
  string sourceDir = 2;
  bool isMounted = 9;
  string name = 11;
}

message GetMountPointsResult {
  repeated MountPoint mountPoints = 1;
}

enum FileSystemChangeType {
  CREATE = 0;
  DELETE = 1;
  RENAME = 2;
  MODIFY = 3;
}

message FileSystemChange {
  FileSystemChangeType changeType = 1;
  bool isDirectory = 2;
  string path = 3;
  string newPath = 4;
}

enum PushMessageType {
  // ...
  FILE_SYSTEM_CHANGE = 4;
}

message CloudDrivePushMessage {
  PushMessageType messageType = 1;
  // ...
  FileSystemChange fileSystemChange = 5;
}
*/

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
)

const (
	// MaxGRPCWebFrameBytes caps any single gRPC-Web data or trailers frame to 4 MiB.
	MaxGRPCWebFrameBytes = 4 << 20

	grpcWebFlagData       byte = 0x00
	grpcWebFlagCompressed byte = 0x01
	grpcWebFlagTrailers   byte = 0x80

	PushMessageTypeFileSystemChange uint64 = 4

	ChangeCreate uint64 = 0
	ChangeDelete uint64 = 1
	ChangeRename uint64 = 2
	ChangeModify uint64 = 3
)

var (
	ErrMalformedProto        = errors.New("malformed protobuf wire payload")
	ErrMalformedGRPCWebFrame = errors.New("malformed gRPC-Web frame")
	ErrFrameTooLarge         = errors.New("gRPC-Web frame exceeds 4 MiB limit")
	ErrCompressedFrame       = errors.New("compressed gRPC-Web frames are not supported")
)

// CloudDriveSystemInfo represents CloudDrive2's GetSystemInfo response.
type CloudDriveSystemInfo struct {
	IsLogin       bool   `json:"isLogin"`
	UserName      string `json:"userName"`
	SystemReady   bool   `json:"systemReady"`
	SystemMessage string `json:"systemMessage"`
}

// MountPoint represents a single mount point from GetMountPointsResult.
type MountPoint struct {
	MountPoint string `json:"mountPoint"`
	SourceDir  string `json:"sourceDir"`
	IsMounted  bool   `json:"isMounted"`
	Name       string `json:"name"`
}

// FileSystemChange represents a CloudDrive2 FileSystemChange push event.
type FileSystemChange struct {
	ChangeType  uint64
	IsDirectory bool
	Path        string
	NewPath     string
}

// CloudDrivePushMessage represents a single pushed frame from PushMessage stream.
type CloudDrivePushMessage struct {
	MessageType      uint64
	FileSystemChange *FileSystemChange
}

// GRPCWebFrame represents one decoded gRPC-Web data or trailers frame.
type GRPCWebFrame struct {
	Flag       byte
	Payload    []byte
	IsTrailers bool
	Trailers   map[string]string
}

// GRPCStatusError represents a non-zero gRPC status returned in HTTP headers or 0x80 trailers.
type GRPCStatusError struct {
	Code    int
	Message string
	Hint    string
}

func (e *GRPCStatusError) Error() string {
	if e.Hint != "" {
		if e.Message != "" {
			return fmt.Sprintf("gRPC status %d (%s): %s", e.Code, e.Message, e.Hint)
		}
		return fmt.Sprintf("gRPC status %d: %s", e.Code, e.Hint)
	}
	if e.Message != "" {
		return fmt.Sprintf("gRPC status %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("gRPC status %d", e.Code)
}

// IsAuthOrPermissionError reports whether err is gRPC UNAUTHENTICATED (16) or PERMISSION_DENIED (7).
func IsAuthOrPermissionError(err error) bool {
	var st *GRPCStatusError
	if errors.As(err, &st) {
		return st.Code == 16 || st.Code == 7
	}
	return false
}

// ParseGRPCStatusError converts gRPC-Web trailers/headers into a structured error when grpc-status != 0.
func ParseGRPCStatusError(trailers map[string]string) error {
	if len(trailers) == 0 {
		return nil
	}
	rawStatus := strings.TrimSpace(trailers["grpc-status"])
	if rawStatus == "" || rawStatus == "0" {
		return nil
	}
	code, err := strconv.Atoi(rawStatus)
	if err != nil {
		return &GRPCStatusError{Code: -1, Message: rawStatus}
	}
	if code == 0 {
		return nil
	}
	msg := strings.TrimSpace(trailers["grpc-message"])
	if msg != "" {
		if unescaped, uErr := url.PathUnescape(msg); uErr == nil {
			msg = unescaped
		}
	}
	hint := ""
	if code == 16 || code == 7 {
		hint = "请检查 CD2 API Token 是否已勾选 Push Messages 权限"
	}
	return &GRPCStatusError{
		Code:    code,
		Message: msg,
		Hint:    hint,
	}
}

// EncodeGRPCWebFrame wraps a protobuf payload into a single uncompressed gRPC-Web data frame.
func EncodeGRPCWebFrame(payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	out[0] = grpcWebFlagData
	binary.BigEndian.PutUint32(out[1:5], uint32(len(payload)))
	copy(out[5:], payload)
	return out
}

// EncodeGRPCWebTrailers encodes header key/value pairs into an uncompressed gRPC-Web 0x80 trailers frame.
func EncodeGRPCWebTrailers(trailers map[string]string) []byte {
	var b strings.Builder
	for k, v := range trailers {
		b.WriteString(strings.ToLower(strings.TrimSpace(k)))
		b.WriteString(": ")
		b.WriteString(v)
		b.WriteString("\r\n")
	}
	raw := []byte(b.String())
	out := make([]byte, 5+len(raw))
	out[0] = grpcWebFlagTrailers
	binary.BigEndian.PutUint32(out[1:5], uint32(len(raw)))
	copy(out[5:], raw)
	return out
}

// DecodeGRPCWebFrame decodes one gRPC-Web frame from raw and returns the frame plus consumed byte count.
func DecodeGRPCWebFrame(raw []byte) (GRPCWebFrame, int, error) {
	if len(raw) < 5 {
		return GRPCWebFrame{}, 0, ErrMalformedGRPCWebFrame
	}
	flag := raw[0]
	if flag&grpcWebFlagCompressed != 0 {
		return GRPCWebFrame{}, 0, ErrCompressedFrame
	}
	if flag != grpcWebFlagData && flag != grpcWebFlagTrailers {
		return GRPCWebFrame{}, 0, ErrMalformedGRPCWebFrame
	}
	length := binary.BigEndian.Uint32(raw[1:5])
	if uint64(length) > MaxGRPCWebFrameBytes {
		return GRPCWebFrame{}, 0, ErrFrameTooLarge
	}
	total := 5 + int(length)
	if total > len(raw) {
		return GRPCWebFrame{}, 0, ErrMalformedGRPCWebFrame
	}
	payload := raw[5:total]
	frame := GRPCWebFrame{
		Flag:       flag,
		Payload:    payload,
		IsTrailers: flag == grpcWebFlagTrailers,
	}
	if frame.IsTrailers {
		frame.Trailers = parseGRPCWebTrailers(payload)
	}
	return frame, total, nil
}

// ReadGRPCWebFrame reads the next complete gRPC-Web frame from r (returns io.EOF cleanly on stream end).
func ReadGRPCWebFrame(r io.Reader) (GRPCWebFrame, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return GRPCWebFrame{}, err
	}
	flag := hdr[0]
	if flag&grpcWebFlagCompressed != 0 {
		return GRPCWebFrame{}, ErrCompressedFrame
	}
	if flag != grpcWebFlagData && flag != grpcWebFlagTrailers {
		return GRPCWebFrame{}, ErrMalformedGRPCWebFrame
	}
	length := binary.BigEndian.Uint32(hdr[1:5])
	if uint64(length) > MaxGRPCWebFrameBytes {
		return GRPCWebFrame{}, ErrFrameTooLarge
	}
	var payload []byte
	if length > 0 {
		payload = make([]byte, length)
		if _, err := io.ReadFull(r, payload); err != nil {
			if errors.Is(err, io.EOF) {
				return GRPCWebFrame{}, io.ErrUnexpectedEOF
			}
			return GRPCWebFrame{}, err
		}
	}
	frame := GRPCWebFrame{
		Flag:       flag,
		Payload:    payload,
		IsTrailers: flag == grpcWebFlagTrailers,
	}
	if frame.IsTrailers {
		frame.Trailers = parseGRPCWebTrailers(payload)
	}
	return frame, nil
}

func parseGRPCWebTrailers(raw []byte) map[string]string {
	out := make(map[string]string)
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := strings.TrimSpace(line[colon+1:])
		if key != "" {
			out[key] = val
		}
	}
	return out
}

// --- Pure Go Protobuf Wire Primitives ---

func consumeVarint(b []byte) (uint64, int, error) {
	var v uint64
	var shift uint
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		if i == 9 && c > 1 {
			return 0, 0, ErrMalformedProto
		}
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v, i + 1, nil
		}
		shift += 7
	}
	return 0, 0, ErrMalformedProto
}

func consumeTag(b []byte) (fieldNum uint64, wireType uint8, n int, err error) {
	v, n, err := consumeVarint(b)
	if err != nil {
		return 0, 0, 0, err
	}
	fieldNum = v >> 3
	wireType = uint8(v & 0x7)
	if fieldNum == 0 || fieldNum > (1<<29)-1 {
		return 0, 0, 0, ErrMalformedProto
	}
	return fieldNum, wireType, n, nil
}

func consumeBytes(b []byte) ([]byte, int, error) {
	length, n, err := consumeVarint(b)
	if err != nil {
		return nil, 0, err
	}
	// Reject negative lengths (encoded as large uint64) or lengths exceeding remaining slice.
	if length > uint64(len(b)-n) {
		return nil, 0, ErrMalformedProto
	}
	end := n + int(length)
	return b[n:end], end, nil
}

// skipUnknownWireField safely skips protobuf wire types 0, 1, 2, and 5.
// Wire types 3/4 (deprecated groups), out-of-bounds lengths, or truncated fields return ErrMalformedProto.
func skipUnknownWireField(b []byte, wireType uint8) (int, error) {
	switch wireType {
	case 0: // Varint
		_, n, err := consumeVarint(b)
		return n, err
	case 1: // 64-bit
		if len(b) < 8 {
			return 0, ErrMalformedProto
		}
		return 8, nil
	case 2: // Length-delimited
		_, n, err := consumeBytes(b)
		return n, err
	case 5: // 32-bit
		if len(b) < 4 {
			return 0, ErrMalformedProto
		}
		return 4, nil
	default: // 3 (SGROUP), 4 (EGROUP), or invalid >5
		return 0, ErrMalformedProto
	}
}

// DecodePushMessage decodes a CloudDrivePushMessage protobuf payload.
func DecodePushMessage(data []byte) (CloudDrivePushMessage, error) {
	var msg CloudDrivePushMessage
	pos := 0
	for pos < len(data) {
		fieldNum, wireType, n, err := consumeTag(data[pos:])
		if err != nil {
			return CloudDrivePushMessage{}, err
		}
		pos += n
		switch {
		case fieldNum == 1 && wireType == 0:
			v, vn, err := consumeVarint(data[pos:])
			if err != nil {
				return CloudDrivePushMessage{}, err
			}
			msg.MessageType = v
			pos += vn
		case fieldNum == 5 && wireType == 2:
			sub, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return CloudDrivePushMessage{}, err
			}
			fsc, err := DecodeFileSystemChange(sub)
			if err != nil {
				return CloudDrivePushMessage{}, err
			}
			msg.FileSystemChange = &fsc
			pos += sn
		default:
			sn, err := skipUnknownWireField(data[pos:], wireType)
			if err != nil {
				return CloudDrivePushMessage{}, err
			}
			pos += sn
		}
	}
	return msg, nil
}

// DecodeFileSystemChange decodes a FileSystemChange protobuf payload.
func DecodeFileSystemChange(data []byte) (FileSystemChange, error) {
	var fsc FileSystemChange
	pos := 0
	for pos < len(data) {
		fieldNum, wireType, n, err := consumeTag(data[pos:])
		if err != nil {
			return FileSystemChange{}, err
		}
		pos += n
		switch {
		case fieldNum == 1 && wireType == 0:
			v, vn, err := consumeVarint(data[pos:])
			if err != nil {
				return FileSystemChange{}, err
			}
			fsc.ChangeType = v
			pos += vn
		case fieldNum == 2 && wireType == 0:
			v, vn, err := consumeVarint(data[pos:])
			if err != nil {
				return FileSystemChange{}, err
			}
			fsc.IsDirectory = v != 0
			pos += vn
		case fieldNum == 3 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return FileSystemChange{}, err
			}
			fsc.Path = string(raw)
			pos += sn
		case fieldNum == 4 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return FileSystemChange{}, err
			}
			fsc.NewPath = string(raw)
			pos += sn
		default:
			sn, err := skipUnknownWireField(data[pos:], wireType)
			if err != nil {
				return FileSystemChange{}, err
			}
			pos += sn
		}
	}
	return fsc, nil
}

// DecodeSystemInfo decodes a CloudDriveSystemInfo protobuf payload.
func DecodeSystemInfo(data []byte) (CloudDriveSystemInfo, error) {
	var info CloudDriveSystemInfo
	pos := 0
	for pos < len(data) {
		fieldNum, wireType, n, err := consumeTag(data[pos:])
		if err != nil {
			return CloudDriveSystemInfo{}, err
		}
		pos += n
		switch {
		case fieldNum == 1 && wireType == 0:
			v, vn, err := consumeVarint(data[pos:])
			if err != nil {
				return CloudDriveSystemInfo{}, err
			}
			info.IsLogin = v != 0
			pos += vn
		case fieldNum == 2 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return CloudDriveSystemInfo{}, err
			}
			info.UserName = string(raw)
			pos += sn
		case fieldNum == 3 && wireType == 0:
			v, vn, err := consumeVarint(data[pos:])
			if err != nil {
				return CloudDriveSystemInfo{}, err
			}
			info.SystemReady = v != 0
			pos += vn
		case fieldNum == 4 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return CloudDriveSystemInfo{}, err
			}
			info.SystemMessage = string(raw)
			pos += sn
		default:
			sn, err := skipUnknownWireField(data[pos:], wireType)
			if err != nil {
				return CloudDriveSystemInfo{}, err
			}
			pos += sn
		}
	}
	return info, nil
}

// DecodeMountPointsResult decodes a GetMountPointsResult protobuf payload.
func DecodeMountPointsResult(data []byte) ([]MountPoint, error) {
	out := make([]MountPoint, 0)
	pos := 0
	for pos < len(data) {
		fieldNum, wireType, n, err := consumeTag(data[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if fieldNum == 1 && wireType == 2 {
			sub, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return nil, err
			}
			mp, err := decodeMountPoint(sub)
			if err != nil {
				return nil, err
			}
			out = append(out, mp)
			pos += sn
			continue
		}
		sn, err := skipUnknownWireField(data[pos:], wireType)
		if err != nil {
			return nil, err
		}
		pos += sn
	}
	return out, nil
}

func decodeMountPoint(data []byte) (MountPoint, error) {
	var mp MountPoint
	pos := 0
	for pos < len(data) {
		fieldNum, wireType, n, err := consumeTag(data[pos:])
		if err != nil {
			return MountPoint{}, err
		}
		pos += n
		switch {
		case fieldNum == 1 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return MountPoint{}, err
			}
			mp.MountPoint = string(raw)
			pos += sn
		case fieldNum == 2 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return MountPoint{}, err
			}
			mp.SourceDir = string(raw)
			pos += sn
		case fieldNum == 9 && wireType == 0:
			v, vn, err := consumeVarint(data[pos:])
			if err != nil {
				return MountPoint{}, err
			}
			mp.IsMounted = v != 0
			pos += vn
		case fieldNum == 11 && wireType == 2:
			raw, sn, err := consumeBytes(data[pos:])
			if err != nil {
				return MountPoint{}, err
			}
			mp.Name = string(raw)
			pos += sn
		default:
			sn, err := skipUnknownWireField(data[pos:], wireType)
			if err != nil {
				return MountPoint{}, err
			}
			pos += sn
		}
	}
	return mp, nil
}

// --- Wire Encoders (used by tests and fuzz seed construction) ---

func appendVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func appendTag(dst []byte, fieldNum uint64, wireType uint8) []byte {
	return appendVarint(dst, (fieldNum<<3)|uint64(wireType))
}

func appendBytesField(dst []byte, fieldNum uint64, data []byte) []byte {
	dst = appendTag(dst, fieldNum, 2)
	dst = appendVarint(dst, uint64(len(data)))
	return append(dst, data...)
}

func appendVarintField(dst []byte, fieldNum uint64, v uint64) []byte {
	dst = appendTag(dst, fieldNum, 0)
	return appendVarint(dst, v)
}

func boolToUint64(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// EncodeFileSystemChange encodes a FileSystemChange message into protobuf wire bytes.
func EncodeFileSystemChange(fsc FileSystemChange) []byte {
	var b []byte
	if fsc.ChangeType != 0 {
		b = appendVarintField(b, 1, fsc.ChangeType)
	}
	if fsc.IsDirectory {
		b = appendVarintField(b, 2, 1)
	}
	if fsc.Path != "" {
		b = appendBytesField(b, 3, []byte(fsc.Path))
	}
	if fsc.NewPath != "" {
		b = appendBytesField(b, 4, []byte(fsc.NewPath))
	}
	return b
}

// EncodePushMessage encodes a CloudDrivePushMessage into protobuf wire bytes.
func EncodePushMessage(msg CloudDrivePushMessage) []byte {
	var b []byte
	if msg.MessageType != 0 {
		b = appendVarintField(b, 1, msg.MessageType)
	}
	if msg.FileSystemChange != nil {
		b = appendBytesField(b, 5, EncodeFileSystemChange(*msg.FileSystemChange))
	}
	return b
}

// EncodeSystemInfo encodes a CloudDriveSystemInfo into protobuf wire bytes.
func EncodeSystemInfo(info CloudDriveSystemInfo) []byte {
	var b []byte
	if info.IsLogin {
		b = appendVarintField(b, 1, boolToUint64(info.IsLogin))
	}
	if info.UserName != "" {
		b = appendBytesField(b, 2, []byte(info.UserName))
	}
	if info.SystemReady {
		b = appendVarintField(b, 3, boolToUint64(info.SystemReady))
	}
	if info.SystemMessage != "" {
		b = appendBytesField(b, 4, []byte(info.SystemMessage))
	}
	return b
}

// EncodeMountPointsResult encodes GetMountPointsResult into protobuf wire bytes.
func EncodeMountPointsResult(points []MountPoint) []byte {
	var b []byte
	for _, mp := range points {
		var sub []byte
		if mp.MountPoint != "" {
			sub = appendBytesField(sub, 1, []byte(mp.MountPoint))
		}
		if mp.SourceDir != "" {
			sub = appendBytesField(sub, 2, []byte(mp.SourceDir))
		}
		if mp.IsMounted {
			sub = appendVarintField(sub, 9, 1)
		}
		if mp.Name != "" {
			sub = appendBytesField(sub, 11, []byte(mp.Name))
		}
		b = appendBytesField(b, 1, sub)
	}
	return b
}
