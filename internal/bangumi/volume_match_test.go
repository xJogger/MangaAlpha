package bangumi

import (
	"testing"
)

func TestMatchBooksToTankobonsVolumePatternsAndMissingVolumes(t *testing.T) {
	tankobons := []TankobonSubject{
		{SubjectID: 1001, Name: "葬送のフリーレン (1)", NameCN: "葬送的芙莉莲 (1)", Date: "2020-08-18", ISBN: "978-4098501809", Order: 1},
		{SubjectID: 1002, Name: "葬送のフリーレン (2)", NameCN: "葬送的芙莉莲 (2)", Date: "2020-10-16", ISBN: "978-4098501816", Order: 2},
		{SubjectID: 1003, Name: "葬送のフリーレン 03", NameCN: "葬送的芙莉莲 第3卷", Date: "2020-12-18", ISBN: "978-4098502851", Order: 3},
		{SubjectID: 1004, Name: "葬送のフリーレン Vol.4", NameCN: "", Date: "2021-03-17", ISBN: "978-4098504909", Order: 4},
	}

	// Missing volumes (local only has Vol.03 and Vol.04): MUST bind to 1003 and 1004, NEVER shift to 1001/1002!
	missingBooks := []VolumeMatchBook{
		{BookID: "b3", Name: "[山田钟人] 葬送的芙莉莲 Vol.03 (2023) [1080p].cbz"},
		{BookID: "b4", Name: "葬送的芙莉莲 第4卷 [东立][200P].zip"},
	}
	got := MatchBooksToTankobons(500, false, missingBooks, tankobons)
	if len(got) != 2 {
		t.Fatalf("expected 2 matches for missing volumes test, got %+v", got)
	}
	if got[0].BookID != "b3" || got[0].SubjectID != 1003 || got[0].MatchedBy != "volume_number" ||
		got[0].Title != "" || got[0].ISBN != "978-4098502851" {
		t.Fatalf("unexpected match for b3: %+v", got[0])
	}
	if got[1].BookID != "b4" || got[1].SubjectID != 1004 || got[1].MatchedBy != "volume_number" ||
		got[1].Title != "" || got[1].Date != "2021-03-17" {
		t.Fatalf("unexpected match for b4: %+v", got[1])
	}

	// Omnibus range (Vol.01-02) extracts starting volume 1, bracketed/trailing numbers, v-prefix, and fallback book.Number.
	mixedBooks := []VolumeMatchBook{
		{BookID: "omni", Name: "葬送的芙莉莲 Vol.01-02.cbz"},
		{BookID: "paren", Name: "葬送的芙莉莲 (02) [1600px].cbz"},
		{BookID: "vpref", Name: "葬送的芙莉莲 v3.rar"},
		{BookID: "numfield", Name: "葬送的芙莉莲.cbz", Number: "4"},
	}
	mixedGot := MatchBooksToTankobons(500, false, mixedBooks, tankobons)
	wantIDs := map[string]int64{"omni": 1001, "paren": 1002, "vpref": 1003, "numfield": 1004}
	if len(mixedGot) != len(wantIDs) {
		t.Fatalf("expected %d mixed matches, got %+v", len(wantIDs), mixedGot)
	}
	for _, r := range mixedGot {
		if r.SubjectID != wantIDs[r.BookID] {
			t.Fatalf("book %s matched subject %d, want %d", r.BookID, r.SubjectID, wantIDs[r.BookID])
		}
	}

	// Noise-only filenames with year/resolution (no volume number) must NOT falsely match Vol.2023 or Vol.1080!
	noiseBooks := []VolumeMatchBook{
		{BookID: "noise1", Name: "葬送的芙莉莲 (2023) [1080p][180P].cbz"},
	}
	if res := MatchBooksToTankobons(500, false, noiseBooks, tankobons); len(res) != 0 {
		t.Fatalf("expected year/resolution noise not to match, got %+v", res)
	}
}

func TestMatchBooksToTankobonsBlocksSingleChapters(t *testing.T) {
	tankobons := []TankobonSubject{
		{SubjectID: 2001, NameCN: "海贼王 (1)", Order: 1},
		{SubjectID: 2002, NameCN: "海贼王 (2)", Order: 2},
		{SubjectID: 2003, NameCN: "海贼王 (3)", Order: 3},
	}

	books := []VolumeMatchBook{
		{BookID: "ch1", Name: "第01话.cbz", Number: "1"},
		{BookID: "ch2", Name: "海贼王 02話.zip"},
		{BookID: "ch3", Name: "海贼王 第3回.cbz"},
		{BookID: "ch4", Name: "One Piece Ch.01.cbz"},
		{BookID: "ch5", Name: "One_Piece_Chapter_02.cbz"},
		{BookID: "ch6", Name: "One Piece Ep.03.cbz"},
		{BookID: "ch7", Name: "One Piece Episode 1.cbz"},
		// Has explicit volume marker alongside chapter marker -> allowed and matches Vol 2!
		{BookID: "vol_ch", Name: "海贼王 Vol.02 Ch.12.cbz"},
	}

	got := MatchBooksToTankobons(600, false, books, tankobons)
	if len(got) != 1 || got[0].BookID != "vol_ch" || got[0].SubjectID != 2002 {
		t.Fatalf("expected only vol_ch to match tankobon 2002, got %+v", got)
	}
}

