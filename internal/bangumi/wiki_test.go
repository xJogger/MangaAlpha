package bangumi

import (
	"slices"
	"testing"
)

func TestSplitSafeAliasesPreservesFractions(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "ranma half fraction preserved alongside slash and dunhao",
			in:   "乱马1/2 / らんま1/2、七笑拳；Ranma 1/2",
			want: []string{"乱马1/2", "らんま1/2", "七笑拳", "Ranma 1/2"},
		},
		{
			name: "half prince fullwidth fraction preserved",
			in:   "1/2王子／1／2王子 / 二分之一王子",
			want: []string{"1/2王子", "1／2王子", "二分之一王子"},
		},
		{
			name: "comma inside English title not split",
			in:   "Hello, World / 你好世界",
			want: []string{"Hello, World", "你好世界"},
		},
		{
			name: "fraction three quarters",
			in:   "3/4的奇迹;四分之三",
			want: []string{"3/4的奇迹", "四分之三"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SplitSafeAliases(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("SplitSafeAliases(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseRawInfoboxTraditionalKeysAndGluedAliases(t *testing.T) {
	raw := `{{Infobox animanga/Manga
|中文名= 乱马1/2
|別名= {
[港譯|亂馬1/2 / 七笑拳]
[台譯|亂馬 1／2、格鬥戀愛喜劇]
}
|譯名= 乱马二分之一 ; らんま1/2
|冊數= 38卷(完)
|話數= 407话
|作畫= 高桥留美子
}}`
	info := ParseRawInfobox(raw)
	if info.TitleCN != "乱马1/2" {
		t.Fatalf("TitleCN = %q, want 乱马1/2", info.TitleCN)
	}
	if info.TotalVolumes == nil || *info.TotalVolumes != 38 {
		t.Fatalf("TotalVolumes = %v, want 38", info.TotalVolumes)
	}
	if info.TotalEpisodes == nil || *info.TotalEpisodes != 407 {
		t.Fatalf("TotalEpisodes = %v, want 407", info.TotalEpisodes)
	}
	if info.Status != "ENDED" {
		t.Fatalf("Status = %q, want ENDED", info.Status)
	}
	var titles []string
	for _, a := range info.Aliases {
		titles = append(titles, a.Title)
	}
	for _, want := range []string{"亂馬1/2", "七笑拳", "亂馬 1／2", "格鬥戀愛喜劇", "乱马二分之一", "らんま1/2"} {
		if !slices.Contains(titles, want) {
			t.Fatalf("expected alias %q in %#v", want, titles)
		}
	}
	for _, bad := range []string{"亂馬1", "2", "1"} {
		if slices.Contains(titles, bad) {
			t.Fatalf("fraction was erroneously split into %q in %#v", bad, titles)
		}
	}
}

func TestWikiAliasFractionProtectionAndTraditionalKeys(t *testing.T) {
	// Fullwidth digits + unspaced Latin slash/semicolon titles in infobox blocks must remain intact.
	raw := `{{Infobox animanga/Manga
|中文名= 命运零
|別名= {
[Fate/Zero]
[Steins;Gate]
[港譯|乱马１／２ / 七笑拳]
}
|譯名= Fate/Zero / 命运之夜前传 ; らんま１/２
}}`
	info := ParseRawInfobox(raw)
	var titles []string
	for _, a := range info.Aliases {
		titles = append(titles, a.Title)
	}
	for _, want := range []string{"Fate/Zero", "Steins;Gate", "乱马１／２", "七笑拳", "命运之夜前传", "らんま１/２"} {
		if !slices.Contains(titles, want) {
			t.Fatalf("expected alias %q preserved in %#v", want, titles)
		}
	}
	for _, bad := range []string{"Fate", "Zero", "Steins", "Gate", "乱马１", "２"} {
		if slices.Contains(titles, bad) {
			t.Fatalf("alias was erroneously fractured into %q in %#v", bad, titles)
		}
	}
}
