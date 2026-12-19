package cd2watch

import "testing"

func FuzzDecodeCD2PushFrame(f *testing.F) {
	// Valid seeds: data frames, trailers frames, unknown wire fields, malformed edges.
	f.Add(EncodeGRPCWebFrame(EncodePushMessage(CloudDrivePushMessage{
		MessageType: PushMessageTypeFileSystemChange,
		FileSystemChange: &FileSystemChange{
			ChangeType:  ChangeCreate,
			IsDirectory: false,
			Path:        "/115/Manga/SeriesA/Vol01.cbz",
		},
	})))
	f.Add(EncodeGRPCWebFrame(EncodePushMessage(CloudDrivePushMessage{
		MessageType: PushMessageTypeFileSystemChange,
		FileSystemChange: &FileSystemChange{
			ChangeType:  ChangeRename,
			IsDirectory: true,
			Path:        "/115/Manga/Old",
			NewPath:     "/115/Manga/New",
		},
	})))
	f.Add(EncodeGRPCWebTrailers(map[string]string{
		"grpc-status":  "16",
		"grpc-message": "unauthorized%20token",
	}))
	f.Add(EncodeGRPCWebFrame(EncodeSystemInfo(CloudDriveSystemInfo{
		IsLogin:       true,
		UserName:      "user",
		SystemReady:   true,
		SystemMessage: "ok",
	})))
	f.Add(EncodeGRPCWebFrame(EncodeMountPointsResult([]MountPoint{
		{MountPoint: "/mnt/cd2", SourceDir: "/115", IsMounted: true, Name: "115"},
	})))
	// Truncated header, oversized length, group wire type (3/4), compressed flag.
	f.Add([]byte{0x00, 0x00, 0x00})
	f.Add([]byte{0x00, 0x7f, 0xff, 0xff, 0xff, 0x01})
	f.Add([]byte{0x01, 0x00, 0x00, 0x00, 0x01, 0x00})
	f.Add(EncodeGRPCWebFrame([]byte{0x0b, 0x0c})) // field 1 wire type 3 (SGROUP)
	f.Add(EncodeGRPCWebFrame([]byte{0x12, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}))

	const fuzzMaxFrameBytes = 64 << 10
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fuzzMaxFrameBytes {
			return
		}
		frame, consumed, err := DecodeGRPCWebFrame(data)
		if err != nil {
			return
		}
		if consumed < 5 || consumed > len(data) {
			t.Fatalf("invalid consumed=%d for len=%d", consumed, len(data))
		}
		if frame.IsTrailers {
			_ = ParseGRPCStatusError(frame.Trailers)
			return
		}
		_, _ = DecodePushMessage(frame.Payload)
		_, _ = DecodeFileSystemChange(frame.Payload)
		_, _ = DecodeSystemInfo(frame.Payload)
		_, _ = DecodeMountPointsResult(frame.Payload)
	})
}