func TestMatchBooksToTankobonsExtrasAndPartsAndOrderFallback(t *testing.T) {
	// 1. Two-part 上/下 & 前篇/后篇 + Extra matching by subtitle (never mis-binding regular volumes).
	tankobons := []TankobonSubject{
		{SubjectID: 3001, Name: "作品 (上)", NameCN: "测试作品 (上)", Order: 1},
		{SubjectID: 3002, Name: "作品 (下)", NameCN: "测试作品 (下)", Order: 2},
		{SubjectID: 3003, Name: "作品 公式ガイド", NameCN: "测试作品 公式书", Order: 3},
		{SubjectID: 3004, Name: "作品 外伝", NameCN: "测试作品 番外篇", Order: 4},
	}
	books := []VolumeMatchBook{
		{BookID: "b_up", Name: "测试作品 上.cbz"},
		{BookID: "b_down", Name: "测试作品 下.cbz"},
		{BookID: "b_guide", Name: "测试作品 公式书.cbz"},
		{BookID: "b_extra", Name: "番外篇.cbz"},
		// Unmatched extra (even with Vol.01 in name) MUST NOT hijack volume 1!
		{BookID: "b_unmatched_sp", Name: "测试作品 Vol.01 特典小册子.cbz"},
	}
	got := MatchBooksToTankobons(700, false, books, tankobons)
	if len(got) != 4 {
		t.Fatalf("expected 4 matches, got %+v", got)
	}
	want := map[string]struct {
		id int64
		by string
	}{
		"b_up":    {3001, "volume_number"},
		"b_down":  {3002, "volume_number"},
		"b_guide": {3003, "title"},
		"b_extra": {3004, "title"},
	}
	for _, r := range got {
		w, ok := want[r.BookID]
		if !ok || r.SubjectID != w.id || r.MatchedBy != w.by {
			t.Fatalf("unexpected match result %+v", r)
		}
	}

	// 2. Three-part 上/中/下 mapped against numbered tankobons 1/2/3.
	triTankobons := []TankobonSubject{
		{SubjectID: 3101, NameCN: "三部曲 (1)", Order: 1},
		{SubjectID: 3102, NameCN: "三部曲 (2)", Order: 2},
		{SubjectID: 3103, NameCN: "三部曲 (3)", Order: 3},
	}
	triBooks := []VolumeMatchBook{
		{BookID: "t1", Name: "三部曲 上卷.cbz"},
		{BookID: "t2", Name: "三部曲 中卷.cbz"},
		{BookID: "t3", Name: "三部曲 下卷.cbz"},
	}
	triGot := MatchBooksToTankobons(710, false, triBooks, triTankobons)
	if len(triGot) != 3 || triGot[0].SubjectID != 3101 || triGot[1].SubjectID != 3102 || triGot[2].SubjectID != 3103 {
		t.Fatalf("unexpected 上/中/下 match: %+v", triGot)
	}

	// 3. 前篇/后篇 mapped to 1/2.
	frontBackGot := MatchBooksToTankobons(710, false, []VolumeMatchBook{
		{BookID: "f", Name: "三部曲 前篇.cbz"},
		{BookID: "b", Name: "三部曲 后篇.cbz"},
	}, triTankobons[:2])
	if len(frontBackGot) != 2 || frontBackGot[0].SubjectID != 3101 || frontBackGot[1].SubjectID != 3102 {
		t.Fatalf("unexpected 前篇/后篇 match: %+v", frontBackGot)
	}

	// 4. Order fallback when tankobon titles lack explicit volume numbers and Order is consistent/monotonic.
	untitledTankobons := []TankobonSubject{
		{SubjectID: 4001, NameCN: "序幕之章", Order: 1},
		{SubjectID: 4002, NameCN: "觉醒之章", Order: 2},
		{SubjectID: 4003, NameCN: "终焉之章", Order: 3},
	}
	ordGot := MatchBooksToTankobons(800, false, []VolumeMatchBook{
		{BookID: "o1", Name: "Vol.01.cbz"},
		{BookID: "o3", Name: "Vol.03.cbz"},
	}, untitledTankobons)
	if len(ordGot) != 2 || ordGot[0].SubjectID != 4001 || ordGot[1].SubjectID != 4003 {
		t.Fatalf("unexpected monotonic Order fallback match: %+v", ordGot)
	}

	// 5. Inconsistent Order (e.g. Order 1 has Vol.2, Order 2 is untitled) MUST NOT blindly assign Vol.2 to Order 2.
	inconsistentTankobons := []TankobonSubject{
		{SubjectID: 4101, NameCN: "漫画 (2)", Order: 1},
		{SubjectID: 4102, NameCN: "未知副标题", Order: 2},
	}
	incGot := MatchBooksToTankobons(810, false, []VolumeMatchBook{
		{BookID: "i2", Name: "漫画 Vol.02.cbz"},
	}, inconsistentTankobons)
	if len(incGot) != 1 || incGot[0].SubjectID != 4101 {
		t.Fatalf("expected explicit Vol.2 to win 4101 without Order collision, got %+v", incGot)
	}
}

func TestMatchBooksToTankobonsEmptyTankobonsPolicies(t *testing.T) {
	// One-shot / single-book series with no tankobons -> fallback to parentSubjectID.
	oneBook := []VolumeMatchBook{{BookID: "single", Name: "短篇集.cbz"}}
	resSingle := MatchBooksToTankobons(9001, true, oneBook, nil)
	if len(resSingle) != 1 || resSingle[0].SubjectID != 9001 || resSingle[0].MatchedBy != "oneshot_fallback" ||
		resSingle[0].CoverURL != "https://api.bgm.tv/v0/subjects/9001/image?type=common" {
		t.Fatalf("unexpected oneshot fallback: %+v", resSingle)
	}

	// Single book in a non-oneshot series with no tankobons also falls back (unless single-chapter file).
	resOneVol := MatchBooksToTankobons(9002, false, []VolumeMatchBook{{BookID: "v1", Name: "全一卷.cbz"}}, nil)
	if len(resOneVol) != 1 || resOneVol[0].SubjectID != 9002 || resOneVol[0].MatchedBy != "oneshot_fallback" {
		t.Fatalf("unexpected single-book fallback: %+v", resOneVol)
	}

	// Multi-book series with no tankobons -> MUST return empty (never stamp series cover onto every volume).
	multiBooks := []VolumeMatchBook{
		{BookID: "m1", Name: "Vol.01.cbz"},
		{BookID: "m2", Name: "Vol.02.cbz"},
	}
	if resMulti := MatchBooksToTankobons(9003, false, multiBooks, nil); len(resMulti) != 0 {
		t.Fatalf("expected 0 matches for multi-volume series without tankobons, got %+v", resMulti)
	}
}

