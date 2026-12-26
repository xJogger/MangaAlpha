// Package providercap provides the single zero-dependency, fail-closed capability
// matrix for all storage and virtual library provider types.
//
// Any unknown or unrecognized provider string normalizes to ProviderUnknown ("")
// with an all-false Capabilities struct (never silently falling back to Provider115).
// Only the legacy v1.0 empty string "" and "115" map to Provider115.
// INVARIANT(§1.3, §4.1, §5.1)
package providercap

import "strings"

// ProviderKind is the canonical storage/virtual library provider identifier.
type ProviderKind string

const (
	Provider115      ProviderKind = "115"
	ProviderLocal    ProviderKind = "local"
	ProviderWebDAV   ProviderKind = "webdav"
	ProviderGDrive   ProviderKind = "gdrive"
	ProviderRemoteMA ProviderKind = "remote_ma"
	ProviderSuwayomi ProviderKind = "suwayomi"
	ProviderUnion    ProviderKind = "union"
	ProviderUnknown  ProviderKind = ""
)

// Capabilities captures the orthogonal, compile-time-auditable behavioral flags
// for a provider (and optional Rclone Crypt encryption state).
// Unknown providers yield the zero value (every field false = 100% fail-closed).
type Capabilities struct {
	// Core storage & virtual topology flags.
	HasPhysicalArchiveBytes bool
	SupportsByteRangeCache  bool
	SupportsLocalDirectFD   bool
	SupportsRcloneCrypt     bool
	IsVirtualRemoteMount    bool
	IsUnion                 bool

	// Realtime watch & incremental path ingest flags (effective values respect cryptEnabled).
	SupportsIncrementalPathIngest bool
	SupportsLocalFSWatch          bool
	SupportsCD2Watch              bool
	UsesExtendedCoalesceWindow    bool

	// Composition, export, audit, regroup & cover sweep flags.
	AllowedInUnionLayer            bool
	AllowedInDownstreamMountExport bool
	SupportsDuplicateAudit         bool
	SupportsDirectoryRegroup       bool
	SupportsBatchArchiveCoverSweep bool
	SupportsUnlimitedAutoCover     bool
	SupportsVirtualBookCover       bool

	// Metadata scrape, tracker & UD-03 retention flags.
	DefaultAutoScrapeEnabled        bool
	BareNumberChapterAsEpisode      bool
	AllowLooseZeroSizeRetainedMatch bool

	// Remote mount 1A visibility, upstream unlock & Kobo traffic prompt flags.
	AdminOnlyVisibility                bool
	SupportsUpstreamPasswordProxy      bool
	RequiresRemoteTrafficPromptForKobo bool
}

// NormalizeProvider maps a raw provider string to its canonical ProviderKind.
// Only "" (legacy v1.0 default) and "115" normalize to Provider115.
// Any unrecognized or misspelled provider string fails closed as (ProviderUnknown, false).
func NormalizeProvider(raw string) (ProviderKind, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(Provider115):
		return Provider115, true
	case string(ProviderLocal):
		return ProviderLocal, true
	case string(ProviderWebDAV):
		return ProviderWebDAV, true
	case string(ProviderGDrive):
		return ProviderGDrive, true
	case string(ProviderRemoteMA):
		return ProviderRemoteMA, true
	case string(ProviderSuwayomi):
		return ProviderSuwayomi, true
	case string(ProviderUnion):
		return ProviderUnion, true
	default:
		return ProviderUnknown, false
	}
}

// AllKnownProviders returns all 7 valid provider kinds in deterministic order.
func AllKnownProviders() []ProviderKind {
	return []ProviderKind{
		Provider115,
		ProviderLocal,
		ProviderWebDAV,
		ProviderGDrive,
		ProviderRemoteMA,
		ProviderSuwayomi,
		ProviderUnion,
	}
}

// PhysicalProviders returns the 4 physical archive provider strings in deterministic order.
func PhysicalProviders() []string {
	return []string{
		string(Provider115),
		string(ProviderLocal),
		string(ProviderWebDAV),
		string(ProviderGDrive),
	}
}

