package bangumi

import (
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestScorerPrefersMatchingHighSpecEditionSeriesOverMainEntry(t *testing.T) {
	t.Parallel()

	mainEntry := SubjectCandidate{
		ID:       4923,
		Platform: PlatformComic,
		IsSeries: true,
		Name:     "鋼の錬金術師",
		NameCN:   "钢之炼金术师",
		Rank:     5, // Very high popularity
		Authors:  []database.Author{{Name: "荒川弘", Role: "writer"}},
	}
	kanzenban := SubjectCandidate{
		ID:       212345,
		Platform: PlatformComic,
		IsSeries: true,
		Name:     "鋼の錬金術師 完全版",
		NameCN:   "钢之炼金术师 完全版",
		Rank:     3500,
		Authors:  []database.Author{{Name: "荒川弘", Role: "writer"}},
	}
	bunkoban := SubjectCandidate{
		ID:       212346,
		Platform: PlatformComic,
		IsSeries: true,
		Name:     "鋼の錬金術師 文庫版",
		NameCN:   "钢之炼金术师 文库版",
		Rank:     4000,
		Authors:  []database.Author{{Name: "荒川弘", Role: "writer"}},
	}

	// All ways a user names a high-spec edition must rank Kanzenban #1 over the higher-ranked main entry.
	for _, tc := range []struct {
		name    string
		raw     string
		relPath string
	}{
		{"outside space", "钢之炼金术师 完全版", ""},
		{"outside with author", "[荒川弘] 钢之炼金术师 完全版 [玉皇朝][18完]", ""},
		{"bracketed edition", "[荒川弘] 钢之炼金术师 [完全版]", ""},
		{"generic subfolder", "完全版", "漫画库/钢之炼金术师/完全版"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := ParseSeriesWithPath(tc.raw, tc.relPath)
			cands := []SubjectCandidate{mainEntry, kanzenban, bunkoban}
			for i := range cands {
				s, b := ScoreCandidateDetailed(q, cands[i], false)
				cands[i].Confidence = s
				cands[i].Breakdown = &b
			}
			sortSubjectCandidates(cands, q.Candidates[0], false)
			if cands[0].ID != kanzenban.ID {
				t.Fatalf("ranked %d (conf=%.3f ed=%.3f) before kanzenban %d (conf=%.3f ed=%.3f)",
					cands[0].ID, cands[0].Confidence, cands[0].Breakdown.EditionDelta,
					kanzenban.ID, cands[1].Confidence, cands[1].Breakdown.EditionDelta)
			}
			if cands[0].Breakdown.EditionDelta <= 0 {
				t.Fatalf("expected positive EditionDelta for matching kanzenban, got %+v", cands[0].Breakdown)
			}
			if cands[2].ID != bunkoban.ID {
				t.Fatalf("expected conflicting bunkoban to rank last, got order [%d, %d, %d]", cands[0].ID, cands[1].ID, cands[2].ID)
			}
		})
	}

	// When Bangumi has NO independent Kanzenban entry (Form B/C), main entry must still auto-match!
	qKanzen := ParseSeriesName("钢之炼金术师 完全版")
	mainConf, mainBreakdown := ScoreCandidateDetailed(qKanzen, mainEntry, false)
	if mainConf < AutoMatchMinConfidence {
		t.Fatalf("main entry fallback scored %.3f < %.2f (%+v)", mainConf, AutoMatchMinConfidence, mainBreakdown)
	}

	// When local folder has NO edition hint, main entry must still beat Kanzenban!
	qPlain := ParseSeriesName("[荒川弘] 钢之炼金术师")
	cands := []SubjectCandidate{kanzenban, mainEntry}
	for i := range cands {
		s, b := ScoreCandidateDetailed(qPlain, cands[i], false)
		cands[i].Confidence = s
		cands[i].Breakdown = &b
	}
	sortSubjectCandidates(cands, qPlain.Candidates[0], false)
	if cands[0].ID != mainEntry.ID {
		t.Fatalf("plain query ranked kanzenban %d ahead of main %d", cands[0].ID, mainEntry.ID)
	}
}

func TestScorerEditionFamilyNormalizationCrossScript(t *testing.T) {
	t.Parallel()

	cases := []struct {
		local string
		bgmJP string
		bgmCN string
		other string
	}{
		{"灌篮高手 新装再编版", "SLAM DUNK 新装再編版", "灌篮高手 新装再编版", "灌篮高手 新装版"},
		{"龙珠 爱藏版", "ドラゴンボール 愛蔵版", "龙珠 爱藏版", "龙珠 文库版"},
		{"剑风传奇 豪华版", "Berserk Deluxe Edition", "剑风传奇", "剑风传奇 文库版"},
		{"某漫画 宽开本", "某漫画 ワイド版", "", "某漫画 文库版"},
		{"某漫画 2合1", "某漫画 Omnibus", "", "某漫画 文库版"},
	}

	for _, tc := range cases {
		q := ParseSeriesName(tc.local)
		matchCand := SubjectCandidate{ID: 1, Platform: PlatformComic, IsSeries: true, Name: tc.bgmJP, NameCN: tc.bgmCN}
		otherCand := SubjectCandidate{ID: 2, Platform: PlatformComic, IsSeries: true, Name: tc.other, NameCN: tc.other}
		_, mb := ScoreCandidateDetailed(q, matchCand, false)
		_, ob := ScoreCandidateDetailed(q, otherCand, false)
		if mb.EditionDelta <= 0 {
			t.Errorf("%q vs %q/%q: expected positive EditionDelta, got %+v", tc.local, tc.bgmJP, tc.bgmCN, mb)
		}
		if ob.EditionDelta >= 0 {
			t.Errorf("%q vs %q: expected negative EditionDelta for conflicting edition, got %+v", tc.local, tc.other, ob)
		}
	}
}