func TestVolumeMatchCompletionTagsAndDuplicateVolumes(t *testing.T) {
	chapter := VolumeMatchBook{BookID: "chapter", Name: "作品 第1话 [全1卷] [完结].cbz", Number: "1"}
	targets := []TankobonSubject{{SubjectID: 101, Name: "作品 Vol.01"}, {SubjectID: 102, Name: "作品 Vol.02"}}
	for _, relations := range [][]TankobonSubject{targets, nil} {
		if matches := MatchBooksToTankobons(100, true, []VolumeMatchBook{chapter}, relations); len(matches) != 0 {
			t.Fatalf("chapter matched as a volume: %+v", matches)
		}
	}
	books := []VolumeMatchBook{
		{BookID: "range", Name: "作品 Vol.01-02.cbz"},
		{BookID: "exact", Name: "作品 Vol.01.cbz"},
	}
	if matches := MatchBooksToTankobons(100, false, books, targets); len(matches) != 1 || matches[0].BookID != "exact" || matches[0].SubjectID != 101 {
		t.Fatalf("exact volume did not beat the range: %+v", matches)
	}
	books[0].Name = "作品 Vol.01 [Other Edition].cbz"
	matches := MatchBooksToTankobons(100, false, books, targets)
	if len(matches) != 2 || matches[0].SubjectID != 101 || matches[1].SubjectID != 101 {
		t.Fatalf("expected equal-priority duplicate editions to share 101, got %+v", matches)
	}

	ccBooks := []VolumeMatchBook{
		{BookID: "cc1", Name: "[C.C] Vol.35.zip"},
		{BookID: "cc2", Name: "[Vol_35].zip"},
		{BookID: "rev", Name: "作品 Vol.01 修正版.zip"},
	}
	ccTargets := []TankobonSubject{
		{SubjectID: 201, Name: "作品 (1)"},
		{SubjectID: 235, Name: "作品 (35)"},
	}
	ccGot := MatchBooksToTankobons(200, false, ccBooks, ccTargets)
	if len(ccGot) != 3 || ccGot[0].SubjectID != 235 || ccGot[1].SubjectID != 235 || ccGot[2].SubjectID != 201 {
		t.Fatalf("expected shared multi-edition matches, got %+v", ccGot)
	}
}

func TestMatchBooksToTankobonsSeriesLevelExtraKeywords(t *testing.T) {
	// IsVolumeExtra keeps its independent behavior on standalone strings.
	if !IsVolumeExtra("魔法禁書目錄外傳 科學超電磁砲") {
		t.Fatal("expected IsVolumeExtra to keep matching standalone strings with 外伝")
	}

	// 1. Series title itself contains 外伝 in both tankobons and books.
	railgunTankobons := []TankobonSubject{
		{SubjectID: 5001, Name: "とある魔術の禁書目録外伝 とある科学の超電磁砲 (1)", NameCN: "某科学的超电磁炮 (1)", Order: 1},
		{SubjectID: 5002, Name: "とある魔術の禁書目録外伝 とある科学の超電磁砲 (2)", NameCN: "某科学的超电磁炮 (2)", Order: 2},
		{SubjectID: 5003, Name: "とある科学の超電磁砲 公式ガイド", NameCN: "某科学的超电磁炮 公式书", Order: 3},
	}
	railgunBooks := []VolumeMatchBook{
		{BookID: "r1", Name: "魔法禁書目錄外傳 科學超電磁砲 Vol.01.cbz"},
		{BookID: "r2", Name: "魔法禁書目錄外傳 科學超電磁砲 Vol.02.cbz"},
		{BookID: "r_bonus", Name: "魔法禁書目錄外傳 科學超電磁砲 特典小册子.cbz"},
	}
	got := MatchBooksToTankobons(5000, false, railgunBooks, railgunTankobons)
	if len(got) != 2 || got[0].BookID != "r1" || got[0].SubjectID != 5001 || got[1].BookID != "r2" || got[1].SubjectID != 5002 {
		t.Fatalf("series-title 外传 failed to match volumes cleanly or hijacked bonus: %+v", got)
	}

	// 2. Local books alone carry series-level 外传 prefix while tankobon names omit it.
	plainTankobons := []TankobonSubject{
		{SubjectID: 5101, NameCN: "某科学的超电磁炮 (1)", Order: 1},
		{SubjectID: 5102, NameCN: "某科学的超电磁炮 (2)", Order: 2},
	}
	localOnlyBooks := []VolumeMatchBook{
		{BookID: "l1", Name: "[汉化组A] 魔法禁书目录外传 科学超电磁炮 Vol.01.cbz"},
		{BookID: "l2", Name: "[汉化组B] 魔法禁书目录外传 科学超电磁炮 Vol.02.cbz"},
	}
	gotLocal := MatchBooksToTankobons(5100, false, localOnlyBooks, plainTankobons)
	if len(gotLocal) != 2 || gotLocal[0].SubjectID != 5101 || gotLocal[1].SubjectID != 5102 {
		t.Fatalf("local-only series-level 外传 failed: %+v", gotLocal)
	}

	// 3. Trailing bonus marker across multiple books (NOT in common prefix) stays extra!
	suffixExtras := []VolumeMatchBook{
		{BookID: "e1", Name: "作品 Vol.01 特典.cbz"},
		{BookID: "e2", Name: "作品 Vol.02 特典.cbz"},
	}
	if res := MatchBooksToTankobons(5100, false, suffixExtras, plainTankobons); len(res) != 0 {
		t.Fatalf("trailing 特典 marker must not hijack numbered volumes: %+v", res)
	}
}

