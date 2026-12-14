package bangumi

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"math"
	"sync"
)

//go:embed assets/bgm_crosslingual_v2.bin.gz
var embeddedCrossLingualDictGZ []byte

const (
	bgmdMagic       = "BGMD"
	bgmdVersion     = 2
	bgmdHeaderSize  = 20
	bgmdMaxStrings  = 1_000_000
	bgmdMaxSubjects = 500_000
	bgmdMaxRawBytes = 64 << 20 // 64 MiB defensive decompression cap
)

// CrossLingualEntry stores authoritative extra aliases and extra regional publishers
// (e.g. Taiwan/Hong Kong licensees & zhwiki/anime backflow titles) for a Bangumi subject.
type CrossLingualEntry struct {
	Aliases    []string
	Publishers []string
}

// CrossLingualDict is an immutable, concurrency-safe in-memory lookup table loaded
// from the embedded BGMD v2 gzip binary (assets/bgm_crosslingual_v2.bin.gz).
type CrossLingualDict struct {
	entries map[int64]CrossLingualEntry
	crc32   uint32
}

var (
	defaultCrossDictOnce   sync.Once
	defaultCrossDictLoaded *CrossLingualDict

	defaultCrossDictOverrideMu  sync.RWMutex
	defaultCrossDictHasOverride bool
	defaultCrossDictOverride    *CrossLingualDict
)

// DefaultCrossLingualDict lazily loads the embedded BGMD v2 dictionary once.
// If missing or corrupt, it degrades gracefully and returns an empty dictionary.
func DefaultCrossLingualDict() *CrossLingualDict {
	defaultCrossDictOverrideMu.RLock()
	if defaultCrossDictHasOverride {
		d := defaultCrossDictOverride
		defaultCrossDictOverrideMu.RUnlock()
		return d
	}
	defaultCrossDictOverrideMu.RUnlock()

	defaultCrossDictOnce.Do(func() {
		if len(embeddedCrossLingualDictGZ) == 0 {
			defaultCrossDictLoaded = &CrossLingualDict{}
			return
		}
		d, err := LoadCrossLingualDict(embeddedCrossLingualDictGZ)
		if err != nil {
			slog.Warn("bangumi cross-lingual dict disabled: failed to load embedded BGMD v2", "err", err)
			defaultCrossDictLoaded = &CrossLingualDict{}
			return
		}
		defaultCrossDictLoaded = d
	})
	return defaultCrossDictLoaded
}

// SetDefaultCrossLingualDictForTest swaps DefaultCrossLingualDict for unit tests.
func SetDefaultCrossLingualDictForTest(d *CrossLingualDict) func() {
	defaultCrossDictOverrideMu.Lock()
	prevHas := defaultCrossDictHasOverride
	prevVal := defaultCrossDictOverride
	defaultCrossDictHasOverride = true
	defaultCrossDictOverride = d
	defaultCrossDictOverrideMu.Unlock()
	return func() {
		defaultCrossDictOverrideMu.Lock()
		defaultCrossDictHasOverride = prevHas
		defaultCrossDictOverride = prevVal
		defaultCrossDictOverrideMu.Unlock()
	}
}

