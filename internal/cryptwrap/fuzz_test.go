package cryptwrap

import (
	"testing"

	"golang.org/x/text/unicode/norm"
)

// FuzzCryptWrapDecryptMetaAndSize exercises malformed encrypted paths, rawSize <= 32
// calibration boundaries, and invalid obfuscated passwords to guarantee zero panics
// and NFC-normalized safe relative paths on every accepted entry.
func FuzzCryptWrapDecryptMetaAndSize(f *testing.F) {
	f.Add("dir/file.cbz", int64(0), false, "base32", "standard", "plainpass")
	f.Add("dir/file.cbz.bin", int64(32), false, "base64", "off", "___Obfuscated___invalid")
	f.Add("../escape", int64(33), true, "base32768", "obfuscate", "")
	f.Add("invalid!!!/name", int64(65584), false, "base64", "standard", "abc")
	f.Add("", int64(-5), false, "base32", "standard", "___Obfuscated___")

	baseCfg, err := ValidateAndNormalizeConfig(Config{
		Enabled:                 true,
		Password:                "fuzz-password",
		Password2:               "fuzz-salt",
		FilenameEncryption:      FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        FilenameEncodingBase32,
	}, false)
	if err != nil {
		f.Fatalf("ValidateAndNormalizeConfig: %v", err)
	}
	decBase32, err := NewDecorator(baseCfg)
	if err != nil {
		f.Fatalf("NewDecorator base32: %v", err)
	}
	base64Cfg, err := ValidateAndNormalizeConfig(Config{
		Enabled:                 true,
		Password:                "fuzz-password",
		Password2:               "fuzz-salt",
		FilenameEncryption:      FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        FilenameEncodingBase64,
	}, false)
	if err != nil {
		f.Fatalf("ValidateAndNormalizeConfig base64: %v", err)
	}
	decBase64, err := NewDecorator(base64Cfg)
	if err != nil {
		f.Fatalf("NewDecorator base64: %v", err)
	}

	f.Fuzz(func(t *testing.T, rawPath string, rawSize int64, isDir bool, encoding, mode, rawPass string) {
		_, _ = NormalizeObscuredPassword(rawPass, false)
		_, _ = NormalizeObscuredPassword(rawPass, true)
		_, _ = NormalizeFilenameEncoding(encoding)
		_, _ = NormalizeFilenameEncryption(mode)

		dec := decBase32
		if encoding == FilenameEncodingBase64 {
			dec = decBase64
		}
		meta, err := dec.DecryptEntryMeta(rawPath, rawSize, isDir)
		if err != nil {
			return
		}
		if !norm.NFC.IsNormalString(meta.LogicalRelPath) {
			t.Fatalf("decrypted path is not NFC: %q", meta.LogicalRelPath)
		}
		if !isDir && rawSize <= RcloneCryptHeaderBytes {
			if meta.PlainSize != 0 || !meta.NeedSizeCalibration {
				t.Fatalf("rawSize=%d must require calibration, got %+v", rawSize, meta)
			}
		}
		if !isDir && rawSize > RcloneCryptHeaderBytes && meta.PlainSize < 0 {
			t.Fatalf("negative PlainSize %d for rawSize=%d", meta.PlainSize, rawSize)
		}
	})
}