func TestMatchBooksToTankobonsCircledFullwidthChineseAndMarkers(t *testing.T) {
	tankobons := make([]TankobonSubject, 0, 50)
	for i := 1; i <= 50; i++ {
		tankobons = append(tankobons, TankobonSubject{
			SubjectID: int64(6000 + i),
			Name:      "テスト作品 (" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ")",
			Order:     i,
		})
	}
	// Replace a few tankobon titles with circled / fullwidth / Chinese / glued forms too.
	tankobons[0].Name = "屍錄 御姐殭屍①"
	tankobons[1].Name = "南島教師②"
	tankobons[2].Name = "漫画③"
	tankobons[10].Name = "作品 第十一卷"
	tankobons[11].Name = "作品 12END"
	tankobons[20].Name = "作品㉑"
	tankobons[49].Name = "作品㊿"

	cases := []struct {
		id     string
		name   string
		wantID int64
	}{
		{"c1", "屍錄 御姐殭屍①.cbz", 6001},
		{"c2", "南島教師②.cbz", 6002},
		{"c3", "漫画③.zip", 6003},
		{"c21", "作品㉑.cbz", 6021},
		{"c50", "作品㊿.cbz", 6050},
		{"fw1", "十月堂舊書事１.zip", 6001},
		{"fw2", "十月堂舊書事 第２卷.cbz", 6002},
		{"fw3", "十月堂舊書事（３）.cbz", 6003},
		{"fw801", "塵８01.zip", 6001},
		{"cn4", "作品 第四册.cbz", 6004},
		{"cn11", "作品 第十一卷.cbz", 6011},
		{"cn23", "作品 第二十三集.cbz", 6023},
		{"cn1_suf", "作品 卷一.cbz", 6001},
		{"cn12_suf", "作品 卷十二.cbz", 6012},
		{"cn12_jp", "作品 第十二巻.cbz", 6012},
		{"cn_ch", "作品 第一卷 第11话.cbz", 6001},
		{"glued_end", "Gunrunner11End.rar", 6011},
		{"mark", "Nekurogu_01 mark.rar", 6001},
		{"wan", "作品 05完.zip", 6005},
		{"end_upper", "作品 12END.cbz", 6012},
		{"fix", "作品_03_fix.rar", 6003},
		{"rev_zh", "作品 04 修正版.zip", 6004},
	}

	for _, tc := range cases {
		got := MatchBooksToTankobons(6000, false, []VolumeMatchBook{{BookID: tc.id, Name: tc.name}}, tankobons)
		if len(got) != 1 || got[0].BookID != tc.id || got[0].SubjectID != tc.wantID {
			t.Errorf("book %s (%q) got %+v, want subject %d", tc.id, tc.name, got, tc.wantID)
		}
	}

	// Circled range beats nothing when alone, and single circled volume beats circled range.
	rangeVsSingle := MatchBooksToTankobons(6000, false, []VolumeMatchBook{
		{BookID: "cr", Name: "作品①-②.cbz"},
		{BookID: "cs", Name: "作品①.cbz"},
	}, tankobons)
	if len(rangeVsSingle) != 1 || rangeVsSingle[0].BookID != "cs" || rangeVsSingle[0].SubjectID != 6001 {
		t.Fatalf("expected single circled volume to beat circled range, got %+v", rangeVsSingle)
	}

	// Negative guards: single chapters, noise tags, and title-embedded numbers must NEVER match!
	negatives := []VolumeMatchBook{
		{BookID: "ch_end", Name: "Ch.11End.cbz"},
		{BookID: "ch_zh_end", Name: "第11话完.cbz"},
		{BookID: "year", Name: "作品 (2023).cbz"},
		{BookID: "res1", Name: "作品 1080p.cbz"},
		{BookID: "res2", Name: "作品 200P.cbz"},
		{BookID: "r18", Name: "作品 R18.cbz"},
		{BookID: "c100", Name: "作品 C100.cbz"},
		{BookID: "rev2", Name: "作品 rev2.cbz"},
		{BookID: "lv999", Name: "LV999.cbz"},
		{BookID: "title20", Name: "20世纪少年.cbz"},
		{BookID: "title3", Name: "3月的狮子.cbz"},
		{BookID: "dragonball", Name: "七龙珠.cbz"},
		{BookID: "twelve", Name: "十二国记.cbz"},
		{BookID: "fw_year", Name: "作品２０２３.cbz"},
		{BookID: "fw_r18", Name: "作品 Ｒ１８.cbz"},
	}
	if negGot := MatchBooksToTankobons(6000, false, negatives, tankobons); len(negGot) != 0 {
		t.Fatalf("expected negative guard titles not to match, got %+v", negGot)
	}
	// Full-10-volume series tag must not override Vol.02!
	fullTen := []VolumeMatchBook{{BookID: "v2", Name: "作品 [全十卷] Vol.02.cbz"}}
	if fullGot := MatchBooksToTankobons(6000, false, fullTen, tankobons); len(fullGot) != 1 || fullGot[0].SubjectID != 6002 {
		t.Fatalf("expected Vol.02 to beat [全十卷], got %+v", fullGot)
	}
}