// LoadCrossLingualDict parses and CRC-verifies a gzipped BGMD v2 binary blob.
func LoadCrossLingualDict(gzData []byte) (*CrossLingualDict, error) {
	if len(gzData) == 0 {
		return &CrossLingualDict{}, nil
	}
	gr, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		return nil, fmt.Errorf("bgmd: gzip open: %w", err)
	}
	defer gr.Close()

	raw, err := io.ReadAll(io.LimitReader(gr, bgmdMaxRawBytes+1))
	if err != nil {
		return nil, fmt.Errorf("bgmd: gzip read: %w", err)
	}
	if len(raw) > bgmdMaxRawBytes {
		return nil, fmt.Errorf("bgmd: decompressed payload exceeds %d bytes", bgmdMaxRawBytes)
	}
	if len(raw) < bgmdHeaderSize+4 {
		return nil, fmt.Errorf("bgmd: payload too short (%d bytes)", len(raw))
	}
	if string(raw[:4]) != bgmdMagic {
		return nil, fmt.Errorf("bgmd: invalid magic %q", string(raw[:4]))
	}
	payloadLen := len(raw) - 4
	wantCRC := binary.LittleEndian.Uint32(raw[payloadLen:])
	gotCRC := crc32.ChecksumIEEE(raw[:payloadLen])
	if gotCRC != wantCRC {
		return nil, fmt.Errorf("bgmd: crc32 mismatch got=0x%08x want=0x%08x", gotCRC, wantCRC)
	}

	version := binary.LittleEndian.Uint32(raw[4:8])
	if version != bgmdVersion {
		return nil, fmt.Errorf("bgmd: unsupported version %d", version)
	}
	numStrings := binary.LittleEndian.Uint32(raw[8:12])
	numSubjects := binary.LittleEndian.Uint32(raw[12:16])
	if numStrings > bgmdMaxStrings || numSubjects > bgmdMaxSubjects {
		return nil, fmt.Errorf("bgmd: header counts out of bounds (strings=%d subjects=%d)", numStrings, numSubjects)
	}

	off := bgmdHeaderSize
	readUvarint := func() (uint64, error) {
		v, n := binary.Uvarint(raw[off:payloadLen])
		if n <= 0 {
			return 0, fmt.Errorf("bgmd: malformed uvarint at offset %d", off)
		}
		off += n
		return v, nil
	}

	stringsPool := make([]string, numStrings)
	for i := uint32(0); i < numStrings; i++ {
		slen, err := readUvarint()
		if err != nil {
			return nil, err
		}
		if slen > uint64(payloadLen-off) {
			return nil, fmt.Errorf("bgmd: string %d length %d exceeds payload", i, slen)
		}
		stringsPool[i] = string(raw[off : off+int(slen)])
		off += int(slen)
	}

	entries := make(map[int64]CrossLingualEntry, numSubjects)
	var prevID int64
	for i := uint32(0); i < numSubjects; i++ {
		delta, err := readUvarint()
		if err != nil {
			return nil, err
		}
		if delta == 0 || delta > uint64(math.MaxInt64-prevID) {
			return nil, fmt.Errorf("bgmd: invalid subject id delta %d after %d", delta, prevID)
		}
		subjID := prevID + int64(delta)
		prevID = subjID

		nAliases, err := readUvarint()
		if err != nil || nAliases > 64 {
			return nil, fmt.Errorf("bgmd: invalid alias count %d for subject %d", nAliases, subjID)
		}
		var aliases []string
		if nAliases > 0 {
			aliases = make([]string, nAliases)
			for j := uint64(0); j < nAliases; j++ {
				sid, err := readUvarint()
				if err != nil || sid >= uint64(len(stringsPool)) {
					return nil, fmt.Errorf("bgmd: alias string id out of range (%d)", sid)
				}
				aliases[j] = stringsPool[sid]
			}
		}

		nPubs, err := readUvarint()
		if err != nil || nPubs > 64 {
			return nil, fmt.Errorf("bgmd: invalid publisher count %d for subject %d", nPubs, subjID)
		}
		var pubs []string
		if nPubs > 0 {
			pubs = make([]string, nPubs)
			for j := uint64(0); j < nPubs; j++ {
				sid, err := readUvarint()
				if err != nil || sid >= uint64(len(stringsPool)) {
					return nil, fmt.Errorf("bgmd: publisher string id out of range (%d)", sid)
				}
				pubs[j] = stringsPool[sid]
			}
		}
		entries[subjID] = CrossLingualEntry{Aliases: aliases, Publishers: pubs}
	}
	if off != payloadLen {
		return nil, fmt.Errorf("bgmd: unexpected %d trailing bytes in payload", payloadLen-off)
	}

	return &CrossLingualDict{entries: entries, crc32: gotCRC}, nil
}

// CRC32 returns the verified IEEE CRC32 of the loaded BGMD v2 payload (0 when empty).
func (d *CrossLingualDict) CRC32() uint32 {
	if d == nil {
		return 0
	}
	return d.crc32
}

// Lookup returns authoritative extra aliases and extra regional publishers for subjectID.
func (d *CrossLingualDict) Lookup(subjectID int64) (aliases []string, publishers []string) {
	if d == nil || len(d.entries) == 0 || subjectID <= 0 {
		return nil, nil
	}
	e, ok := d.entries[subjectID]
	if !ok {
		return nil, nil
	}
	return e.Aliases, e.Publishers
}

// Len returns the number of subjects with entries in the dictionary.
func (d *CrossLingualDict) Len() int {
	if d == nil {
		return 0
	}
	return len(d.entries)
}

// ForEach iterates all entries in the dictionary.
func (d *CrossLingualDict) ForEach(fn func(subjectID int64, entry CrossLingualEntry)) {
	if d == nil || len(d.entries) == 0 || fn == nil {
		return
	}
	for id, e := range d.entries {
		fn(id, e)
	}
}
