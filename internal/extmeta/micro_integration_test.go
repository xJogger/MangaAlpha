package extmeta

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
)

func extFloat32ToFloat16(f float32) uint16 {
	bits := math.Float32bits(f)
	sign := uint16((bits >> 16) & 0x8000)
	exp := int((bits >> 23) & 0xFF)
	frac := bits & 0x7FFFFF
	if exp == 0xFF {
		if frac == 0 {
			return sign | 0x7C00
		}
		return sign | 0x7E00 | uint16(frac>>13)
	}
	unbiased := exp - 127
	if unbiased < -24 {
		return sign
	}
	if unbiased < -14 {
		mant := frac | 0x800000
		shift := uint(-14 - unbiased + 13)
		return sign | uint16(mant>>shift)
	}
	if unbiased > 15 {
		return sign | 0x7C00
	}
	return sign | (uint16(unbiased+15) << 10) | uint16(frac>>13)
}

func buildExtMetaTestMicroEngine(t *testing.T, runeTags map[rune]int) *bangumi.MicroEngine {
	t.Helper()
	const (
		channels    = 64
		numBlocks   = 5
		kernelSize  = 5
		vocabSize   = 512
		hashBuckets = 1024
		dChar       = 16
		dHash       = 16
		dStruct     = 16
		dIn         = dChar + dHash + dStruct
		numTags     = bangumi.MicroNumTags
		headBDim    = 32
		headBH1     = 64
		headBH2     = 32
	)

	vocab := make([]uint32, vocabSize)
	vocab[1] = 0x241E
	eChar := make([]float32, vocabSize*dChar)
	runes := make([]rune, 0, len(runeTags))
	for r := range runeTags {
		runes = append(runes, r)
	}
	slices.Sort(runes)
	slot := 2
	for _, r := range runes {
		tag := runeTags[r]
		vocab[slot] = uint32(r)
		base := slot * dChar
		switch tag {
		case bangumi.MicroTagBTitle, bangumi.MicroTagITitle:
			eChar[base+bangumi.MicroTagBTitle] = 8.0
			eChar[base+bangumi.MicroTagITitle] = 8.0
		case bangumi.MicroTagBAlt, bangumi.MicroTagIAlt:
			eChar[base+bangumi.MicroTagBAlt] = 8.0
			eChar[base+bangumi.MicroTagIAlt] = 8.0
		case bangumi.MicroTagBAuthor, bangumi.MicroTagIAuthor:
			eChar[base+bangumi.MicroTagBAuthor] = 8.0
			eChar[base+bangumi.MicroTagIAuthor] = 8.0
		default:
			eChar[base+tag] = 8.0
		}
		slot++
	}

	stemW := make([]float32, channels*dIn)
	clsW := make([]float32, numTags*channels)
	clsB := make([]float32, numTags)
	for tag := 0; tag < numTags; tag++ {
		stemW[tag*dIn+tag] = 1.0
		clsW[tag*channels+tag] = 2.0
	}
	clsB[bangumi.MicroTagO] = 6.0

	crfStart := make([]float32, numTags)
	crfEnd := make([]float32, numTags)
	crfTrans := make([]float32, numTags*numTags)
	for _, pair := range [][2]int{
		{bangumi.MicroTagBTitle, bangumi.MicroTagITitle},
		{bangumi.MicroTagBAlt, bangumi.MicroTagIAlt},
		{bangumi.MicroTagBAuthor, bangumi.MicroTagIAuthor},
	} {
		bTag, iTag := pair[0], pair[1]
		crfStart[iTag] = -6.0
		for prev := 0; prev < numTags; prev++ {
			if prev == bTag || prev == iTag {
				crfTrans[prev*numTags+iTag] = 2.0
				crfTrans[prev*numTags+bTag] = -4.0
			} else {
				crfTrans[prev*numTags+bTag] = 1.0
				crfTrans[prev*numTags+iTag] = -6.0
			}
		}
	}

	var buf []byte
	putU32 := func(v uint32) {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], v)
		buf = append(buf, b[:]...)
	}
	putF16 := func(vals []float32) {
		var b [2]byte
		for _, v := range vals {
			binary.LittleEndian.PutUint16(b[:], extFloat32ToFloat16(v))
			buf = append(buf, b[:]...)
		}
	}
	putF32 := func(vals []float32) {
		var b [4]byte
		for _, v := range vals {
			binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
			buf = append(buf, b[:]...)
		}
	}

	buf = append(buf, []byte("MASM")...)
	putU32(1)
	putU32(channels)
	putU32(numBlocks)
	putU32(kernelSize)
	putU32(192)
	putU32(128)
	putU32(64)
	putU32(vocabSize)
	putU32(hashBuckets)
	putU32(dChar)
	putU32(dHash)
	putU32(dStruct)
	putU32(numTags)
	putU32(headBDim)
	putU32(math.Float32bits(1.0))

	for _, d := range []uint32{1, 2, 4, 8, 1} {
		putU32(d)
	}
	for _, cp := range vocab {
		putU32(cp)
	}
	putF16(eChar)
	putF16(make([]float32, hashBuckets*dHash))
	putF16(make([]float32, hashBuckets*dHash))
	putF16(stemW)
	putF32(make([]float32, channels))
	for i := 0; i < numBlocks; i++ {
		putF16(make([]float32, channels*kernelSize))
		putF32(make([]float32, channels))
		putF16(make([]float32, channels*channels))
		putF32(make([]float32, channels))
	}
	putF16(clsW)
	putF32(clsB)
	putF32(crfStart)
	putF32(crfEnd)
	putF32(crfTrans)
	putF32(make([]float32, headBH1*headBDim))
	putF32(make([]float32, headBH1))
	putF32(make([]float32, headBH2*headBH1))
	putF32(make([]float32, headBH2))
	putF32(make([]float32, headBH2))
	putF32(make([]float32, 1))
	putU32(crc32.ChecksumIEEE(buf))

	eng, err := bangumi.LoadMicroEngine(buf)
	if err != nil {
		t.Fatalf("LoadMicroEngine: %v", err)
	}
	return eng
}