func TestMatchBooksToSeriesRelations(t *testing.T) {
	book := func(id int64, kind int, name string) TankobonSubject {
		return TankobonSubject{
			SubjectID: id, RelationType: kind, Name: name, NameCN: name, NSFWKnown: true,
			CoverURL: "https://covers.example/volume", Date: "2020-02-01", ISBN: "978-123", Summary: "Volume details",
		}
	}
	colorWalk := book(30, relationTypeAlbum, "ONE PIECE COLOR WALK 画集")
	colorWalk.IsSeries = true
	colorWalk.SubTankobons = []TankobonSubject{
		book(31, relationTypeTankobon, "ONE PIECE COLOR WALK 1"),
		book(33, relationTypeTankobon, "ONE PIECE COLOR WALK 第3卷"),
	}
	guide := book(40, relationTypeOther, "TSUBASA翼公式导读手册")
	guide.IsSeries = true
	guide.SubTankobons = []TankobonSubject{book(42, relationTypeTankobon, "TSUBASA翼公式导读手册 (2)")}
	for _, tc := range []struct {
		name, parent, local string
		related, offprints  []TankobonSubject
		want                int64
		by                  string
	}{
		{"side story zero", "Another", "Another 0.cbz", []TankobonSubject{book(11, relationTypeSideStory, "Another 0卷")}, nil, 11, "related_volume_zero"},
		{"prequel zero", "咒术回战", "Vol_00", []TankobonSubject{book(12, relationTypePrequel, "咒术回战 0")}, nil, 12, "related_volume_zero"},
		{"Japanese zero", "聖闘士星矢EPISODE.G", "聖鬥士星矢EPISODE.G Vol_00.zip", []TankobonSubject{book(13, relationTypePrequel, "聖闘士星矢EPISODE.G (0)")}, nil, 13, "related_volume_zero"},
		{"bracketed zero", "Another", "Another [0].cbz", []TankobonSubject{book(15, relationTypeOther, "Another Vol.0")}, nil, 15, "related_volume_zero"},
		{"zero chapter in CJK", "Another", "Another 第0话.cbz", []TankobonSubject{book(11, relationTypeSideStory, "Another 0卷")}, nil, 0, ""},
		{"zero chapter in Latin", "Another", "Another Ch.00.zip", []TankobonSubject{book(11, relationTypeSideStory, "Another 0卷")}, nil, 0, ""},
		{"no explicit zero in candidate", "Another", "Another 第0集.cbz", []TankobonSubject{book(11, relationTypeSideStory, "Another 番外篇")}, nil, 0, ""},
		{"no related zero", "Another", "Another Vol.00.cbz", nil, nil, 0, ""},
		{"zero ambiguity", "Another", "Another 00.cbz", []TankobonSubject{book(11, relationTypeSideStory, "Another 0卷"), book(12, relationTypeOther, "Another (0)")}, nil, 0, ""},
		{"side story title", "蟲師", "蟲師 特別篇 蝕日之影.cbz", []TankobonSubject{book(21, relationTypeSideStory, "蟲師 蝕日之影")}, nil, 21, "related_title"},
		{"independent subtitle", "蟲師", "蝕日之影.cbz", []TankobonSubject{book(21, relationTypeSideStory, "蟲師 蝕日之影")}, nil, 21, "related_title"},
		{"unique album", "ONE PIECE", "ONE PIECE (画集).cbz", []TankobonSubject{book(22, relationTypeAlbum, "Color Walk")}, nil, 22, "related_title"},
		{"ambiguous album", "ONE PIECE", "ONE PIECE artbook.cbz", []TankobonSubject{book(22, relationTypeAlbum, "Color Walk"), book(26, relationTypeAlbum, "Color Walk Special")}, nil, 0, ""},
		{"compound title across relation types", "Fixture", "Fixture 公式画集 Moonlight.cbz", []TankobonSubject{book(24, relationTypeOther, "Fixture 公式画集 Moonlight"), book(25, relationTypeAlbum, "Sunrise")}, nil, 24, "related_title"},
		{"compound type hints include other", "Fixture", "Fixture 公式画集.cbz", []TankobonSubject{book(24, relationTypeOther, "Fixture 设定集 Moonlight")}, nil, 24, "related_title"},
		{"compound type hints remain ambiguous", "Fixture", "Fixture 公式画集.cbz", []TankobonSubject{book(24, relationTypeOther, "Fixture 设定集 Moonlight"), book(25, relationTypeAlbum, "Sunrise")}, nil, 0, ""},
		{"sole album marked complete", "Fixture", "Fixture 画集（全一卷）.cbz", []TankobonSubject{book(24, relationTypeAlbum, "Moonlight")}, nil, 24, "related_title"},
		{"sole guide marked complete", "Fixture", "Fixture 公式书 全1卷.cbz", []TankobonSubject{book(24, relationTypeOther, "Fixture Fanbook Moonlight")}, nil, 24, "related_title"},
		{"only one actual guide", "TSUBASA翼", "TSUBASA翼 公式书.cbz", []TankobonSubject{book(23, relationTypeOther, "羽翼设定集"), book(24, relationTypeOther, "羽翼特典")}, nil, 23, "related_title"},
		{"unknown subtitle never uses type fallback", "TSUBASA翼", "TSUBASA翼 画集 完全不同.cbz", []TankobonSubject{book(23, relationTypeAlbum, "羽翼画集")}, nil, 0, ""},
		{"album child", "ONE PIECE", "color.walk.3.cbz", []TankobonSubject{colorWalk}, nil, 33, "related_title"},
		{"guide child", "TSUBASA翼", "公式导读手册 Vol_02.zip", []TankobonSubject{guide}, nil, 42, "related_title"},
		{"ambiguous related series by type", "TSUBASA翼", "公式导读手册 Vol_02.zip", []TankobonSubject{guide, {SubjectID: 50, RelationType: relationTypeOther, Name: "TSUBASA翼公式导读手册", IsSeries: true, SubTankobons: []TankobonSubject{book(52, relationTypeTankobon, "TSUBASA翼公式导读手册 (2)")}}}, nil, 0, ""},
		{"no parent fallback for missing child", "ONE PIECE", "COLOR WALK 画集 Vol.4.cbz", []TankobonSubject{colorWalk}, nil, 0, ""},
		{"main series still wins", "ONE PIECE", "ONE PIECE Vol.3.cbz", []TankobonSubject{colorWalk, book(35, relationTypeVersion, "ONE PIECE (3)")}, []TankobonSubject{book(3, relationTypeTankobon, "ONE PIECE (3)")}, 3, "volume_number"},
		{"collaboration, alternative, and sequel excluded", "Example", "Example Hidden Story.cbz", []TankobonSubject{book(71, relationTypeCollaboration, "Example Hidden Story"), book(72, relationTypeVersion, "Example Hidden Story"), book(73, relationTypeSequel, "Example Hidden Story")}, nil, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			books := []VolumeMatchBook{{BookID: "first", Name: tc.local}, {BookID: "copy", Name: tc.local}}
			got := MatchBooksToSeriesRelations(100, false, books, SeriesBookRelations{
				Parent: TankobonSubject{SubjectID: 100, Name: tc.parent}, Tankobons: tc.offprints, Related: tc.related,
			})
			if tc.want == 0 {
				if len(got) != 0 {
					t.Fatalf("unexpected match: %+v", got)
				}
				return
			}
			if len(got) != 2 {
				t.Fatalf("expected both copies to match %d, got %+v", tc.want, got)
			}
			for i, result := range got {
				if result.BookID != books[i].BookID || result.SubjectID != tc.want || result.MatchedBy != tc.by {
					t.Fatalf("match = %+v, want book %s, subject %d via %s", result, books[i].BookID, tc.want, tc.by)
				}
				if result.Title != "" || result.CoverURL != "https://covers.example/volume" || !result.NSFWKnown ||
					result.Date != "2020-02-01" || result.ISBN != "978-123" || result.Summary != "Volume details" {
					t.Fatalf("volume metadata = %+v", result)
				}
			}
		})
	}
}

func TestOneshotFallbackWithRelatedBooksAndEditionTags(t *testing.T) {
	relations := SeriesBookRelations{
		Parent:  TankobonSubject{SubjectID: 100, Name: "Fixture Main"},
		Related: []TankobonSubject{{SubjectID: 101, RelationType: relationTypeSideStory, Name: "Moonlight"}},
	}
	for _, suffix := range []string{"(台版)", "（完全版）", "[单行本]", "(全一卷)", "全1卷"} {
		t.Run(suffix, func(t *testing.T) {
			books := []VolumeMatchBook{{BookID: "main", Name: "Fixture Main " + suffix + ".cbz"}}
			got := MatchBooksToSeriesRelations(100, false, books, relations)
			if len(got) != 1 || got[0].SubjectID != 100 || got[0].MatchedBy != "oneshot_fallback" {
				t.Fatalf("expected parent for edition tag %q, got %+v", suffix, got)
			}
		})
	}
	relations.Parent.IsSeries = true
	for _, suffix := range []string{"(Extra) (台版)", "(公式书) (完全版)", "Vol.00 (全一卷)"} {
		books := []VolumeMatchBook{{BookID: "extra", Name: "Fixture Main " + suffix + ".cbz"}}
		if got := MatchBooksToSeriesRelations(100, false, books, relations); len(got) > 0 && got[0].SubjectID == 100 {
			t.Fatalf("supplement unexpectedly matched the parent for %q: %+v", suffix, got)
		}
	}
}