// SpecForKind returns the base (unencrypted) capabilities for a canonical ProviderKind.
// ProviderUnknown (and any unrecognized ProviderKind) returns the all-false zero value.
func SpecForKind(kind ProviderKind) Capabilities {
	switch kind {
	case Provider115:
		return Capabilities{
			HasPhysicalArchiveBytes:            true,
			SupportsByteRangeCache:             true,
			SupportsLocalDirectFD:              false,
			SupportsRcloneCrypt:                true,
			IsVirtualRemoteMount:               false,
			IsUnion:                            false,
			SupportsIncrementalPathIngest:      true,
			SupportsLocalFSWatch:               false,
			SupportsCD2Watch:                   true,
			UsesExtendedCoalesceWindow:         true,
			AllowedInUnionLayer:                true,
			AllowedInDownstreamMountExport:     true,
			SupportsDuplicateAudit:             true,
			SupportsDirectoryRegroup:           true,
			SupportsBatchArchiveCoverSweep:     true,
			SupportsUnlimitedAutoCover:         false,
			SupportsVirtualBookCover:           false,
			DefaultAutoScrapeEnabled:           true,
			BareNumberChapterAsEpisode:         false,
			AllowLooseZeroSizeRetainedMatch:    true,
			AdminOnlyVisibility:                false,
			SupportsUpstreamPasswordProxy:      false,
			RequiresRemoteTrafficPromptForKobo: true,
		}
	case ProviderLocal:
		return Capabilities{
			HasPhysicalArchiveBytes:            true,
			SupportsByteRangeCache:             false,
			SupportsLocalDirectFD:              true,
			SupportsRcloneCrypt:                true,
			IsVirtualRemoteMount:               false,
			IsUnion:                            false,
			SupportsIncrementalPathIngest:      true,
			SupportsLocalFSWatch:               true,
			SupportsCD2Watch:                   true,
			UsesExtendedCoalesceWindow:         false,
			AllowedInUnionLayer:                true,
			AllowedInDownstreamMountExport:     true,
			SupportsDuplicateAudit:             true,
			SupportsDirectoryRegroup:           true,
			SupportsBatchArchiveCoverSweep:     true,
			SupportsUnlimitedAutoCover:         true,
			SupportsVirtualBookCover:           false,
			DefaultAutoScrapeEnabled:           true,
			BareNumberChapterAsEpisode:         false,
			AllowLooseZeroSizeRetainedMatch:    true,
			AdminOnlyVisibility:                false,
			SupportsUpstreamPasswordProxy:      false,
			RequiresRemoteTrafficPromptForKobo: false,
		}
	case ProviderWebDAV:
		return Capabilities{
			HasPhysicalArchiveBytes:            true,
			SupportsByteRangeCache:             true,
			SupportsLocalDirectFD:              false,
			SupportsRcloneCrypt:                true,
			IsVirtualRemoteMount:               false,
			IsUnion:                            false,
			SupportsIncrementalPathIngest:      true,
			SupportsLocalFSWatch:               false,
			SupportsCD2Watch:                   true,
			UsesExtendedCoalesceWindow:         false,
			AllowedInUnionLayer:                true,
			AllowedInDownstreamMountExport:     true,
			SupportsDuplicateAudit:             true,
			SupportsDirectoryRegroup:           true,
			SupportsBatchArchiveCoverSweep:     true,
			SupportsUnlimitedAutoCover:         false,
			SupportsVirtualBookCover:           false,
			DefaultAutoScrapeEnabled:           true,
			BareNumberChapterAsEpisode:         false,
			AllowLooseZeroSizeRetainedMatch:    true,
			AdminOnlyVisibility:                false,
			SupportsUpstreamPasswordProxy:      false,
			RequiresRemoteTrafficPromptForKobo: true,
		}
	case ProviderGDrive:
		return Capabilities{
			HasPhysicalArchiveBytes:            true,
			SupportsByteRangeCache:             true,
			SupportsLocalDirectFD:              false,
			SupportsRcloneCrypt:                true,
			IsVirtualRemoteMount:               false,
			IsUnion:                            false,
			SupportsIncrementalPathIngest:      false,
			SupportsLocalFSWatch:               false,
			SupportsCD2Watch:                   false,
			UsesExtendedCoalesceWindow:         false,
			AllowedInUnionLayer:                true,
			AllowedInDownstreamMountExport:     true,
			SupportsDuplicateAudit:             true,
			SupportsDirectoryRegroup:           true,
			SupportsBatchArchiveCoverSweep:     true,
			SupportsUnlimitedAutoCover:         false,
			SupportsVirtualBookCover:           false,
			DefaultAutoScrapeEnabled:           true,
			BareNumberChapterAsEpisode:         false,
			AllowLooseZeroSizeRetainedMatch:    true,
			AdminOnlyVisibility:                false,
			SupportsUpstreamPasswordProxy:      false,
			RequiresRemoteTrafficPromptForKobo: true,
		}
	case ProviderRemoteMA:
		return Capabilities{
			HasPhysicalArchiveBytes:            false,
			SupportsByteRangeCache:             false,
			SupportsLocalDirectFD:              false,
			SupportsRcloneCrypt:                false,
			IsVirtualRemoteMount:               true,
			IsUnion:                            false,
			SupportsIncrementalPathIngest:      false,
			SupportsLocalFSWatch:               false,
			SupportsCD2Watch:                   false,
			UsesExtendedCoalesceWindow:         false,
			AllowedInUnionLayer:                false,
			AllowedInDownstreamMountExport:     false,
			SupportsDuplicateAudit:             false,
			SupportsDirectoryRegroup:           false,
			SupportsBatchArchiveCoverSweep:     false,
			SupportsUnlimitedAutoCover:         false,
			SupportsVirtualBookCover:           true,
			DefaultAutoScrapeEnabled:           false,
			BareNumberChapterAsEpisode:         false,
			AllowLooseZeroSizeRetainedMatch:    false,
			AdminOnlyVisibility:                true,
			SupportsUpstreamPasswordProxy:      true,
			RequiresRemoteTrafficPromptForKobo: true,
		}
	case ProviderSuwayomi:
		return Capabilities{
			HasPhysicalArchiveBytes:            false,
			SupportsByteRangeCache:             false,
			SupportsLocalDirectFD:              false,
			SupportsRcloneCrypt:                false,
			IsVirtualRemoteMount:               true,
			IsUnion:                            false,
			SupportsIncrementalPathIngest:      false,
			SupportsLocalFSWatch:               false,
			SupportsCD2Watch:                   false,
			UsesExtendedCoalesceWindow:         false,
			AllowedInUnionLayer:                false,
			AllowedInDownstreamMountExport:     false,
			SupportsDuplicateAudit:             false,
			SupportsDirectoryRegroup:           false,
			SupportsBatchArchiveCoverSweep:     false,
			SupportsUnlimitedAutoCover:         false,
			SupportsVirtualBookCover:           false,
			DefaultAutoScrapeEnabled:           true,
			BareNumberChapterAsEpisode:         true,
			AllowLooseZeroSizeRetainedMatch:    false,
			AdminOnlyVisibility:                false,
			SupportsUpstreamPasswordProxy:      false,
			RequiresRemoteTrafficPromptForKobo: true,
		}
	case ProviderUnion:
		return Capabilities{
			HasPhysicalArchiveBytes:            false,
			SupportsByteRangeCache:             false,
			SupportsLocalDirectFD:              false,
			SupportsRcloneCrypt:                false,
			IsVirtualRemoteMount:               false,
			IsUnion:                            true,
			SupportsIncrementalPathIngest:      false,
			SupportsLocalFSWatch:               false,
			SupportsCD2Watch:                   false,
			UsesExtendedCoalesceWindow:         false,
			AllowedInUnionLayer:                false,
			AllowedInDownstreamMountExport:     false,
			SupportsDuplicateAudit:             false,
			SupportsDirectoryRegroup:           false,
			SupportsBatchArchiveCoverSweep:     false,
			SupportsUnlimitedAutoCover:         true,
			SupportsVirtualBookCover:           false,
			DefaultAutoScrapeEnabled:           true,
			BareNumberChapterAsEpisode:         false,
			AllowLooseZeroSizeRetainedMatch:    false,
			AdminOnlyVisibility:                false,
			SupportsUpstreamPasswordProxy:      false,
			RequiresRemoteTrafficPromptForKobo: false,
		}
	default:
		return Capabilities{}
	}
}

// Spec returns the base capabilities for a raw provider string.
// Unrecognized strings fail closed with an all-false Capabilities struct.
func Spec(raw string) Capabilities {
	kind, ok := NormalizeProvider(raw)
	if !ok {
		return Capabilities{}
	}
	return SpecForKind(kind)
}

// EffectiveCaps returns the effective capabilities for a library given its raw
// provider string and whether Rclone Crypt transparent decryption is enabled.
func EffectiveCaps(raw string, cryptEnabled bool) Capabilities {
	caps := Spec(raw)
	if cryptEnabled {
		caps.SupportsIncrementalPathIngest = false
		caps.SupportsLocalFSWatch = false
		caps.SupportsCD2Watch = false
	}
	return caps
}
