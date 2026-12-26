package providercap

import "testing"

func TestNormalizeProviderFailClosed(t *testing.T) {
	validCases := []struct {
		raw  string
		want ProviderKind
	}{
		{"", Provider115},
		{"   ", Provider115},
		{"115", Provider115},
		{" 115 ", Provider115},
		{"local", ProviderLocal},
		{"LOCAL", ProviderLocal},
		{"webdav", ProviderWebDAV},
		{"WebDAV", ProviderWebDAV},
		{"gdrive", ProviderGDrive},
		{"GDRIVE", ProviderGDrive},
		{"remote_ma", ProviderRemoteMA},
		{"REMOTE_MA", ProviderRemoteMA},
		{"suwayomi", ProviderSuwayomi},
		{"Suwayomi", ProviderSuwayomi},
		{"union", ProviderUnion},
		{"UNION", ProviderUnion},
	}
	for _, tc := range validCases {
		got, ok := NormalizeProvider(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("NormalizeProvider(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
	}

	invalidCases := []string{
		"unknown",
		"smb",
		"s3",
		"115_cloud",
		"remote-ma",
		"remote_suwayomi",
		"none",
		"localfs",
	}
	for _, raw := range invalidCases {
		got, ok := NormalizeProvider(raw)
		if ok || got != ProviderUnknown {
			t.Fatalf("NormalizeProvider(%q) = (%q, %v), want (%q, false)", raw, got, ok, ProviderUnknown)
		}
		if caps := Spec(raw); caps != (Capabilities{}) {
			t.Fatalf("Spec(%q) = %+v, want all-false zero Capabilities", raw, caps)
		}
		if caps := EffectiveCaps(raw, false); caps != (Capabilities{}) {
			t.Fatalf("EffectiveCaps(%q, false) = %+v, want all-false zero Capabilities", raw, caps)
		}
		if caps := EffectiveCaps(raw, true); caps != (Capabilities{}) {
			t.Fatalf("EffectiveCaps(%q, true) = %+v, want all-false zero Capabilities", raw, caps)
		}
	}
}

func TestCapabilityMatrixFull8x2(t *testing.T) {
	type row struct {
		raw          string
		cryptEnabled bool
		want         Capabilities
	}

	cases := []row{
		// 1. 115 (plain & crypt)
		{
			raw: "115", cryptEnabled: false,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsByteRangeCache: true, SupportsRcloneCrypt: true,
				SupportsIncrementalPathIngest: true, SupportsCD2Watch: true, UsesExtendedCoalesceWindow: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				DefaultAutoScrapeEnabled: true, AllowLooseZeroSizeRetainedMatch: true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		{
			raw: "115", cryptEnabled: true,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsByteRangeCache: true, SupportsRcloneCrypt: true,
				UsesExtendedCoalesceWindow: true,
				AllowedInUnionLayer:        true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				DefaultAutoScrapeEnabled: true, AllowLooseZeroSizeRetainedMatch: true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		// 2. local (plain & crypt)
		{
			raw: "local", cryptEnabled: false,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsLocalDirectFD: true, SupportsRcloneCrypt: true,
				SupportsIncrementalPathIngest: true, SupportsLocalFSWatch: true, SupportsCD2Watch: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				SupportsUnlimitedAutoCover: true,
				DefaultAutoScrapeEnabled:   true, AllowLooseZeroSizeRetainedMatch: true,
			},
		},
		{
			raw: "local", cryptEnabled: true,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsLocalDirectFD: true, SupportsRcloneCrypt: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				SupportsUnlimitedAutoCover: true,
				DefaultAutoScrapeEnabled:   true, AllowLooseZeroSizeRetainedMatch: true,
			},
		},
		// 3. webdav (plain & crypt)
		{
			raw: "webdav", cryptEnabled: false,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsByteRangeCache: true, SupportsRcloneCrypt: true,
				SupportsIncrementalPathIngest: true, SupportsCD2Watch: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				DefaultAutoScrapeEnabled: true, AllowLooseZeroSizeRetainedMatch: true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		{
			raw: "webdav", cryptEnabled: true,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsByteRangeCache: true, SupportsRcloneCrypt: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				DefaultAutoScrapeEnabled: true, AllowLooseZeroSizeRetainedMatch: true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		// 4. gdrive (plain & crypt)
		{
			raw: "gdrive", cryptEnabled: false,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsByteRangeCache: true, SupportsRcloneCrypt: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				DefaultAutoScrapeEnabled: true, AllowLooseZeroSizeRetainedMatch: true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		{
			raw: "gdrive", cryptEnabled: true,
			want: Capabilities{
				HasPhysicalArchiveBytes: true, SupportsByteRangeCache: true, SupportsRcloneCrypt: true,
				AllowedInUnionLayer: true, AllowedInDownstreamMountExport: true,
				SupportsDuplicateAudit: true, SupportsDirectoryRegroup: true, SupportsBatchArchiveCoverSweep: true,
				DefaultAutoScrapeEnabled: true, AllowLooseZeroSizeRetainedMatch: true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		// 5. remote_ma (plain & crypt)
		{
			raw: "remote_ma", cryptEnabled: false,
			want: Capabilities{
				IsVirtualRemoteMount:               true,
				SupportsVirtualBookCover:           true,
				AdminOnlyVisibility:                true,
				SupportsUpstreamPasswordProxy:      true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		{
			raw: "remote_ma", cryptEnabled: true,
			want: Capabilities{
				IsVirtualRemoteMount:               true,
				SupportsVirtualBookCover:           true,
				AdminOnlyVisibility:                true,
				SupportsUpstreamPasswordProxy:      true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		// 6. suwayomi (plain & crypt)
		{
			raw: "suwayomi", cryptEnabled: false,
			want: Capabilities{
				IsVirtualRemoteMount:               true,
				DefaultAutoScrapeEnabled:           true,
				BareNumberChapterAsEpisode:         true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		{
			raw: "suwayomi", cryptEnabled: true,
			want: Capabilities{
				IsVirtualRemoteMount:               true,
				DefaultAutoScrapeEnabled:           true,
				BareNumberChapterAsEpisode:         true,
				RequiresRemoteTrafficPromptForKobo: true,
			},
		},
		// 7. union (plain & crypt)
		{
			raw: "union", cryptEnabled: false,
			want: Capabilities{
				IsUnion:                    true,
				SupportsUnlimitedAutoCover: true,
				DefaultAutoScrapeEnabled:   true,
			},
		},
		{
			raw: "union", cryptEnabled: true,
			want: Capabilities{
				IsUnion:                    true,
				SupportsUnlimitedAutoCover: true,
				DefaultAutoScrapeEnabled:   true,
			},
		},
		// 8. unknown (plain & crypt)
		{raw: "bogus", cryptEnabled: false, want: Capabilities{}},
		{raw: "bogus", cryptEnabled: true, want: Capabilities{}},
	}

	for _, tc := range cases {
		got := EffectiveCaps(tc.raw, tc.cryptEnabled)
		if got != tc.want {
			t.Errorf("EffectiveCaps(%q, crypt=%v):\n got  %+v\n want %+v", tc.raw, tc.cryptEnabled, got, tc.want)
		}
	}

	// Self-consistency invariants across all known providers.
	for _, kind := range AllKnownProviders() {
		c := SpecForKind(kind)
		if c.HasPhysicalArchiveBytes && c.IsVirtualRemoteMount {
			t.Errorf("provider %q cannot be both physical and virtual", kind)
		}
		if c.AllowedInUnionLayer && !c.HasPhysicalArchiveBytes {
			t.Errorf("R3-3 invariant violated: non-physical provider %q has AllowedInUnionLayer=true", kind)
		}
		if c.AllowedInDownstreamMountExport && !c.HasPhysicalArchiveBytes {
			t.Errorf("1-Hop invariant violated: non-physical provider %q has AllowedInDownstreamMountExport=true", kind)
		}
		if c.AdminOnlyVisibility && kind != ProviderRemoteMA {
			t.Errorf("R3-4 invariant violated: only remote_ma may have AdminOnlyVisibility=true, got %q", kind)
		}
		if c.SupportsUpstreamPasswordProxy && kind != ProviderRemoteMA {
			t.Errorf("R3-2 invariant violated: only remote_ma may have SupportsUpstreamPasswordProxy=true, got %q", kind)
		}
	}
	if got := PhysicalProviders(); len(got) != 4 {
		t.Fatalf("PhysicalProviders() = %v, want 4 physical providers", got)
	}
}