func TestRelatedVolumeMatchProtectsSingleVolumeParent(t *testing.T) {
	parent := TankobonSubject{SubjectID: 100, Name: "Fixture Orbit Guidebook"}
	main := TankobonSubject{
		SubjectID: 200, RelationType: relationTypeOther, Name: "Fixture Orbit", IsSeries: true,
		SubTankobons: []TankobonSubject{
			{SubjectID: 201, Name: "Fixture Orbit Vol.01"},
			{SubjectID: 202, Name: "Fixture Orbit Vol.02"},
		},
	}
	guideSeries := main
	guideSeries.NameCN = "Fixture Orbit Guidebook"
	unmarkedSeries := guideSeries
	unmarkedSeries.IsSeries = false
	unnumberedSeries := main
	unnumberedSeries.SubTankobons = nil
	singleRelated := unnumberedSeries
	singleRelated.IsSeries = false
	extra := TankobonSubject{SubjectID: 300, RelationType: relationTypeSideStory, Name: "Fixture Copper Signal"}
	numberedExtra := extra
	numberedExtra.Name += " Vol.02"
	zero := TankobonSubject{SubjectID: 400, RelationType: relationTypeSideStory, Name: "Fixture Orbit Vol.00"}

	for _, tc := range []struct {
		name, filename string
		seriesParent   bool
		related        TankobonSubject
		want           int64
		by             string
	}{
		{name: "guide keeps its parent", filename: "Fixture Orbit Guidebook Vol.01.zip", related: main, want: 100, by: "oneshot_fallback"},
		{name: "even a guide series cannot replace the parent", filename: "Fixture Orbit Guidebook Vol.01.zip", related: guideSeries, want: 100, by: "oneshot_fallback"},
		{name: "children alone identify a related series", filename: "Fixture Orbit Guidebook Vol.01.zip", related: unmarkedSeries, want: 100, by: "oneshot_fallback"},
		{name: "series without children cannot replace the parent", filename: "Fixture Orbit.zip", related: unnumberedSeries, want: 100, by: "oneshot_fallback"},
		{name: "parent title keeps its own match", filename: "Fixture Orbit Guidebook.zip", related: singleRelated, want: 100, by: "oneshot_fallback"},
		{name: "exact unnumbered extra", filename: "Fixture Copper Signal.zip", related: extra, want: 300, by: "related_title"},
		{name: "partial extra title keeps parent", filename: "Fixture Copper.zip", related: extra, want: 100, by: "oneshot_fallback"},
		{name: "numbered extra keeps parent", filename: "Fixture Copper Signal Vol.02.zip", related: numberedExtra, want: 100, by: "oneshot_fallback"},
		{name: "numbered candidate keeps parent", filename: "Fixture Copper Signal.zip", related: numberedExtra, want: 100, by: "oneshot_fallback"},
		{name: "type alone keeps parent", filename: "番外篇.zip", related: extra, want: 100, by: "oneshot_fallback"},
		{name: "explicit zero can match", filename: "Fixture Orbit Vol.00.zip", related: zero, want: 400, by: "related_volume_zero"},
		{name: "missing zero stays unmatched", filename: "Fixture Orbit Vol.00.zip", related: main},
		{name: "guide hint rules out plain other series", filename: "Fixture Orbit Guidebook Vol.01.zip", seriesParent: true, related: main},
		{name: "guide hint accepts guide series", filename: "Fixture Orbit Guidebook Vol.01.zip", seriesParent: true, related: guideSeries, want: 201, by: "related_title"},
		{name: "plain other series can still match", filename: "Fixture Orbit Vol.01.zip", seriesParent: true, related: main, want: 201, by: "related_title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relations := SeriesBookRelations{Parent: parent, Related: []TankobonSubject{tc.related}}
			relations.Parent.IsSeries = tc.seriesParent
			books := []VolumeMatchBook{{BookID: "book", Name: tc.filename}}
			got := MatchBooksToSeriesRelations(parent.SubjectID, false, books, relations)
			if tc.want == 0 {
				if len(got) != 0 {
					t.Fatalf("unexpected match for %q: %+v", tc.filename, got)
				}
				return
			}
			if len(got) != 1 || got[0].BookID != "book" || got[0].SubjectID != tc.want || got[0].MatchedBy != tc.by {
				t.Fatalf("match for %q = %+v, want subject %d via %s", tc.filename, got, tc.want, tc.by)
			}
		})
	}
}

func TestRelatedVolumeMatchRejectsNumberedTypeFallback(t *testing.T) {
	relations := SeriesBookRelations{
		Parent: TankobonSubject{SubjectID: 100, Name: "Fixture Orbit 7", IsSeries: true},
		Related: []TankobonSubject{
			{SubjectID: 200, RelationType: relationTypeSideStory, Name: "Fixture Copper Signal"},
		},
	}
	books := []VolumeMatchBook{
		{BookID: "one", Name: "番外篇01.zip"},
		{BookID: "two", Name: "番外篇02.zip"},
		{BookID: "unicode", Name: "番外篇٠٣.zip"},
		{BookID: "bracketed", Name: "番外篇[٠٤].zip"},
		{BookID: "parent-and-noise", Name: "Fixture Orbit 7 番外篇 (台版) [2021] 300dpi.zip"},
	}
	got := MatchBooksToSeriesRelations(relations.Parent.SubjectID, false, books, relations)
	if len(got) != 1 || got[0].BookID != "parent-and-noise" || got[0].SubjectID != 200 {
		t.Fatalf("expected only the unnumbered extra to use type fallback, got %+v", got)
	}
}

func TestRelatedVolumeMatchDisambiguatesTypeFallbacks(t *testing.T) {
	relations := SeriesBookRelations{
		Parent: TankobonSubject{SubjectID: 100, Name: "Fixture Orbit", IsSeries: true},
		Related: []TankobonSubject{
			{SubjectID: 200, RelationType: relationTypeSideStory, Name: "Fixture Copper Signal"},
			{SubjectID: 300, RelationType: relationTypeAlbum, Name: "Fixture Saffron Plates"},
		},
	}
	for _, tc := range []struct {
		name, secondFile string
		wantCopies       bool
	}{
		{name: "distinct extras", secondFile: "特别篇.zip"},
		{name: "same filename", secondFile: "后日谈.zip", wantCopies: true},
		{name: "same normalized stem", secondFile: "後日談.CBZ", wantCopies: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			books := []VolumeMatchBook{
				{BookID: "first", Name: "后日谈.zip"},
				{BookID: "named", Name: "Fixture Copper Signal.zip"},
				{BookID: "second", Name: tc.secondFile},
				{BookID: "album", Name: "画集.zip"},
			}
			got := MatchBooksToSeriesRelations(relations.Parent.SubjectID, false, books, relations)
			wantIDs := []string{"named", "album"}
			if tc.wantCopies {
				wantIDs = []string{"first", "named", "second", "album"}
			}
			if len(got) != len(wantIDs) {
				t.Fatalf("matches = %+v, want books %v", got, wantIDs)
			}
			for i, id := range wantIDs {
				wantSubject := int64(200)
				if id == "album" {
					wantSubject = 300
				}
				if got[i].BookID != id || got[i].SubjectID != wantSubject {
					t.Fatalf("match = %+v, want book %s, subject %d", got[i], id, wantSubject)
				}
			}
		})
	}
}

