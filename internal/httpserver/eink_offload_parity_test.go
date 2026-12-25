package httpserver

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCrossLangEinkOffloadParityDriver(t *testing.T, inPath, outPath string) {
	t.Helper()

	inFile, err := os.Open(inPath)
	if err != nil {
		t.Fatalf("open input jsonl: %v", err)
	}
	defer inFile.Close()

	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create output jsonl: %v", err)
	}
	defer outFile.Close()

	scanner := bufio.NewScanner(inFile)
	scanner.Buffer(make([]byte, 1<<20), 8<<20)
	writer := bufio.NewWriter(outFile)
	defer writer.Flush()

	type parityReq struct {
		ID       int               `json:"id"`
		Op       string            `json:"op"`
		RawQuery string            `json:"rawQuery,omitempty"`
		Query    map[string]string `json:"query,omitempty"`
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var r parityReq
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal jsonl line: %v", err)
		}
		if r.Op != "eink_offload" {
			continue
		}

		resp := map[string]any{"id": r.ID, "op": r.Op}
		var q url.Values
		if r.RawQuery != "" {
			parsed, err := url.ParseQuery(r.RawQuery)
			if err != nil {
				resp["error"] = err.Error()
				enc, _ := json.Marshal(resp)
				_, _ = writer.Write(enc)
				_ = writer.WriteByte('\n')
				continue
			}
			q = parsed
		} else {
			q = url.Values{}
			for k, v := range r.Query {
				q.Set(k, v)
			}
		}

		spec, err := parseEinkOffloadQuery(q)
		if err != nil {
			resp["error"] = err.Error()
		} else {
			p := spec.params
			ops := p.AppliedOps()
			if spec.subrect != nil {
				ops.Cropped = true
			}
			resp["preset"] = p.Preset
			resp["w"] = p.Width
			resp["h"] = p.Height
			resp["fit"] = p.Fit
			resp["crop"] = p.Crop
			resp["part"] = p.Part
			resp["rotate"] = p.Rotate
			resp["kernel"] = p.Kernel
			resp["gray"] = p.Gray
			resp["autoLevels"] = p.AutoLevels
			resp["levels"] = map[string]float64{
				"black":  p.Levels.Black,
				"white":  p.Levels.White,
				"center": p.Levels.Center,
			}
			resp["gamma"] = p.Gamma
			resp["invert"] = p.Invert
			resp["descreen"] = p.Descreen
			resp["descreenAdaptive"] = p.DescreenAdaptive
			resp["usm"] = p.USMAmount
			resp["usmR"] = p.USMRadius
			resp["usmT"] = p.USMThreshold
			resp["antiRainbow"] = p.AntiRainbow
			resp["dither"] = p.Dither
			resp["format"] = p.EffectiveFormat()
			resp["quality"] = p.Quality
			resp["appliedOps"] = map[string]bool{
				"cropped":  ops.Cropped,
				"rotated":  ops.Rotated,
				"filtered": ops.Filtered,
				"fitted":   ops.Fitted,
				"dithered": ops.Dithered,
			}
			resp["appliedOpsHeader"] = formatAppliedOps(ops)
			resp["canonicalHash"] = spec.CanonicalHash()
			if spec.subrect != nil {
				resp["subrect"] = map[string]float64{
					"x": spec.subrect.X,
					"y": spec.subrect.Y,
					"w": spec.subrect.W,
					"h": spec.subrect.H,
				}
			}
		}

		enc, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal resp: %v", err)
		}
		_, _ = writer.Write(enc)
		_ = writer.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan input jsonl: %v", err)
	}
}

// TestCrossLangEinkOffloadParityDriver is a single-process JSONL bridge invoked by
// `scripts/verify-cross-lang-parity.py` to exercise the real HTTP offload parser
// (`parseEinkOffloadQuery` + `CanonicalHash`) without exporting test-only production APIs.
func TestCrossLangEinkOffloadParityDriver(t *testing.T) {
	inPath := os.Getenv("MA_CROSS_LANG_OFFLOAD_IN")
	if inPath == "" {
		inPath = os.Getenv("MA_CROSS_LANG_PARITY_IN")
	}
	outPath := os.Getenv("MA_CROSS_LANG_OFFLOAD_OUT")
	if outPath == "" {
		outPath = os.Getenv("MA_CROSS_LANG_PARITY_OUT")
	}
	if inPath == "" || outPath == "" {
		t.Skip("helper invoked only by scripts/verify-cross-lang-parity.py")
	}
	runCrossLangEinkOffloadParityDriver(t, inPath, outPath)
}

func TestCrossLangEinkOffloadParityDriverSelfTest(t *testing.T) {
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.jsonl")
	outPath := filepath.Join(dir, "out.jsonl")
	lines := strings.Join([]string{
		`{"id":1,"op":"eink_offload","rawQuery":"zero_based=true&eink=1&eink_preset=balanced&subrect=0,0.25,1,0.5&part=right&crop=1"}`,
		`{"id":2,"op":"eink_offload","query":{"eink_preset":"crisp_bw","resample":"spline36","dither":"atkinson16","descreen_adaptive":"1","w":"180","h":"200"}}`,
		`{"id":3,"op":"eink_offload","rawQuery":"eink=1&eink_preset=balanced&subrect=0,0,0,1"}`,
		`{"id":4,"op":"natsort","rawQuery":"ignored"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(inPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	runCrossLangEinkOffloadParityDriver(t, inPath, outPath)

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(rows) != 3 {
		t.Fatalf("expected 3 eink_offload output rows, got %d: %s", len(rows), string(raw))
	}

	var r1 map[string]any
	if err := json.Unmarshal([]byte(rows[0]), &r1); err != nil {
		t.Fatal(err)
	}
	if r1["preset"] != "balanced" || r1["part"] != "full" || r1["appliedOpsHeader"] != "cropped,filtered" {
		t.Fatalf("unexpected subrect golden parse: %+v", r1)
	}
	sr, ok := r1["subrect"].(map[string]any)
	if !ok || sr["y"] != 0.25 || sr["h"] != 0.5 {
		t.Fatalf("floating-point subrect lost or corrupted: %+v", r1["subrect"])
	}

	var r2 map[string]any
	if err := json.Unmarshal([]byte(rows[1]), &r2); err != nil {
		t.Fatal(err)
	}
	if r2["kernel"] != "spline36" || r2["dither"] != "atkinson16" || r2["format"] != "png" {
		t.Fatalf("unexpected crisp_bw atkinson parse: %+v", r2)
	}

	var r3 map[string]any
	if err := json.Unmarshal([]byte(rows[2]), &r3); err != nil {
		t.Fatal(err)
	}
	if r3["error"] == nil || r3["error"] == "" {
		t.Fatalf("expected invalid zero-width subrect error, got: %+v", r3)
	}
}