func TestBuildSidecarSearchPlanNilMicroEngineZeroOverhead(t *testing.T) {
	restore := bangumi.SetDefaultMicroEngineForTest(nil)
	defer restore()

	if _, ok := enrichGalleryPartsWithMicro("[CircleA (AuthorB)] 星空下的约定 (Original) [DL版]"); ok {
		t.Fatal("expected enrichGalleryPartsWithMicro to return false when DefaultMicroEngine is nil")
	}

	raw := "[19.09] ナースな彼女の××管理 (COMIC X-EROS #80) [無邪気漢化組] [無修正]"
	planA := buildSidecarSearchPlan([]string{raw}, nil, true, nil)
	planB := buildSidecarSearchPlan([]string{raw}, nil, true, nil)
	if !reflect.DeepEqual(planA, planB) {
		t.Fatalf("non-deterministic plan with nil micro engine")
	}
}

func TestBuildSidecarSearchPlanWithMicroEngineEnrichment(t *testing.T) {
	t.Run("gallery mode absorbs title, alt-title, circle, artist, and parody parens without altering priority", func(t *testing.T) {
		runeTags := map[rune]int{}
		assign := func(s string, tag int) {
			for _, r := range s {
				runeTags[r] = tag
			}
		}
		assign("星空下的约定", bangumi.MicroTagBTitle)
		assign("Starlight", bangumi.MicroTagBAlt)
		assign("画师乙", bangumi.MicroTagBAuthor)
		assign("社团甲", bangumi.MicroTagPubCircle)
		assign("东方红魔乡", bangumi.MicroTagParodyIssue)

		eng := buildExtMetaTestMicroEngine(t, runeTags)
		defer bangumi.SetDefaultMicroEngineForTest(eng)()

		raw := "[社团甲 (画师乙)] 星空下的约定 | Starlight (东方红魔乡) [DL版].cbz"
		plan := buildSidecarSearchPlan([]string{raw}, nil, true, nil)

		rawClean := StripArchiveExt(raw)
		if !plan.exactRawKeys[cjk.ExactTitleKey(rawClean)] {
			t.Fatalf("exactRawKeys missing full raw key: %+v", plan.exactRawKeys)
		}
		if len(plan.orderedQueries) == 0 || plan.orderedQueries[0] != rawClean {
			t.Fatalf("orderedQueries[0] = %v, want %q first", plan.orderedQueries, rawClean)
		}
		// Both artist AND circle/publisher must enter authorKeys.
		if !slices.Contains(plan.authorKeys, cjk.ExactTitleKey("画师乙")) {
			t.Errorf("authorKeys missing artist 画师乙: %v", plan.authorKeys)
		}
		if !slices.Contains(plan.authorKeys, cjk.ExactTitleKey("社团甲")) {
			t.Errorf("authorKeys missing circle 社团甲: %v", plan.authorKeys)
		}
		// Parenthesized parody context must be captured in parenContextRaw / parenContextKeys
		// and never leak into primaryCoreKeys.
		if !slices.Contains(plan.parenContextRaw, "东方红魔乡") || !slices.Contains(plan.parenContextKeys, cjk.ExactTitleKey("东方红魔乡")) {
			t.Errorf("parenContext missing 东方红魔乡: raw=%v keys=%v", plan.parenContextRaw, plan.parenContextKeys)
		}
		if slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("东方红魔乡")) {
			t.Errorf("parody leaked into primaryCoreKeys: %v", plan.primaryCoreKeys)
		}
		if !slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("星空下的约定")) ||
			!slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("Starlight")) {
			t.Errorf("primaryCoreKeys missing micro titles: %v", plan.primaryCoreKeys)
		}
	})

	t.Run("author-first bracket gallery adds supplemental title recall & core keys after regex primary", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "隐藏书名" {
			runeTags[r] = bangumi.MicroTagBTitle
		}
		for _, r := range "副标译作" {
			runeTags[r] = bangumi.MicroTagBAlt
		}
		for _, r := range "画师丙" {
			runeTags[r] = bangumi.MicroTagBAuthor
		}
		for _, r := range "社团丁" {
			runeTags[r] = bangumi.MicroTagPubCircle
		}

		eng := buildExtMetaTestMicroEngine(t, runeTags)
		defer bangumi.SetDefaultMicroEngineForTest(eng)()

		raw := "[画师丙][隐藏书名][副标译作][社团丁][DL版]"
		plan := buildSidecarSearchPlan([]string{raw}, nil, true, nil)

		if len(plan.primaryCoreKeys) == 0 || plan.primaryCoreKeys[0] != cjk.ExactTitleKey("画师丙") {
			t.Fatalf("existing primaryCoreKeys[0] priority changed: %v", plan.primaryCoreKeys)
		}
		if !slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("隐藏书名")) {
			t.Errorf("micro title 隐藏书名 not added to primaryCoreKeys: %v", plan.primaryCoreKeys)
		}
		if !slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey("副标译作")) {
			t.Errorf("micro alt title 副标译作 not added to primaryCoreKeys: %v", plan.primaryCoreKeys)
		}
		if !slices.Contains(plan.orderedQueries, "隐藏书名") || !slices.Contains(plan.orderedQueries, "副标译作") {
			t.Errorf("micro titles not added to orderedQueries: %v", plan.orderedQueries)
		}
		if !slices.Contains(plan.authorKeys, cjk.ExactTitleKey("社团丁")) {
			t.Errorf("micro publisher/circle 社团丁 not added to authorKeys: %v", plan.authorKeys)
		}
	})

	t.Run("magazine issue in Parodies is never injected into parenContext", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "快楽天杂志" {
			runeTags[r] = bangumi.MicroTagBTitle
		}
		for _, r := range "2024年05月号-" {
			runeTags[r] = bangumi.MicroTagParodyIssue
		}

		eng := buildExtMetaTestMicroEngine(t, runeTags)
		defer bangumi.SetDefaultMicroEngineForTest(eng)()

		// Bare issue outside parens -> must NOT enter parenContext
		planA := buildSidecarSearchPlan([]string{"快楽天杂志 2024年05月号 [DL版]"}, nil, true, nil)
		if len(planA.parenContextRaw) != 0 || len(planA.parenContextKeys) != 0 {
			t.Fatalf("bare magazine issue leaked into parenContext: raw=%v keys=%v", planA.parenContextRaw, planA.parenContextKeys)
		}

		// Parenthesized issue -> enrichGalleryPartsWithMicro must filter it out as a magazine issue
		mp, _ := enrichGalleryPartsWithMicro("快楽天杂志 (2024-05) [DL版]")
		if len(mp.parodyParens) != 0 {
			t.Fatalf("parenthesized magazine issue leaked into parodyParens: %v", mp.parodyParens)
		}
	})

	t.Run("openMeta (non-gallery) mode absorbs micro titles, authors, and parody parens", func(t *testing.T) {
		runeTags := map[rune]int{}
		for _, r := range "星海物语" {
			runeTags[r] = bangumi.MicroTagBTitle
		}
		for _, r := range "StarSea" {
			runeTags[r] = bangumi.MicroTagBAlt
		}
		for _, r := range "作者戊" {
			runeTags[r] = bangumi.MicroTagBAuthor
		}
		for _, r := range "幻想社" {
			runeTags[r] = bangumi.MicroTagPubCircle
		}
		for _, r := range "原创世界" {
			runeTags[r] = bangumi.MicroTagParodyIssue
		}

		eng := buildExtMetaTestMicroEngine(t, runeTags)
		defer bangumi.SetDefaultMicroEngineForTest(eng)()

		raw := "[幻想社 (作者戊)] 星海物语 | StarSea (原创世界) [DL版]"
		plan := buildSidecarSearchPlan([]string{raw}, nil, false, nil)

		if !slices.Contains(plan.queryCoreKeys, cjk.ExactTitleKey("星海物语")) ||
			!slices.Contains(plan.queryCoreKeys, cjk.ExactTitleKey("StarSea")) {
			t.Errorf("openMeta queryCoreKeys missing micro titles: %v", plan.queryCoreKeys)
		}
		if !slices.Contains(plan.authorKeys, cjk.ExactTitleKey("作者戊")) ||
			!slices.Contains(plan.authorKeys, cjk.ExactTitleKey("幻想社")) {
			t.Errorf("openMeta authorKeys missing author/circle: %v", plan.authorKeys)
		}
		if !slices.Contains(plan.parenContextRaw, "原创世界") || !slices.Contains(plan.parenContextKeys, cjk.ExactTitleKey("原创世界")) {
			t.Errorf("openMeta parenContext missing 原创世界: raw=%v keys=%v", plan.parenContextRaw, plan.parenContextKeys)
		}
	})

	t.Run("magazine issue raw filename never injects bare issueless magazine title into gallery plan", func(t *testing.T) {
		raw := "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]"
		plan := buildSidecarSearchPlan([]string{raw}, nil, true, []string{raw})
		bareKey := cjk.ExactTitleKey("COMIC BAVEL")
		if slices.Contains(plan.primaryCoreKeys, bareKey) {
			t.Fatalf("bare issueless magazine title %q leaked into primaryCoreKeys: %v", bareKey, plan.primaryCoreKeys)
		}
		for _, q := range plan.orderedQueries {
			if cjk.ExactTitleKey(q) == bareKey {
				t.Fatalf("bare issueless magazine title %q leaked into orderedQueries: %+v", bareKey, plan.orderedQueries)
			}
		}
	})

	t.Run("structured catalog prefix stripping and cross-bracket guard in enrichGalleryPartsWithMicro", func(t *testing.T) {
		// 1. Synthetic Head A emitting dirty cross-bracket title/author + single-rune noise "鴿"
		//    must be 100% dropped while clean title/author and Fate/stay night [Heaven's Feel] survive.
		dirtyTags := map[rune]int{}
		for _, r := range "虚构星海][虚构青木" {
			dirtyTags[r] = bangumi.MicroTagBTitle
		}
		for _, r := range "鴿" {
			dirtyTags[r] = bangumi.MicroTagBAlt
		}
		for _, r := range "东立][虚构组" {
			dirtyTags[r] = bangumi.MicroTagPubCircle
		}
		engDirty := buildExtMetaTestMicroEngine(t, dirtyTags)
		defer bangumi.SetDefaultMicroEngineForTest(engDirty)()

		rawDirty := "TCA0255[虚构星海][虚构青木][Vol.01-Vol.02鴿][东立][虚构组]"
		mp, _ := enrichGalleryPartsWithMicro(rawDirty)
		for _, v := range append(append(append([]string{}, mp.titles...), mp.altTitles...), mp.authors...) {
			if bangumi.HasUnbalancedOrCrossingBrackets(v) || v == "鴿" || v == "鸽" {
				t.Fatalf("dirty cross-bracket or noise fragment %q leaked in extmeta micro: %+v", v, mp)
			}
		}

		// 2. Valid balanced embedded-bracket title "Fate/stay night [Heaven's Feel]" survives intact.
		fateTags := map[rune]int{}
		for _, r := range "Fate/stay night [Heaven's Feel]" {
			fateTags[r] = bangumi.MicroTagBTitle
		}
		engFate := buildExtMetaTestMicroEngine(t, fateTags)
		defer bangumi.SetDefaultMicroEngineForTest(engFate)()
		mpFate, ok := enrichGalleryPartsWithMicro("Fate/stay night [Heaven's Feel] (角川)")
		if !ok || !slices.Contains(mpFate.titles, "Fate/stay night [Heaven's Feel]") {
			t.Fatalf("valid embedded-bracket title lost in enrichGalleryPartsWithMicro: ok=%v mp=%+v", ok, mpFate)
		}

		// 3. Paren-space/paren-paren crossing spans and unbalanced comma/ideographic-comma
		//    author/circle spans are 100% blocked and never leak into extmeta mp.authors.
		for _, tc := range []struct {
			name      string
			dirtySpan string
			rawInput  string
		}{
			{"paren-space-square", "(虚构白石) [角川]", "「标题甲」 (虚构白石) [角川]"},
			{"paren-paren", "(C103)(同人志)", "「标题甲」 (C103)(同人志)"},
			{"unbalanced-comma-open", "虚构风铃, [虚构青木", "「标题甲」 虚构风铃, [虚构青木"},
			{"unbalanced-ideographic-comma", "虚构星海]、[虚构青木", "「标题甲」 虚构星海]、[虚构青木"},
		} {
			for _, tagKind := range []int{bangumi.MicroTagBAuthor, bangumi.MicroTagPubCircle} {
				tags := map[rune]int{}
				for _, r := range tc.dirtySpan {
					tags[r] = tagKind
				}
				eng := buildExtMetaTestMicroEngine(t, tags)
				restore := bangumi.SetDefaultMicroEngineForTest(eng)
				mpDirty, _ := enrichGalleryPartsWithMicro(tc.rawInput)
				restore()
				if len(mpDirty.authors) != 0 {
					t.Fatalf("[%s tag=%d] enrichGalleryPartsWithMicro(%q) leaked dirty authors: %+v", tc.name, tagKind, tc.rawInput, mpDirty)
				}
			}
		}
	})

	t.Run("real DefaultMicroEngine sidecar plan for catalog prefixes and anti-examples", func(t *testing.T) {
		// Positive cases through buildSidecarSearchPlan with real embedded MicroEngine
		plan1 := buildSidecarSearchPlan([]string{"TCA0255[虚构星海][虚构青木][Vol.01末][东立]"}, nil, true, nil)
		if !slices.Contains(plan1.primaryCoreKeys, cjk.ExactTitleKey("虚构星海")) {
			t.Fatalf("TCA0255 sidecar primaryCoreKeys missing 虚构星海: %v", plan1.primaryCoreKeys)
		}
		if !slices.Contains(plan1.authorKeys, cjk.ExactTitleKey("虚构青木")) {
			t.Fatalf("TCA0255 sidecar authorKeys missing 虚构青木: %v", plan1.authorKeys)
		}
		if slices.Contains(plan1.primaryCoreKeys, cjk.ExactTitleKey("末")) {
			t.Fatalf("single-rune noise 末 leaked into primaryCoreKeys: %v", plan1.primaryCoreKeys)
		}

		plan2 := buildSidecarSearchPlan([]string{"CNA0137[虚构风铃](虚构白石)[Vol.01][角川]"}, nil, true, nil)
		if !slices.Contains(plan2.primaryCoreKeys, cjk.ExactTitleKey("虚构风铃")) {
			t.Fatalf("CNA0137 sidecar primaryCoreKeys missing 虚构风铃: %v", plan2.primaryCoreKeys)
		}
		if !slices.Contains(plan2.authorKeys, cjk.ExactTitleKey("虚构白石")) {
			t.Fatalf("CNA0137 sidecar authorKeys missing 虚构白石: %v", plan2.authorKeys)
		}
		if slices.Contains(plan2.parenContextKeys, cjk.ExactTitleKey("虚构白石")) {
			t.Fatalf("CNA0137 adjacent author falsely entered parenContextKeys: %v", plan2.parenContextKeys)
		}

		plan3 := buildSidecarSearchPlan([]string{"[虚构物语](虚构作者)[Vol.01]"}, nil, true, nil)
		if !slices.Contains(plan3.primaryCoreKeys, cjk.ExactTitleKey("虚构物语")) {
			t.Fatalf("[虚构物语](虚构作者)[Vol.01] sidecar primaryCoreKeys missing 虚构物语: %v", plan3.primaryCoreKeys)
		}
		if !slices.Contains(plan3.authorKeys, cjk.ExactTitleKey("虚构作者")) {
			t.Fatalf("[虚构物语](虚构作者)[Vol.01] sidecar authorKeys missing 虚构作者: %v", plan3.authorKeys)
		}

		// Anti-examples preserve intact titles in sidecar plan
		for _, tc := range []struct {
			raw       string
			wantTitle string
		}{
			{"AKB0048[虚构森田][角川]", "AKB0048"},
			{"X[CLAMP]", "X"},
			{"07-GHOST[虚构雨宫]", "07-GHOST"},
		} {
			plan := buildSidecarSearchPlan([]string{tc.raw}, nil, true, nil)
			if !slices.Contains(plan.primaryCoreKeys, cjk.ExactTitleKey(tc.wantTitle)) {
				t.Errorf("buildSidecarSearchPlan(%q) lost primaryCoreKey %q: %v", tc.raw, tc.wantTitle, plan.primaryCoreKeys)
			}
		}
	})
}