func TestVolumeMatchUnbracketedTotalVolumeFix(t *testing.T) {
	tankobons := make([]TankobonSubject, 24)
	for i := 1; i <= 24; i++ {
		tankobons[i-1] = TankobonSubject{
			SubjectID: int64(7000 + i),
			Name:      "SLAM DUNK 完全版 (" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ")",
			NameCN:    "灌篮高手 完全版 (" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ")",
			Order:     i,
		}
	}
	books := []VolumeMatchBook{
		{BookID: "b01", Name: "灌篮高手 完全版 全24卷 01.cbz"},
		{BookID: "b02", Name: "灌篮高手 完全版 全24卷 02.cbz"},
		{BookID: "b18", Name: "灌篮高手 完全版 全24册 Vol.18.cbz"},
		{BookID: "b24", Name: "灌篮高手 完全版 全24卷 24.cbz"},
		{BookID: "ch", Name: "灌篮高手 完全版 全24卷 第01话.cbz"},
	}
	got := MatchBooksToSeriesRelationsWithContext(7000, false, "灌篮高手 完全版", "漫画库/灌篮高手 完全版", books, SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 7000, Name: "SLAM DUNK 完全版", NameCN: "灌篮高手 完全版", IsSeries: true},
		Tankobons: tankobons,
	})
	want := map[string]int64{"b01": 7001, "b02": 7002, "b18": 7018, "b24": 7024}
	if len(got) != len(want) {
		t.Fatalf("unbracketed 全24卷 matches = %+v, want %d matches", got, len(want))
	}
	for _, r := range got {
		if r.SubjectID != want[r.BookID] {
			t.Fatalf("book %s matched %d, want %d", r.BookID, r.SubjectID, want[r.BookID])
		}
	}
}

