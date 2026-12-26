package cryptwrap

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/text/unicode/norm"
)

func encryptBytes(t *testing.T, dec *Decorator, plain []byte) []byte {
	t.Helper()
	rc, err := dec.Cipher().EncryptData(bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("EncryptData: %v", err)
	}
	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll encrypted: %v", err)
	}
	return out
}

func TestNormalizeObscuredPassword_Formats(t *testing.T) {
	plain := "s3cr3t-manga-pass!"
	obs, err := NormalizeObscuredPassword(plain, false)
	if err != nil {
		t.Fatalf("NormalizeObscuredPassword(plain): %v", err)
	}
	got, err := obscure.Reveal(obs)
	if err != nil || got != plain {
		t.Fatalf("Reveal mismatch: got=%q err=%v", got, err)
	}

	// Already rclone-obscured input
	obs2, err := NormalizeObscuredPassword(obs, true)
	if err != nil || obs2 != obs {
		t.Fatalf("NormalizeObscuredPassword(alreadyObscured): got=%q err=%v", obs2, err)
	}

	// OpenList ___Obfuscated___ prefix accepted regardless of alreadyObscured flag
	openlist := OpenListObfuscatedPrefix + obs
	for _, flag := range []bool{false, true} {
		obs3, err := NormalizeObscuredPassword(openlist, flag)
		if err != nil || obs3 != obs {
			t.Fatalf("NormalizeObscuredPassword(openlist, flag=%v): got=%q err=%v", flag, obs3, err)
		}
	}

	// Malformed obscured string must fail without echoing secret input
	badSecret := "___Obfuscated___NOT_VALID_BASE64!!!"
	_, err = NormalizeObscuredPassword(badSecret, false)
	if !errors.Is(err, ErrInvalidPassword) {
		t.Fatalf("expected ErrInvalidPassword, got %v", err)
	}
	if strings.Contains(err.Error(), "NOT_VALID_BASE64") {
		t.Fatalf("error leaked secret input: %v", err)
	}
}

func TestDecorator_DecryptEntryMeta_EncodingsAndNFDToNFC(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		encoding string
		dirEnc   bool
		suffix   string
	}{
		{"standard-base32", FilenameEncryptionStandard, FilenameEncodingBase32, true, ".bin"},
		{"standard-base64-openlist", FilenameEncryptionStandard, FilenameEncodingBase64, true, ".bin"},
		{"standard-base32768", FilenameEncryptionStandard, FilenameEncodingBase32768, true, ".bin"},
		{"standard-no-dir-enc", FilenameEncryptionStandard, FilenameEncodingBase64, false, ".bin"},
		{"obfuscate", FilenameEncryptionObfuscate, FilenameEncodingBase32, true, ".bin"},
		{"off-bin", FilenameEncryptionOff, FilenameEncodingBase32, false, ".bin"},
	}

	nfdDir := norm.NFD.String("マンガ/がっこうぐらし")
	nfdFile := norm.NFD.String("第01巻.cbz")
	wantLogical := norm.NFC.String("マンガ/がっこうぐらし/第01巻.cbz")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ValidateAndNormalizeConfig(Config{
				Enabled:                 true,
				Password:                "test-password-123",
				Password2:               "test-salt-456",
				FilenameEncryption:      tc.mode,
				DirectoryNameEncryption: tc.dirEnc,
				FilenameEncoding:        tc.encoding,
				EncryptedSuffix:         tc.suffix,
			}, false)
			if err != nil {
				t.Fatalf("ValidateAndNormalizeConfig: %v", err)
			}
			dec, err := NewDecorator(cfg)
			if err != nil {
				t.Fatalf("NewDecorator: %v", err)
			}
			encPath := dec.Cipher().EncryptFileName(nfdDir + "/" + nfdFile)
			plainSize := int64(200_000)
			rawSize := dec.Cipher().EncryptedSize(plainSize)

			meta, err := dec.DecryptEntryMeta(encPath, rawSize, false)
			if err != nil {
				t.Fatalf("DecryptEntryMeta: %v", err)
			}
			if meta.LogicalRelPath != wantLogical {
				t.Fatalf("LogicalRelPath=%q want=%q", meta.LogicalRelPath, wantLogical)
			}
			if !norm.NFC.IsNormalString(meta.LogicalRelPath) {
				t.Fatalf("LogicalRelPath is not NFC: %q", meta.LogicalRelPath)
			}
			if meta.PlainSize != plainSize || meta.NeedSizeCalibration {
				t.Fatalf("unexpected size meta: %+v", meta)
			}

			// rawSize <= 32 must NOT error and must set NeedSizeCalibration=true
			for _, small := range []int64{-1, 0, 16, 32} {
				calMeta, err := dec.DecryptEntryMeta(encPath, small, false)
				if err != nil {
					t.Fatalf("DecryptEntryMeta(rawSize=%d) failed: %v", small, err)
				}
				if calMeta.PlainSize != 0 || !calMeta.NeedSizeCalibration {
					t.Fatalf("rawSize=%d expected NeedSizeCalibration=true PlainSize=0, got %+v", small, calMeta)
				}
			}
		})
	}
}