func TestMatchBooksToSeriesRelationsMixed1003AndConditional1010And2AGuardrail(t *testing.T) {
	// Verify relationTypeVersion (1010) is NEVER in automaticBookRelations or isSupplementRelation.
	if isSupplementRelation(relationTypeVersion) {
		t.Fatal("isSupplementRelation(1010) must strictly remain false")
	}
	for _, kind := range automaticBookRelations {
		if kind == relationTypeVersion {
			t.Fatal("automaticBookRelations must strictly exclude 1010")
		}
	}

	makeVols := func(base int64, prefix string, count, startOrder int, untitledFirst bool) []TankobonSubject {
		out := make([]TankobonSubject, count)
		for i := 1; i <= count; i++ {
			name := prefix + " (" + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ")"
			if untitledFirst && i == 1 {
				name = prefix + " 序章"
			}
			out[i-1] = TankobonSubject{
				SubjectID:    base + int64(i),
				RelationType: relationTypeTankobon,
				Name:         name,
				NameCN:       name,
				Order:        startOrder + i - 1,
				NSFWKnown:    true,
			}
		}
		return out
	}
	makeLocal := func(prefix string, count int) []VolumeMatchBook {
		out := make([]VolumeMatchBook, count)
		for i := 1; i <= count; i++ {
			out[i-1] = VolumeMatchBook{
				BookID: "bk-" + string(rune('0'+i/10)) + string(rune('0'+i%10)),
				Name:   prefix + " " + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ".cbz",
			}
		}
		return out
	}

	// 1. Same-parent 1003 mixing ordinary (1..31) + 完全版 (Order 32..55, untitled first) + 新装再编版 (Order 56..75).
	ord31 := makeVols(1000, "灌篮高手", 31, 1, true)
	kan24 := makeVols(2000, "灌篮高手 完全版", 24, 32, true)
	shin20 := makeVols(3000, "灌篮高手 新装再編版", 20, 56, false)
	mixed := append(append(append([]TankobonSubject{}, ord31...), kan24...), shin20...)
	mixedRel := SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 100, Name: "SLAM DUNK", NameCN: "灌篮高手", IsSeries: true},
		Tankobons: mixed,
	}

	// Ordinary incomplete shelf (1..6) strictly matches ordinary group (including untitled Order 1 via monotonic fallback!).
	gotOrd := MatchBooksToSeriesRelationsWithContext(100, false, "灌篮高手", "漫画库/灌篮高手", makeLocal("灌篮高手", 6), mixedRel)
	if len(gotOrd) != 6 || gotOrd[0].SubjectID != 1001 || gotOrd[5].SubjectID != 1006 {
		t.Fatalf("ordinary mixed-1003 match = %+v", gotOrd)
	}

	// Incomplete 完全版 shelf (1..6 of 24) matches 完全版 group (including untitled Order 32 normalized to Vol.1!) and is exempt from 2A!
	gotKan := MatchBooksToSeriesRelationsWithContext(100, false, "灌篮高手 完全版", "漫画库/灌篮高手 完全版", makeLocal("Vol", 6), mixedRel)
	if len(gotKan) != 6 || gotKan[0].SubjectID != 2001 || gotKan[5].SubjectID != 2006 {
		t.Fatalf("kanzenban mixed-1003 match = %+v", gotKan)
	}

	// 新装再编版 matches 新装再編版 group.
	gotShin := MatchBooksToSeriesRelationsWithContext(100, false, "灌篮高手 新装再编版", "漫画库/灌篮高手 新装再编版", makeLocal("Vol", 3), mixedRel)
	if len(gotShin) != 3 || gotShin[0].SubjectID != 3001 || gotShin[2].SubjectID != 3003 {
		t.Fatalf("shinsou_saihen mixed-1003 match = %+v", gotShin)
	}

	// 2. Conditional 1010 penetration: parent has ONLY ordinary 1003; Versions has 1010 完全版 series with SubTankobons.
	ver1010Rel := SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 100, Name: "SLAM DUNK", NameCN: "灌篮高手", IsSeries: true},
		Tankobons: ord31,
		Versions: []TankobonSubject{
			{
				SubjectID:    200,
				RelationType: relationTypeVersion,
				Name:         "SLAM DUNK 完全版",
				NameCN:       "灌篮高手 完全版",
				IsSeries:     true,
				SubTankobons: makeVols(2000, "灌篮高手 完全版", 24, 1, false),
			},
		},
	}
	// Ordinary series MUST NOT touch 1010.
	gotOrd1010 := MatchBooksToSeriesRelationsWithContext(100, false, "灌篮高手", "漫画库/灌篮高手", makeLocal("灌篮高手", 3), ver1010Rel)
	if len(gotOrd1010) != 3 || gotOrd1010[0].SubjectID != 1001 || gotOrd1010[0].MatchedBy != "volume_number" {
		t.Fatalf("ordinary series must stay on 1003: %+v", gotOrd1010)
	}
	// High-spec 完全版 penetrates 1010 (even when incomplete 1..6!).
	gotKan1010 := MatchBooksToSeriesRelationsWithContext(100, false, "灌篮高手 完全版", "漫画库/灌篮高手 完全版", makeLocal("0", 6), ver1010Rel)
	if len(gotKan1010) != 6 || gotKan1010[0].SubjectID != 2001 || gotKan1010[5].SubjectID != 2006 || gotKan1010[0].MatchedBy != "related_version" {
		t.Fatalf("kanzenban 1010 penetration = %+v", gotKan1010)
	}

	// 3. 2A Smart Tiered Guardrail: Bangumi has ONLY ordinary tankobons (NO high-spec edition anywhere).
	ord12 := SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 500, Name: "普通作品", NameCN: "普通作品", IsSeries: true},
		Tankobons: makeVols(5000, "普通作品", 12, 1, false),
	}
	ord10 := SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 600, Name: "十卷作品", NameCN: "十卷作品", IsSeries: true},
		Tankobons: makeVols(6000, "十卷作品", 10, 1, false),
	}
	ord31Only := SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 100, Name: "SLAM DUNK", NameCN: "灌篮高手", IsSeries: true},
		Tankobons: ord31,
	}

	// Pre-condition #1 exempt: ordinary incomplete shelf (1..6 out of 12) -> binds!
	if got := MatchBooksToSeriesRelationsWithContext(500, false, "普通作品", "漫画库/普通作品", makeLocal("普通作品", 6), ord12); len(got) != 6 {
		t.Fatalf("pre-condition #1 ordinary incomplete shelf blocked: %+v", got)
	}
	// Pre-condition #2 exempt: Form A parent itself IS 完全版 (incomplete 1..6 out of 24) -> binds!
	formARel := SeriesBookRelations{
		Parent:    TankobonSubject{SubjectID: 200, Name: "SLAM DUNK 完全版", NameCN: "灌篮高手 完全版", IsSeries: true},
		Tankobons: makeVols(2000, "灌篮高手 完全版", 24, 1, false),
	}
	if got := MatchBooksToSeriesRelationsWithContext(200, false, "灌篮高手 完全版", "漫画库/灌篮高手 完全版", makeLocal("Vol", 6), formARel); len(got) != 6 || got[0].SubjectID != 2001 {
		t.Fatalf("pre-condition #2 Form A incomplete shelf blocked: %+v", got)
	}
	// Pre-condition #3 exempt: 1:1 spec editions fall back cleanly to ordinary tankobons!
	for _, spec := range []string{"盒装版", "全彩版", "彩色版", "电子版", "复刻版", "特装版", "限定版"} {
		if got := MatchBooksToSeriesRelationsWithContext(500, false, "普通作品 "+spec, "漫画库/普通作品 "+spec, makeLocal("普通作品", 6), ord12); len(got) != 6 {
			t.Fatalf("pre-condition #3 1:1 spec %q was blocked: %+v", spec, got)
		}
	}

	// Trigger Condition 1: local omnibus range (01-02 / 2合1 / 3合1) -> conservatively skip ordinary!
	omniBooks := []VolumeMatchBook{
		{BookID: "o1", Name: "普通作品 爱藏版 Vol.01-02.cbz"},
		{BookID: "o2", Name: "普通作品 爱藏版 Vol.03-04.cbz"},
	}
	if got := MatchBooksToSeriesRelationsWithContext(500, false, "普通作品 爱藏版", "", omniBooks, ord12); len(got) != 0 {
		t.Fatalf("2A Condition 1 (01-02 range) failed to block: %+v", got)
	}
	if got := MatchBooksToSeriesRelationsWithContext(500, false, "普通作品 2合1", "", makeLocal("普通作品 2合1", 6), ord12); len(got) != 0 {
		t.Fatalf("2A Condition 1 (2合1) failed to block: %+v", got)
	}

	// Trigger Condition 2: completion marker (全9卷 / 1-9完) with maxLocalVol(9) < maxOrdVol(10) -> skip!
	if got := MatchBooksToSeriesRelationsWithContext(600, false, "十卷作品 爱藏版 [全9卷]", "", makeLocal("Vol", 9), ord10); len(got) != 0 {
		t.Fatalf("2A Condition 2 (全9卷 < 10) failed to block: %+v", got)
	}
	if got := MatchBooksToSeriesRelationsWithContext(600, false, "十卷作品 完全版 1-9完", "", makeLocal("Vol", 9), ord10); len(got) != 0 {
		t.Fatalf("2A Condition 2 (1-9完 < 10) failed to block: %+v", got)
	}

	// Trigger Condition 3: significant volume count mismatch (<= 80%) without completion marker:
	// 6-vol 爱藏版 vs 12-vol ordinary, 8-vol 完全版 vs 10-vol ordinary, 20-vol 新装再编版 vs 31-vol ordinary -> skip!
	if got := MatchBooksToSeriesRelationsWithContext(500, false, "普通作品 爱藏版", "", makeLocal("Vol", 6), ord12); len(got) != 0 {
		t.Fatalf("2A Condition 3 (6 vs 12 爱藏版) failed to block: %+v", got)
	}
	if got := MatchBooksToSeriesRelationsWithContext(600, false, "十卷作品 完全版", "", makeLocal("Vol", 8), ord10); len(got) != 0 {
		t.Fatalf("2A Condition 3 (8 vs 10 完全版) failed to block: %+v", got)
	}
	if got := MatchBooksToSeriesRelationsWithContext(100, false, "灌篮高手 新装再编版", "", makeLocal("Vol", 20), ord31Only); len(got) != 0 {
		t.Fatalf("2A Condition 3 (20 vs 31 新装再编版) failed to block: %+v", got)
	}

	// 1:1 re-edition PASS: 12-vol 新装版 [1-12完] vs 12-vol ordinary -> allowed to reuse ordinary 1..12!
	if got := MatchBooksToSeriesRelationsWithContext(500, false, "普通作品 新装版 [1-12完]", "", makeLocal("普通作品 新装版 [1-12完]", 12), ord12); len(got) != 12 {
		t.Fatalf("12-vol 1:1 新装版 should reuse ordinary 12 vols, got %d matches", len(got))
	}
}