func TestDecorator_EnsurePlainSizeAndDecryptedReaderAt_MultiBlockRandomAccess(t *testing.T) {
	cfg, err := ValidateAndNormalizeConfig(Config{
		Enabled:                 true,
		Password:                "multi-block-pass",
		Password2:               "multi-block-salt",
		FilenameEncryption:      FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        FilenameEncodingBase64,
	}, false)
	if err != nil {
		t.Fatalf("ValidateAndNormalizeConfig: %v", err)
	}
	dec, err := NewDecorator(cfg)
	if err != nil {
		t.Fatalf("NewDecorator: %v", err)
	}

	// Build a 3.5-block plaintext payload (> 220 KiB) so reads cross 64 KiB block boundaries.
	plain := make([]byte, 3*int(BlockDataSize)+12345)
	for i := range plain {
		plain[i] = byte((i*31 + 17) & 0xff)
	}
	ciphertext := encryptBytes(t, dec, plain)

	// Calibration path from rawSize=0
	calibratedCalled := false
	plainSize, resolvedRaw, didCal, err := dec.EnsurePlainSize(context.Background(), 0, true, func(context.Context) (int64, error) {
		calibratedCalled = true
		return int64(len(ciphertext)), nil
	})
	if err != nil {
		t.Fatalf("EnsurePlainSize: %v", err)
	}
	if !calibratedCalled || !didCal || plainSize != int64(len(plain)) || resolvedRaw != int64(len(ciphertext)) {
		t.Fatalf("EnsurePlainSize unexpected: called=%v didCal=%v plain=%d raw=%d", calibratedCalled, didCal, plainSize, resolvedRaw)
	}

	// DecryptedReaderAt random + sequential + concurrent ReadAt checks
	reader, err := dec.NewDecryptedReaderAt(context.Background(), bytes.NewReader(ciphertext), int64(len(ciphertext)))
	if err != nil {
		t.Fatalf("NewDecryptedReaderAt: %v", err)
	}
	defer reader.Close()

	// Tail read (ZIP EOCD pattern)
	eocdOff := int64(len(plain) - 1024)
	buf := make([]byte, 1024)
	n, err := reader.ReadAt(buf, eocdOff)
	if err != nil || n != len(buf) || !bytes.Equal(buf, plain[eocdOff:]) {
		t.Fatalf("tail ReadAt failed: n=%d err=%v match=%v", n, err, bytes.Equal(buf, plain[eocdOff:]))
	}

	// Cross-block reads + sequential reads within block + concurrent reads
	offsets := []struct {
		off int64
		len int
	}{
		{0, 4096},
		{4096, 4096},
		{BlockDataSize - 100, 500},
		{2*BlockDataSize - 17, 70000},
		{int64(len(plain)) - 50, 100}, // hits EOF cleanly
	}
	var wg sync.WaitGroup
	for _, tc := range offsets {
		tc := tc
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := make([]byte, tc.len)
			rn, rerr := reader.ReadAt(got, tc.off)
			wantEnd := tc.off + int64(tc.len)
			wantEOF := false
			if wantEnd > int64(len(plain)) {
				wantEnd = int64(len(plain))
				wantEOF = true
			}
			want := plain[tc.off:wantEnd]
			if rn != len(want) || !bytes.Equal(got[:rn], want) {
				t.Errorf("ReadAt(%d,%d) mismatch: rn=%d wantLen=%d err=%v", tc.off, tc.len, rn, len(want), rerr)
			}
			if wantEOF && !errors.Is(rerr, io.EOF) {
				t.Errorf("ReadAt(%d,%d) expected io.EOF, got %v", tc.off, tc.len, rerr)
			}
			if !wantEOF && rerr != nil {
				t.Errorf("ReadAt(%d,%d) unexpected err: %v", tc.off, tc.len, rerr)
			}
		}()
	}
	wg.Wait()
}

func TestValidateDecryptedRelPath_BlocksTraversalAndNUL(t *testing.T) {
	cfg, err := ValidateAndNormalizeConfig(Config{
		Enabled:                 true,
		Password:                "traversal-pass",
		Password2:               "traversal-salt",
		FilenameEncryption:      FilenameEncryptionOff,
		DirectoryNameEncryption: false,
		FilenameEncoding:        FilenameEncodingBase32,
		EncryptedSuffix:         ".bin",
	}, false)
	if err != nil {
		t.Fatalf("ValidateAndNormalizeConfig: %v", err)
	}
	dec, err := NewDecorator(cfg)
	if err != nil {
		t.Fatalf("NewDecorator: %v", err)
	}

	rawSize := dec.Cipher().EncryptedSize(1024)
	for _, bad := range []string{
		"../escape.cbz",
		"series/../../secret.cbz",
		"series/../other.cbz",
		"series/bad\x00name.cbz",
		"..",
		".",
		"",
	} {
		if got, err := validateDecryptedRelPath(bad); !errors.Is(err, ErrNotEncrypted) {
			t.Fatalf("validateDecryptedRelPath(%q) = (%q, %v), want ErrNotEncrypted", bad, got, err)
		}
	}

	for _, badOffPath := range []string{
		"../escape.cbz.bin",
		"series/../../secret.cbz.bin",
		"series/bad\x00name.cbz.bin",
	} {
		if meta, err := dec.DecryptEntryMeta(badOffPath, rawSize, false); !errors.Is(err, ErrNotEncrypted) {
			t.Fatalf("DecryptEntryMeta(%q) = (%+v, %v), want ErrNotEncrypted", badOffPath, meta, err)
		}
	}
}
