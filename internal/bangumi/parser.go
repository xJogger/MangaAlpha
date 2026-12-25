package bangumi

// INVARIANT(§5.10)

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ParsedQuery struct {
	Raw             string   `json:"raw"`
	Candidates      []string `json:"candidates"`
	Authors         []string `json:"authors"`
	SoftAuthors     []string `json:"softAuthors,omitempty"`
	Publisher       string   `json:"publisher"`
	EditionHints    []string `json:"editionHints"`
	SubfolderSuffix string   `json:"subfolderSuffix,omitempty"`
	IsNovelHint     bool     `json:"isNovelHint,omitempty"`
	compoundTitles  []compoundTitle
}

type compoundTitle struct {
	whole string
	parts []string
}

var (
	squareBracketRe                = regexp.MustCompile(`\[([^\[\]]+)\]|【([^【】]+)】`)
	parenGroupRe                   = regexp.MustCompile(`\(([^()]+)\)|（([^（）]+)）`)
	trailingParenRe                = regexp.MustCompile(`\s*(?:\([^()]*\)|（[^（）]*）)\s*$`)
	leadingDateRe                  = regexp.MustCompile(`^\s*\d{4}[.\-/年]\d{1,2}(?:[.\-/月]\d{1,2}日?)?[.\-_\s]*`)
	leadingOKRe                    = regexp.MustCompile(`(?i)^\s*ok\s*[-_]+\s*`)
	leadingTagBeforeBr             = regexp.MustCompile(`(?i)^\s*([a-z]|0\d{1,3})\s*([\[【].*)$`)
	structuredCatalogLeadingRe     = regexp.MustCompile(`^([A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)?)(?:[ \t\-_])?([\[【].*)$`)
	structuredCatalogStrongCodeRe  = regexp.MustCompile(`^(?:[A-Za-z]{1,6}[-_]?0\d{1,5}|[A-Za-z]{1,6}[-_]?\d{3,6})$`)
	structuredCatalogDigitsOnlyRe  = regexp.MustCompile(`^\d{3,6}$`)
	structuredCatalogZeroTagRe     = regexp.MustCompile(`^0\d{1,3}$`)
	structuredCatalogSingleAlphaRe = regexp.MustCompile(`^[A-Za-z]$`)
	structuredCatalogYearRe        = regexp.MustCompile(`^(?:19|20)\d{2}$`)
	structuredCatalogTypicalCodeRe = regexp.MustCompile(`^(?:[A-Za-z]{1,6}0\d{1,5}|[A-Z]{1,4}\d{3,6}|\d{3,6}|0\d{1,3})$`)
	adjacentParenAuthorRe          = regexp.MustCompile(`^\s*[\(（]([^()（）]{2,12})[\)）]`)
	adjacentParenNonAuthorRe       = regexp.MustCompile(`(?i)^(?:第[0-9一二三四五六七八九十]+(?:部|季|期|篇|章|回|卷|册|冊|话|話|集|版)|(?:外传|外傳|番外|番外篇|前传|前傳|后传|後傳|续篇|續篇|续集|續集|前篇|中篇|后篇|後篇|上篇|下篇|本篇|正篇|特别篇|特別篇|完结篇|完結篇|总集篇|總集篇|短篇|短篇集|特典|小册子|小冊子|序章|终章|終章|初版|二版|再版|新版|旧版|舊版|修正版|重制版|重製版|轻?小说|輕?小說|漫画版?|漫畫版?|同人志?|同人誌?|原创|原創|original|various|anthology|よろず|オリジナル|part\s*[0-9ivx]+|season\s*\d+|vol\.?\s*\d+.*|ch\.?\s*\d+.*|c\s*\d{2,3}|comiket.*|comic\s*1.*|comitia.*|例大祭.*|红楼梦.*|紅樓夢.*))$`)
	adjacentVolTagRe               = regexp.MustCompile(`(?i)^(?:(?:vol|chap|ch)\.?[\s_\-]*\d+.*|v\d+.*|\d+\s*[-~～]\s*\d+.*|全\s*\d+\s*[卷册冊话話集巻]?|全[一1][卷册冊]|第?\s*\d+\s*[卷册冊话話集巻].*|\d+\s*[卷册冊]?(?:完|未|全|未完))$`)
	leadingSortLetterPrefixRe      = regexp.MustCompile(`^\s*[A-Za-z]_(.+)$`)
	bareVolLabelNoiseRe            = regexp.MustCompile(`(?i)^(?:vol(?:ume)?|ch(?:ap(?:ter)?)?|ep(?:isode)?)\.?$`)
	pureVolSubfolderRe             = regexp.MustCompile(`(?i)^(?:vol(?:ume)?\.?[\s_\-]*0*\d{1,3}(?:\s*[-~～]\s*0*\d{1,3})?|v\.?[\s_\-]*0*\d{1,3}(?:\s*[-~～]\s*0*\d{1,3})?|第?\s*0*\d{1,3}(?:\s*[-~～]\s*0*\d{1,3})?\s*[卷册冊集巻]|(?:ch|chap|chapter)\.?[\s_\-]*0*\d{1,4}(?:\s*[-~～]\s*0*\d{1,4})?|第?\s*0*\d{1,4}(?:\s*[-~～]\s*0*\d{1,4})?\s*[话話回])$`)
	genericCollectionSuffixRe      = regexp.MustCompile(`^(?:恶搞|同人|个人|精选|短篇|搞笑|杂项|资料|衍生|周边)?(?:系列|合集|全集|总集|作品集|同人志|个人志|短篇集|画集|插画集|精选集)$`)
	// Strip index prefixes like "005. 孤独摇滚", "12_海贼王", "01.Title" while preserving decimal titles like "2.5次元男友"
	leadingZeroNumRe            = regexp.MustCompile(`^\s*0\d{1,3}\s*[._\-、]\s*`)
	leadingSpacedNumRe          = regexp.MustCompile(`^\s*\d{1,4}(?:\s*[._\-、]\s+|\s*[、_]\s*)`)
	trailingVolRe               = regexp.MustCompile(`(?i)(?:[\s_\-]*(?:第?\s*\d+(?:\s*[-~～]\s*\d+)?\s*[卷册冊话話集部篇期巻](?:全|完|未完)?|(?:vol|chap|ch|episode|ep)\.?\s*\d+(?:\s*[-~～]\s*\d+)?|v\d+(?:\s*[-~～]\s*v?\d+)?|全\s*\d+\s*[卷册冊话話集巻]?|全[一1][卷册冊]|\d+(?:\s*\+\s*\d+\s*[完未全]?)+|\d+\s*[-~～]\s*\d+\s*(?:完|未|全|未完|卷全|册全)?|\d+\s*(?:完|未|全|未完|卷全|册全)(?:\s*\+\s*\d+\s*[完未全]?)*|上下[卷册冊]?|上中下)|[\s_\-]+(?:完结|已完结|连载中|未完))\s*$`)
	revisionAfterBracketRe      = regexp.MustCompile(`(?i)([\]】])[\s_-]*rev\d*\s*$`)
	bareNumericTitleRe          = regexp.MustCompile(`^[0-9]{1,4}$`)
	descendingHyphenCodeTitleRe = regexp.MustCompile(`^0\d{1,3}-\d{1,3}$`)
	numericPunctuationRe        = regexp.MustCompile(`(?:^\d+[/／]\d+$|[:：]\d+$)`)
	editionRe                   = regexp.MustCompile(`(?i)(数码全彩版?|全彩汉化版|全彩版?|彩色版|彩版|双页版|雙頁版|超清重扫版|超清重掃版|重修版|重扫版|重掃版|精校版|重排版|完全收录版|完全收錄版|复刻爱藏版|复刻爱蔵版|復刻愛藏版|復刻愛蔵版|复刻版|復刻版|完全版|爱藏版|爱蔵版|愛藏版|愛蔵版|新装再编版|新装再編版|新裝再編版|新装版|新裝版|盒装版|盒裝版|文库版|文庫版|豪华版|豪華版|珍藏版|典藏版|究极版|究極版|终极版|終極版|宽开本|寬開本|ワイド版|合订本|合訂本|合订版|合訂版|[2-9]\s*合\s*[1一]|\b[2-9]\s*-?\s*in\s*-?\s*1\b|\bdeluxe(?:\s+edition)?\b|\bomnibus\b|\bwideban\b|\bkanzenban\b|\baizoban\b|\bbunkoban\b|特装版|特裝版|限定版|纪念版|大全集|杰作集|总集篇|画业\d+周年|单行本|合集|短篇集|外传|漫画版|コミカライズ|[@＠]\s*comic)`)
	novelHintRe                 = regexp.MustCompile(`(?:\[\s*轻?小说\s*\]|【\s*轻?小说\s*】)`)
	noiseWordRe                 = regexp.MustCompile(`(?i)^(?:一般コミック|成年コミック|少年コミック|青年コミック|少女コミック|女性コミック|ボーイズラブ|漫画|コミック|comic|comics|manga|汉化|中文|中译|中国翻译|中国翻訳|中国语|日本语|日语|日文|英语|英文|韩国语|韩语|韩文|繁体|繁中|简体|简中|港版|台版|日版|韩版|美版|英文版|境外版|电子版|数码版|高清|扫图|自扫|自购|无水印|有水印|双页|单页|无修正|修正版|去码|去马|步兵|骑兵|digital|dl\s*版|chinese|english|japanese|korean|translated|decensored|uncensored|censored|epub|kepub|mobi|azw3|pdf|zip|cbz|cbr|cb7|cbt|rar|7z|tar|raw|raws|scan|scans|chn|jpn|eng|enu|esp|kor|cht|chs|cs|连载中?|未完|完结?|已完结|全\d+[卷册话巻]?|\d+[-~～]\d+.*|\d+卷?(?:完|未|全)?|(?:vol|chap|ch)\.?[\s_\-]*\d+.*|v\d+.*|\d{4}(?:[.\-/年]\d{1,2})?年?|\d{3,4}[px]|\d+x\d+)$`)
	scanlatorSuffixRe           = regexp.MustCompile(`(?i)(?:汉化组|汉化社|翻译组|制作组|扫图组|数码组|个人汉化|联合汉化|自扫|自购|手打|出品|压制|收集|整理|补档)$`)
	releaseTagRe                = regexp.MustCompile(`(?i)(?:^(?:jpe?g|png|webp|avif|\d{3,5}\s*px)$|(?:汉化|翻译|扫图|压制|上传|发布)(?:组|版)?$|^(?:扫图|压制|上传|发布)[:：])`)
	releaseCreditNoiseRe        = regexp.MustCompile(`(?i)(?:(?:双页|单页|重排|汉化|自购|自扫|扫图|精校|修图|嵌字|去码|去马|无修|修正|符号居中).*(?:[&+]|\bby\s+|\d+k版?)|(?:双页|单页)\d*k版?|\d+k重排版|其它扫者|其他扫者|扫者)`)
	twoDigitDateBracketRe       = regexp.MustCompile(`^\d{2}[.\-/](?:0[1-9]|1[0-2])(?:[.\-/](?:0[1-9]|[12]\d|3[01]))?$`)
	coAuthorSplitRe             = regexp.MustCompile(`\s*[×✕xX]\s*`)
	coAuthorExplicitRe          = regexp.MustCompile(`\s*[×✕]\s*|\s+[xX]\s+`)
	numberedSubfolder           = regexp.MustCompile(`(?i)^\s*(?:\d{1,2}\s*[._\- ]+\s*)?(第一部|第二部|第三部|第四部|第\d+部|前篇|后篇|本篇|正篇|外传|番外|番外篇|特别篇|短篇|短篇集|新版|旧版|新系列|r系列|sp|ova|oad|oped|特典|单行本|非单行本|连载|连载汉化|台版|港版|日版|完全版|爱藏版|爱蔵版|复刻爱藏版|复刻版|新装再编版|新装版|文库版|豪华版|典藏版|珍藏版|究极版|终极版|宽开本|ワイド版|合订本|合订版|2合1|3合1|omnibus|deluxe|盒装版|特装版|限定版|全彩版|彩色版|彩版|合集|公式书|设定集|画集)\s*$`)
	r18BoundaryRe               = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(r-?18|18\+|18禁|18rin)(?:$|[^a-z0-9])`)

	knownPublishers = []string{
		"东立", "尖端", "青文", "玉皇朝", "天下", "文化传信", "长鸿", "台湾角川", "角川",
		"集英社", "讲谈社", "小学馆", "白泉社", "芳文社", "新潮社", "秋田书店",
		"少年画报社", "一迅社", "双叶社", "竹书房", "德间书店", "祥传社", "史克威尔艾尼克斯",
		"square enix", "kadokawa", "shueisha", "kodansha", "shogakukan", "hakusensha",
		"脸谱", "时报", "东贩", "台湾东贩", "威向", "四季", "青空文化", "中信", "人民文学",
		"新星", "磨铁", "天闻角川", "次元书馆", "后浪", "漫编室", "bilibili", "哔哩哔哩",
		"未来数位",
	}

	unambiguousScanlators = map[string]bool{
		"绛英": true, "瓜瓜": true, "小良": true, "铜板": true, "zero": true,
		"zero有水印": true, "zero无水印": true, "bili": true, "b漫": true,
		"哔哩哔哩漫画": true, "腾讯动漫": true, "动漫之家": true, "dmzj": true,
		"c.c": true, "c.c.": true, "cc": true, "hmm": true, "kox": true,
		"vol": true, "vol.moe": true, "kox.moe": true, "azusa": true, "梓喵": true,
		"漫画补档": true, "补档": true, "堕落的猴子": true, "猴子": true, "团子": true,
		"脸肿": true, "无邪气": true, "红莲": true, "离境": true, "网源": true,
	}

	// Scanlator credits that happen to collide with an actual manga title (e.g. 恶之华).
	// Treated as noise when outside != "" or at bracket index >= 2, and deprioritized when at index 0.
	ambiguousScanlators = map[string]bool{
		"恶之华": true,
	}

	genericSubfolderExact = map[string]string{
		"台版": "台版", "港版": "港版", "日版": "日版", "韩版": "韩版", "美版": "美版", "英文版": "英文版",
		"东立": "东立版", "东立版": "东立版", "尖端": "尖端版", "尖端版": "尖端版",
		"青文": "青文版", "青文版": "青文版", "玉皇朝": "玉皇朝版", "文化传信": "文传版",
		"单行本": "单行本", "非单行本": "非单行本", "连载": "连载", "连载话": "连载", "连载版": "连载版",
		"连载汉化": "连载汉化", "杂志连载": "杂志连载", "电子版": "电子版", "扫图版": "扫图版",
		"全彩": "全彩版", "全彩版": "全彩版", "彩色版": "彩色版", "彩版": "彩版",
		"完全版": "完全版", "爱藏版": "爱藏版", "爱蔵版": "爱藏版", "复刻爱藏版": "爱藏版", "复刻版": "复刻版",
		"豪华版": "豪华版", "deluxe": "豪华版", "deluxe版": "豪华版", "典藏版": "典藏版", "珍藏版": "珍藏版",
		"新装版": "新装版", "新装再编版": "新装再编版", "文库版": "文库版",
		"究极版": "究极版", "终极版": "终极版", "宽开本": "宽开本", "ワイド版": "宽开本",
		"合订本": "合订本", "合订版": "合订本", "2合1": "合订本", "3合1": "合订本", "omnibus": "合订本",
		"盒装版": "盒装版", "特装版": "特装版", "限定版": "限定版", "合集": "合集",
		"特别篇": "特别篇", "番外": "番外", "番外篇": "番外篇", "外传": "外传", "特典": "特典",
		"小册子": "特典", "短篇": "短篇", "短篇集": "短篇集", "公式书": "公式书", "设定集": "设定集", "画集": "画集",
		"oped": "OPED", "sp": "SP", "ova": "OVA", "oad": "OAD",
		"epub": "EPUB", "epub提取": "EPUB提取", "mobi": "MOBI", "pdf": "PDF",
		"zip": "ZIP", "cbz": "CBZ", "cbr": "CBR", "rar": "RAR",
		"chn": "中文", "cht": "繁中", "chs": "简中", "cs": "中文",
		"jpn": "日版", "eng": "英文版", "enu": "英文版", "esp": "西语版", "kor": "韩版",
		"上": "上", "下": "下", "前篇": "前篇", "后篇": "后篇",
	}

	genericBucketParents = map[string]bool{
		"漫画": true, "日本漫画": true, "港台漫画": true, "欧美漫画": true, "韩国漫画": true, "国产漫画": true,
		"日漫": true, "港漫": true, "韩漫": true, "国漫": true, "美漫": true,
		"完结": true, "已完结": true, "连载": true, "连载中": true, "未完": true,
		"短篇": true, "合集": true, "补档": true, "漫画补档": true, "new": true, "comics": true, "manga": true,
	}

	adultPathKeywords = []string{
		"未来数位", "无修正", "成人漫画", "成人向", "成年コミック", "成年向", "エロ漫画", "h漫", "禁漫", "本子合集",
	}
)

// ParseSeriesName extracts ranked title search candidates, author hints, and publisher
// from messy real-world manga folder/archive names.
func ParseSeriesName(rawName string) ParsedQuery {
	return ParseSeriesWithPath(rawName, "")
}

// ParseSeriesWithPath parses rawName and falls back to the parent series folder in relativePath
// when rawName is a generic edition/extra subfolder (such as "台版", "特别篇", "单行本", "[CHN]").
func ParseSeriesWithPath(rawName, relativePath string) ParsedQuery {
	rawName = strings.TrimSpace(rawName)
	if rawName == "" {
		return ParsedQuery{}
	}
	isNovel := hasNovelHint(rawName, relativePath)
	if parentName, suffix := detectGenericSubfolder(rawName, relativePath); parentName != "" {
		parentParsed := parseCoreName(parentName)
		if len(parentParsed.Candidates) > 0 {
			parentParsed.Raw = rawName
			parentParsed.SubfolderSuffix = suffix
			parentParsed.IsNovelHint = isNovel
			for _, src := range []string{ToSimplified(rawName), ToSimplified(suffix)} {
				for _, ed := range editionRe.FindAllString(src, -1) {
					parentParsed.EditionHints = appendUniqueText(parentParsed.EditionHints, ed)
				}
			}
			return parentParsed
		}
	}
	out := parseCoreName(rawName)
	out.IsNovelHint = isNovel
	return out
}

func hasNovelHint(rawName, relativePath string) bool {
	if novelHintRe.MatchString(ToSimplified(rawName)) {
		return true
	}
	parts := strings.FieldsFunc(ToSimplified(relativePath), func(r rune) bool { return r == '/' || r == '\\' })
	for _, parent := range parts[:max(0, len(parts)-1)] {
		parent = strings.TrimSpace(parent)
		if parent == "小说" || strings.HasSuffix(parent, "轻小说") || novelHintRe.MatchString(parent) {
			return true
		}
	}
	return false
}

func parseCoreName(rawName string) ParsedQuery {
	stripped := StripArchiveExt(rawName)
	if stripped == "" {
		stripped = rawName
	}
	simp := preprocessSurface(ToSimplified(stripped))
	simp = stripUnclosedTail(simp)
	simp = revisionAfterBracketRe.ReplaceAllString(simp, "$1")
	var (
		preservedCatalogPrefix string
		strippedCatalogPrefix  bool
	)
	if nextSimp, preserved, ok := stripStructuredCatalogPrefix(simp); ok {
		simp = nextSimp
		preservedCatalogPrefix = preserved
		strippedCatalogPrefix = true
	}

	var (
		brackets     []string
		bracketSpans [][]int
		authors      []string
		publisher    string
		editionHints []string
	)

	for _, m := range squareBracketRe.FindAllStringSubmatchIndex(simp, -1) {
		start, end := m[2], m[3]
		if start < 0 {
			start, end = m[4], m[5]
		}
		token := strings.TrimSpace(simp[start:end])
		if token != "" {
			brackets = append(brackets, token)
			bracketSpans = append(bracketSpans, m)
		}
	}
	for _, m := range parenGroupRe.FindAllStringSubmatch(simp, -1) {
		token := strings.TrimSpace(m[1])
		if token == "" {
			token = strings.TrimSpace(m[2])
		}
		if token == "" {
			continue
		}
		if pub := matchPublisher(token); pub != "" && publisher == "" {
			publisher = pub
		}
		for _, ed := range editionRe.FindAllString(token, -1) {
			editionHints = appendUniqueText(editionHints, ed)
		}
	}

	outsideWithParens := squareBracketRe.ReplaceAllString(simp, " ")
	outsideStripped := parenGroupRe.ReplaceAllString(outsideWithParens, " ")
	outside := cleanTitleSurface(outsideStripped)
	for _, ed := range editionRe.FindAllString(outside, -1) {
		editionHints = appendUniqueText(editionHints, ed)
	}

	var (
		cleanBrackets     []string
		cleanBracketSpans [][]int
		coAuthorAtZero    string
		ambiguousAtZero   string
	)
	// A trailing run of three unknown labels is probably release credits.
	// Bracket-only layouts reserve their first two groups for title and author.
	releaseTail, end, unknownTail := len(brackets), len(simp), 0
	firstPossibleCredit := 0
	if outside == "" {
		firstPossibleCredit = 2
	}
	for i := len(brackets) - 1; i >= firstPossibleCredit; i-- {
		token := brackets[i]
		if strings.TrimSpace(simp[bracketSpans[i][1]:end]) != "" ||
			matchPublisher(token) != "" || editionRe.MatchString(token) || isCoAuthorBracket(token) {
			break
		}
		end = bracketSpans[i][0]
		if !isNoiseBracket(token) {
			unknownTail++
		}
		if unknownTail >= 3 {
			releaseTail = i
		}
	}
	seenPublisherAfterPair := false
	for idx, token := range brackets {
		if pub := matchPublisher(token); pub != "" {
			if publisher == "" {
				publisher = pub
			}
			for _, ed := range editionRe.FindAllString(token, -1) {
				editionHints = appendUniqueText(editionHints, ed)
			}
			if outside == "" && len(cleanBrackets) >= 2 {
				seenPublisherAfterPair = true
			}
			continue
		}
		for _, ed := range editionRe.FindAllString(token, -1) {
			editionHints = appendUniqueText(editionHints, ed)
		}
		if seenPublisherAfterPair {
			continue
		}
		numericTitle := outside == "" && idx == 0 && (bareNumericTitleRe.MatchString(token) || isDescendingHyphenCodeTitle(token))
		if !numericTitle && isNoiseBracket(token) {
			continue
		}
		lowerTok := strings.ToLower(strings.TrimSpace(token))
		if lowerTok == "小说" || lowerTok == "轻小说" {
			continue
		}
		if ambiguousScanlators[lowerTok] {
			if outside != "" || idx >= 2 || len(cleanBrackets) >= 2 {
				continue
			}
			if len(cleanBrackets) == 0 {
				ambiguousAtZero = token
				continue
			}
		}
		if idx >= releaseTail {
			continue
		}
		if isCoAuthorBracket(token) {
			if outside == "" && idx == 0 {
				coAuthorAtZero = token
			}
			for _, a := range splitAuthorsToken(token) {
				authors = appendUniqueText(authors, a)
			}
			continue
		}
		if outside == "" {
			cleanBrackets = append(cleanBrackets, token)
			cleanBracketSpans = append(cleanBracketSpans, bracketSpans[idx])
		} else {
			for _, a := range splitAuthorsToken(token) {
				authors = appendUniqueText(authors, a)
			}
		}
	}

	var titleTokens []string
	if outside == "" {
		// Position-constrained adjacent parenthesized author extraction:
		// fires only when outside == "" && len(cleanBrackets) == 1, anchored strictly
		// after the closing offset of the sole title bracket (never scanning global parenGroupRe).
		var adjacentParenAuthors []string
		if len(cleanBrackets) == 1 && len(cleanBracketSpans) == 1 {
			adjacentParenAuthors = extractAdjacentParenAuthors(
				simp,
				cleanBracketSpans[0][1],
				strippedCatalogPrefix && preservedCatalogPrefix != "",
			)
			for _, a := range adjacentParenAuthors {
				authors = appendUniqueText(authors, a)
			}
		}
		// Support both [Title][Author] and [Author][Title] (and up to 3 leading clean brackets).
		for i, tok := range cleanBrackets {
			if i < 3 {
				titleTokens = append(titleTokens, tok)
			}
			// When an explicit adjacent (Author) follows the sole title bracket,
			// cleanBrackets[0] is unambiguously the title rather than an author.
			if len(adjacentParenAuthors) > 0 {
				continue
			}
			// Cross titles that failed the co-author check are title hints only.
			if strings.ContainsAny(tok, "×✕") {
				continue
			}
			for _, a := range splitAuthorsToken(tok) {
				authors = appendUniqueText(authors, a)
			}
		}
		if coAuthorAtZero != "" {
			// The first bracket may be a title that looks like two co-authors.
			titleTokens = append(titleTokens, coAuthorAtZero)
		}
		if ambiguousAtZero != "" {
			// Put real title bracket(s) ahead of ambiguous scanlator name, but keep it as fallback
			// so genuine manga "[押见修造][恶之华]" or "[恶之华]" still matches!
			titleTokens = append(titleTokens, ambiguousAtZero)
		}
	}

	isUnbracketed := !strings.ContainsAny(simp, "[]【】")
	var candidates []string
	var softAuthors []string
	var compoundTitles []compoundTitle
	var addCandidate func(val string, depth int, allowCompound bool)
	addCandidate = func(val string, depth int, allowCompound bool) {
		if depth > 2 {
			return
		}
		rawVal := strings.TrimSpace(val)
		if rawVal == "" {
			return
		}

		// Extract outer & inner parenthesized alternate titles before stripping parens
		outerText, innerParts := extractParenParts(rawVal)
		cleaned := cleanTitleSurface(outerText)
		if cleaned == "" {
			cleaned = cleanTitleSurface(rawVal)
		}
		if cleaned != "" && (!isNoiseBracket(cleaned) || bareNumericTitleRe.MatchString(cleaned) || isDescendingHyphenCodeTitle(cleaned)) {
			candidates = appendUniqueText(candidates, cleaned)
			if allowCompound {
				if parts := splitCompoundTitle(cleaned); len(parts) > 1 {
					// A component can help retrieve a candidate, but is not a title
					// candidate by itself. One Bangumi subject must cover the whole name.
					compoundTitles = append(compoundTitles, compoundTitle{whole: cleaned, parts: parts})
					return
				}
			}

			strippedEd := cleanTitleSurface(editionRe.ReplaceAllString(cleaned, " "))
			if strippedEd != "" && strippedEd != cleaned && !isNoiseBracket(strippedEd) {
				candidates = appendUniqueText(candidates, strippedEd)
			}

			// Split subtitle / bilingual separators. Compounds are handled above.
			bases := []string{cleaned}
			if strippedEd != "" && strippedEd != cleaned {
				bases = append(bases, strippedEd)
			}
			for _, base := range bases {
				if numericPunctuationRe.MatchString(base) {
					continue
				}
				// On unbracketed underscore-delimited filenames ("040_Title_SubTitle_Author_v01-04"),
				// reconstruct space-joined full title + prefix-minus-trailing-author instead of
				// exploding every underscore into bare stem fragments that hijack parent series.
				// Inside bracketed tokens ("[AliasA_AliasB_AliasC]"), "_" remains an alias separator.
				if isUnbracketed && strings.Contains(base, "_") {
					rawUParts := strings.Split(base, "_")
					uParts := make([]string, 0, len(rawUParts))
					for _, up := range rawUParts {
						up = strings.TrimSpace(up)
						if up != "" {
							uParts = append(uParts, up)
						}
					}
					if len(uParts) >= 2 {
						fullSpaced := cleanTitleSurface(strings.Join(uParts, " "))
						if len([]rune(fullSpaced)) >= 2 && !isNoiseBracket(fullSpaced) {
							candidates = appendUniqueText(candidates, fullSpaced)
						}
						last := uParts[len(uParts)-1]
						prefixMinusLast := cleanTitleSurface(strings.Join(uParts[:len(uParts)-1], " "))
						if len([]rune(prefixMinusLast)) >= 2 && !isNoiseBracket(prefixMinusLast) {
							candidates = appendUniqueText(candidates, prefixMinusLast)
							if strings.ContainsAny(prefixMinusLast, "/／|｜") {
								for _, slashSub := range strings.FieldsFunc(prefixMinusLast, func(r rune) bool { return r == '/' || r == '／' || r == '|' || r == '｜' }) {
									slashSub = cleanTitleSurface(slashSub)
									if len([]rune(slashSub)) >= 2 && !isNoiseBracket(slashSub) {
										candidates = appendUniqueText(candidates, slashSub)
									}
								}
							}
						}
						if len(authors) == 0 && len([]rune(last)) >= 2 && !isNoiseBracket(last) && matchPublisher(last) == "" {
							for _, sa := range splitAuthorsToken(last) {
								if len([]rune(sa)) >= 2 && !isNoiseBracket(sa) && matchPublisher(sa) == "" {
									softAuthors = appendUniqueText(softAuthors, sa)
								}
							}
						}
						// Support two-word Latin pen names at the tail (e.g. "045_Title_First_Last_v01-06").
						if len(uParts) >= 3 && isASCIIAlphaWord(uParts[len(uParts)-2]) && isASCIIAlphaWord(uParts[len(uParts)-1]) {
							prefixMinus2 := cleanTitleSurface(strings.Join(uParts[:len(uParts)-2], " "))
							if len([]rune(prefixMinus2)) >= 2 && !isNoiseBracket(prefixMinus2) {
								candidates = appendUniqueText(candidates, prefixMinus2)
							}
							if len(authors) == 0 {
								softAuthors = appendUniqueText(softAuthors, uParts[len(uParts)-2]+" "+uParts[len(uParts)-1])
							}
						}
						// For 2-segment underscore names, also keep the right segment as fallback
						// in case the layout is "Author_Title" or "AliasA_AliasB".
						if len(uParts) == 2 {
							rightClean := cleanTitleSurface(last)
							if len([]rune(rightClean)) >= 2 && !isNoiseBracket(rightClean) {
								candidates = appendUniqueText(candidates, rightClean)
							}
						}
					}
				}
				_, issueStart, issueEnd, hasIssue := extractMagazineIssueSpan(base)
				seps := []string{"|", "｜", "／", "/", " - ", " — ", " ─ ", "※", "：", ":", "～", "~", "-"}
				if !isUnbracketed {
					seps = append([]string{"_"}, seps...)
				}
				for _, sep := range seps {
					if strings.Contains(base, sep) {
						if hasIssue && (sep == "-" || (sep == "/" && !strings.Contains(base[:issueStart], "/") && !strings.Contains(base[issueEnd:], "/"))) {
							continue
						}
						parts := strings.Split(base, sep)
						for _, sub := range parts {
							sub = cleanTitleSurface(sub)
							if sep == "-" && !isStrongDashPart(sub) {
								continue
							}
							if len([]rune(sub)) >= 2 && !isNoiseBracket(sub) {
								candidates = appendUniqueText(candidates, sub)
							}
						}
					}
				}

				// Split CJK <-> Latin bilingual concatenated titles (e.g. "ARIA 水星领航员", "猫之眼CAT'S EYE", "死神BLEACH")
				for _, part := range splitLatinCJKPair(base) {
					if len([]rune(part)) >= 2 && !isNoiseBracket(part) {
						candidates = appendUniqueText(candidates, part)
					}
				}
			}
		}

		for _, inner := range innerParts {
			innerClean := cleanTitleSurface(inner)
			if len([]rune(innerClean)) >= 2 && matchPublisher(innerClean) == "" && !isNoiseBracket(innerClean) && !editionRe.MatchString(innerClean) {
				addCandidate(innerClean, depth+1, false)
			}
		}
	}

	if bareNumericTitleRe.MatchString(outside) {
		// A number outside the metadata brackets may be the actual title (86).
		candidates = appendUniqueText(candidates, outside)
	} else if outside != "" {
		if len(authors) == 0 && strings.Contains(outsideWithParens, " - ") {
			parts := strings.SplitN(outsideWithParens, " - ", 2)
			left := cleanTitleSurface(parts[0])
			right := cleanTitleSurface(parts[1])
			if left != "" && right != "" {
				if len([]rune(left)) >= 2 && !isNoiseBracket(left) && matchPublisher(left) == "" {
					for _, sa := range splitAuthorsToken(left) {
						if len([]rune(sa)) >= 2 && !isNoiseBracket(sa) && matchPublisher(sa) == "" {
							softAuthors = appendUniqueText(softAuthors, sa)
						}
					}
				}
				addCandidate(outsideWithParens, 0, false)
				addCandidate(right, 0, !strings.ContainsAny(right, "/／"))
				addCandidate(left, 0, false)
			} else {
				addCandidate(outsideWithParens, 0, true)
			}
		} else {
			allowComp := !strings.Contains(outsideWithParens, "_")
			addCandidate(outsideWithParens, 0, allowComp)
		}
	}
	for i, tok := range titleTokens {
		addCandidate(tok, 0, i == 0 && outside == "")
	}
	if preservedCatalogPrefix != "" {
		candidates = appendUniqueText(candidates, preservedCatalogPrefix)
	}
	if len(candidates) == 0 {
		fallback := cleanTitleSurface(simp)
		if fallback != "" {
			candidates = appendUniqueText(candidates, fallback)
		} else {
			candidates = appendUniqueText(candidates, strings.TrimSpace(simp))
		}
	}

	return ParsedQuery{
		Raw:            rawName,
		Candidates:     candidates,
		Authors:        authors,
		SoftAuthors:    softAuthors,
		Publisher:      publisher,
		EditionHints:   editionHints,
		compoundTitles: compoundTitles,
	}
}

func isASCIIAlphaWord(s string) bool {
	if len(s) < 2 || len(s) > 24 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '\'') {
			return false
		}
	}
	return true
}

func splitCompoundTitle(s string) []string {
	if !strings.ContainsAny(s, "+&") {
		return nil
	}
	var parts []string
	for _, raw := range strings.FieldsFunc(s, func(r rune) bool { return r == '+' || r == '&' }) {
		if part := cleanTitleSurface(raw); NormalizeMatchKey(part) != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

// lookupTitles provides retrieval hints, never evidence for a partial match.
func (p ParsedQuery) lookupTitles() []string {
	if len(p.compoundTitles) == 0 {
		if p.SubfolderSuffix != "" && len(p.Candidates) > 0 && len(extractHighSpecEditionFamilies(p.SubfolderSuffix)) > 0 {
			terms := make([]string, 0, len(p.Candidates)+1)
			terms = append(terms, p.Candidates...)
			terms = appendUniqueText(terms, p.Candidates[0]+" "+p.SubfolderSuffix)
			return terms
		}
		return p.Candidates
	}
	var terms []string
	for _, group := range p.compoundTitles {
		terms = appendUniqueText(terms, group.whole)
		for _, part := range group.parts {
			terms = appendUniqueText(terms, part)
		}
	}
	return terms
}

const (
	editionFamilyKanzenban     = "kanzenban"
	editionFamilyAizoban       = "aizoban"
	editionFamilyDeluxe        = "deluxe"
	editionFamilyCollector     = "collector"
	editionFamilyShinsouSaihen = "shinsou_saihen"
	editionFamilyShinsouban    = "shinsouban"
	editionFamilyBunkoban      = "bunkoban"
	editionFamilyUltimate      = "ultimate"
	editionFamilyWideban       = "wideban"
	editionFamilyOmnibus       = "omnibus"
	editionFamilyBoxset        = "boxset"
	editionFamilyFullColor     = "fullcolor"
	editionFamilySpecial       = "special"
	editionFamilyLimited       = "limited"
	editionFamilyReprint       = "reprint"
	editionFamilyDigital       = "digital"
)

var (
	omnibusRatioRe = regexp.MustCompile(`(?i)(?:[2-9]\s*合\s*[1一]|\b[2-9]\s*-?\s*in\s*-?\s*1\b)`)
	digitalSpecRe  = regexp.MustCompile(`(?i)(?:电子版|電子版|数码版|數碼版|\bdl\s*版)`)
)

func normalizeEditionFamily(token string) string {
	s := strings.ToLower(strings.TrimSpace(ToSimplified(token)))
	if s == "" {
		return ""
	}
	switch {
	case strings.Contains(s, "完全版") || s == "kanzenban":
		return editionFamilyKanzenban
	case strings.Contains(s, "爱藏版") || strings.Contains(s, "爱蔵版") || strings.Contains(s, "愛蔵版") || strings.Contains(s, "愛藏版") || s == "aizoban":
		return editionFamilyAizoban
	case strings.Contains(s, "新装再编版") || strings.Contains(s, "新装再編版") || strings.Contains(s, "新裝再編版"):
		return editionFamilyShinsouSaihen
	case strings.Contains(s, "新装版") || strings.Contains(s, "新裝版"):
		return editionFamilyShinsouban
	case strings.Contains(s, "文库版") || strings.Contains(s, "文庫版") || s == "bunkoban":
		return editionFamilyBunkoban
	case strings.Contains(s, "豪华版") || strings.Contains(s, "豪華版") || strings.HasPrefix(s, "deluxe"):
		return editionFamilyDeluxe
	case strings.Contains(s, "典藏版") || strings.Contains(s, "珍藏版") || strings.Contains(s, "完全收录版") || strings.Contains(s, "完全收錄版"):
		return editionFamilyCollector
	case strings.Contains(s, "究极版") || strings.Contains(s, "究極版") || strings.Contains(s, "终极版") || strings.Contains(s, "終極版"):
		return editionFamilyUltimate
	case strings.Contains(s, "宽开本") || strings.Contains(s, "寬開本") || strings.Contains(s, "ワイド版") || s == "wideban":
		return editionFamilyWideban
	case strings.Contains(s, "合订本") || strings.Contains(s, "合訂本") || strings.Contains(s, "合订版") || strings.Contains(s, "合訂版") ||
		s == "omnibus" || omnibusRatioRe.MatchString(s):
		return editionFamilyOmnibus
	case strings.Contains(s, "盒装版") || strings.Contains(s, "盒裝版"):
		return editionFamilyBoxset
	case strings.Contains(s, "全彩") || strings.Contains(s, "彩色版") || strings.Contains(s, "彩版"):
		return editionFamilyFullColor
	case strings.Contains(s, "特装版") || strings.Contains(s, "特裝版"):
		return editionFamilySpecial
	case strings.Contains(s, "限定版"):
		return editionFamilyLimited
	case strings.Contains(s, "复刻版") || strings.Contains(s, "復刻版"):
		return editionFamilyReprint
	case digitalSpecRe.MatchString(s) || strings.Contains(s, "双页版") || strings.Contains(s, "雙頁版") ||
		strings.Contains(s, "重修版") || strings.Contains(s, "重扫版") || strings.Contains(s, "重掃版") ||
		strings.Contains(s, "精校版") || strings.Contains(s, "重排版"):
		return editionFamilyDigital
	default:
		return ""
	}
}

func extractHighSpecEditionFamilies(text string) []string {
	simp := ToSimplified(strings.TrimSpace(text))
	if simp == "" {
		return nil
	}
	var out []string
	for _, tok := range editionRe.FindAllString(simp, -1) {
		if fam := normalizeEditionFamily(tok); fam != "" && fam != editionFamilyDigital {
			out = appendUniqueText(out, fam)
		}
	}
	return out
}

func extractEditionFamiliesFromHints(hints []string) []string {
	var out []string
	for _, h := range hints {
		if fam := normalizeEditionFamily(h); fam != "" && fam != editionFamilyDigital {
			out = appendUniqueText(out, fam)
		}
	}
	return out
}

// splitEditionFamilies separates structural/re-edited edition families (e.g. 文库版/完全版/爱藏版)
// from cosmetic color tags (全彩/彩色版/全彩版/数码全彩) so full-color scans never penalize
// the standard main manga entry while still preferring main over unrelated re-editions.
func splitEditionFamilies(families []string) (structural []string, hasFullColor bool) {
	for _, f := range families {
		switch f {
		case "", editionFamilyDigital:
			continue
		case editionFamilyFullColor:
			hasFullColor = true
		default:
			structural = append(structural, f)
		}
	}
	return structural, hasFullColor
}

// nonCosmeticEditionHints filters out cosmetic color/layout hints (全彩/彩色版/双页版/电子版)
// so only genuinely structural or special hints trigger edition-mismatch penalties.
func nonCosmeticEditionHints(hints []string) []string {
	var out []string
	for _, h := range hints {
		trimmed := strings.TrimSpace(h)
		if trimmed == "" {
			continue
		}
		fam := normalizeEditionFamily(trimmed)
		if fam == editionFamilyDigital || fam == editionFamilyFullColor {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func sharesEditionFamily(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func isReeditedEditionFamily(family string) bool {
	switch family {
	case editionFamilyKanzenban,
		editionFamilyAizoban,
		editionFamilyBunkoban,
		editionFamilyShinsouSaihen,
		editionFamilyWideban,
		editionFamilyOmnibus,
		editionFamilyUltimate,
		editionFamilyShinsouban,
		editionFamilyDeluxe,
		editionFamilyCollector:
		return true
	default:
		return false
	}
}

func hasReeditedEditionFamily(families []string) bool {
	for _, f := range families {
		if isReeditedEditionFamily(f) {
			return true
		}
	}
	return false
}

func stripLeadingSortLetterPrefix(s string) string {
	m := leadingSortLetterPrefixRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return s
	}
	rest := strings.TrimSpace(m[1])
	if rest == "" || countCJKIdeographs(rest) < 3 {
		return s
	}
	if r, _ := utf8.DecodeRuneInString(rest); unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
		return rest
	}
	return s
}

func preprocessSurface(s string) string {
	s = strings.TrimSpace(foldUnicodeConfusables(s))
	s = leadingDateRe.ReplaceAllString(s, "")
	s = leadingOKRe.ReplaceAllString(s, "")
	s = stripLeadingSortLetterPrefix(s)
	return strings.TrimSpace(s)
}

// StripStructuredCatalogPrefix exposes stripStructuredCatalogPrefix for downstream
// sidecar parsers (such as internal/extmeta) to share the exact dual-valve prefix guard.
func StripStructuredCatalogPrefix(raw string) (stripped string, preservedPrefix string, strippedClean bool) {
	return stripStructuredCatalogPrefix(raw)
}

// stripStructuredCatalogPrefix strips structured leading catalog/index codes (e.g.
// TCA0255, CNA0137, B0012, M01, TC-008, ABC123, 001, A) immediately preceding '[' or '【'
// only when the downstream bracket structure satisfies the dual-valve safety contract,
// protecting legitimate titles such as AKB0048[Author][Publisher], X[CLAMP], and 07-GHOST[Author].
func stripStructuredCatalogPrefix(simp string) (stripped string, preservedPrefix string, strippedClean bool) {
	trimmed := strings.TrimSpace(simp)
	if trimmed == "" || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "【") {
		return simp, "", false
	}

	var prefix, rest string
	if m := structuredCatalogLeadingRe.FindStringSubmatch(trimmed); len(m) == 3 {
		prefix, rest = m[1], m[2]
	} else if m := leadingTagBeforeBr.FindStringSubmatch(trimmed); len(m) == 3 {
		prefix, rest = m[1], m[2]
	} else {
		return simp, "", false
	}

	isStrongCode := structuredCatalogStrongCodeRe.MatchString(prefix)
	isDigitsOnly := structuredCatalogDigitsOnlyRe.MatchString(prefix)
	isZeroTag := structuredCatalogZeroTagRe.MatchString(prefix)
	isSingleAlpha := structuredCatalogSingleAlphaRe.MatchString(prefix)
	if !isStrongCode && !isDigitsOnly && !isZeroTag && !isSingleAlpha {
		return simp, "", false
	}

	restSimp := ToSimplified(foldUnicodeConfusables(rest))
	restSimp = stripUnclosedTail(restSimp)
	restSimp = revisionAfterBracketRe.ReplaceAllString(restSimp, "$1")

	outsideWithParens := squareBracketRe.ReplaceAllString(restSimp, " ")
	outsideStripped := parenGroupRe.ReplaceAllString(outsideWithParens, " ")
	if cleanTitleSurface(outsideStripped) != "" {
		return simp, "", false
	}

	var (
		cleanBrackets     []string
		cleanBracketSpans [][]int
		coAuthorCount     int
	)
	for idx, m := range squareBracketRe.FindAllStringSubmatchIndex(restSimp, -1) {
		start, end := m[2], m[3]
		if start < 0 {
			start, end = m[4], m[5]
		}
		tok := strings.TrimSpace(restSimp[start:end])
		if tok == "" {
			continue
		}
		if matchPublisher(tok) != "" {
			continue
		}
		numericTitle := idx == 0 && ((bareNumericTitleRe.MatchString(tok) && !strings.HasPrefix(tok, "0")) || isDescendingHyphenCodeTitle(tok))
		if !numericTitle && isNoiseBracket(tok) {
			continue
		}
		lowerTok := strings.ToLower(tok)
		if lowerTok == "小说" || lowerTok == "轻小说" {
			continue
		}
		if ambiguousScanlators[lowerTok] {
			continue
		}
		if isCoAuthorBracket(tok) {
			coAuthorCount++
			continue
		}
		cleanBrackets = append(cleanBrackets, tok)
		cleanBracketSpans = append(cleanBracketSpans, m)
	}

	// At least one non-coauthor clean bracket is needed to carry the title.
	if len(cleanBrackets) == 0 {
		return simp, "", false
	}

	cleanBracketCount := len(cleanBrackets) + coAuthorCount
	if cleanBracketCount >= 2 {
		preserved := ""
		if shouldPreservePotentialTitlePrefix(prefix) {
			preserved = prefix
		}
		return rest, preserved, true
	}

	// Single clean bracket branch (cleanBracketCount == 1):
	// Exclude 19xx/20xx year prefixes unless >=2 clean brackets were present above.
	if isDigitsOnly && structuredCatalogYearRe.MatchString(prefix) {
		return simp, "", false
	}

	hasCatalogCode := isStrongCode || isDigitsOnly || isZeroTag
	if adj := extractAdjacentParenAuthors(restSimp, cleanBracketSpans[0][1], hasCatalogCode); len(adj) > 0 {
		preserved := ""
		if len(prefix) >= 2 {
			preserved = prefix
		}
		return rest, preserved, true
	}

	hasAdjVol := hasAdjacentVolumeTag(restSimp, cleanBracketSpans[0][1])

	// Single-letter prefixes (e.g. X[...]) are ambiguous with real titles unless
	// immediately followed by a volume tag.
	if isSingleAlpha && !hasAdjVol {
		return simp, "", false
	}

	// Without an adjacent valid (Author), refuse to strip when the sole bracket looks
	// like a short person/studio name (e.g. AKB0048[虚构森田][角川], X[CLAMP]).
	onlyTok := cleanBrackets[0]
	if isShortPersonNameLike(onlyTok) {
		return simp, "", false
	}

	if hasAdjVol || countCJKIdeographs(onlyTok) >= 6 {
		preserved := ""
		if len(prefix) >= 2 {
			preserved = prefix
		}
		return rest, preserved, true
	}

	return simp, "", false
}

func shouldPreservePotentialTitlePrefix(prefix string) bool {
	if structuredCatalogYearRe.MatchString(prefix) {
		return true
	}
	if len(prefix) < 4 || len(prefix) > 8 {
		return false
	}
	if strings.ContainsAny(prefix, "-_") {
		return false
	}
	if structuredCatalogTypicalCodeRe.MatchString(prefix) {
		return false
	}
	return true
}

func isShortPersonNameLike(tok string) bool {
	s := strings.TrimSpace(tok)
	if s == "" || editionRe.MatchString(s) || isNoiseBracket(s) || matchPublisher(s) != "" {
		return false
	}
	if len(s) <= 12 && !strings.ContainsAny(s, ":：!！?？/／~～()（）") && isLikelyLatinPersonName(s) {
		return true
	}
	runes := []rune(s)
	if len(runes) < 2 || len(runes) > 12 {
		return false
	}
	hanCount := 0
	kanaCount := 0
	dotCount := 0
	prevDot := false
	for i, r := range runes {
		switch {
		case r == '的':
			return false
		case unicode.Is(unicode.Han, r), r == '々':
			hanCount++
			prevDot = false
		case unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			kanaCount++
			prevDot = false
		case r == 'ー':
			prevDot = false
		case r == '・' || r == '·' || r == '‧':
			if i == 0 || i == len(runes)-1 || prevDot {
				return false
			}
			dotCount++
			prevDot = true
		case r == ' ':
			continue
		default:
			return false
		}
	}
	cjkCount := hanCount + kanaCount
	if cjkCount < 2 {
		return false
	}
	if len(runes) <= 4 {
		return true
	}
	if hanCount == 0 && kanaCount >= 2 && len(runes) <= 8 {
		return true
	}
	if dotCount > 0 && len(runes) <= 12 {
		return true
	}
	return false
}

func hasAdjacentVolumeTag(restSimp string, titleEnd int) bool {
	if titleEnd < 0 || titleEnd >= len(restSimp) {
		return false
	}
	tail := strings.TrimSpace(restSimp[titleEnd:])
	if tail == "" {
		return false
	}
	var inner string
	if m := parenGroupRe.FindStringSubmatchIndex(tail); m != nil && m[0] == 0 {
		s, e := m[2], m[3]
		if s < 0 {
			s, e = m[4], m[5]
		}
		inner = strings.TrimSpace(tail[s:e])
	} else if m := squareBracketRe.FindStringSubmatchIndex(tail); m != nil && m[0] == 0 {
		s, e := m[2], m[3]
		if s < 0 {
			s, e = m[4], m[5]
		}
		inner = strings.TrimSpace(tail[s:e])
	}
	if inner == "" {
		return false
	}
	return pureVolSubfolderRe.MatchString(inner) || adjacentVolTagRe.MatchString(inner)
}

func extractAdjacentParenAuthors(simp string, titleEnd int, hasStructuredCatalogPrefix bool) []string {
	if titleEnd < 0 || titleEnd >= len(simp) {
		return nil
	}
	tail := simp[titleEnd:]
	m := adjacentParenAuthorRe.FindStringSubmatchIndex(tail)
	if m == nil {
		return nil
	}
	afterParen := tail[m[1]:]
	if !hasStructuredCatalogPrefix && !squareBracketRe.MatchString(afterParen) {
		return nil
	}
	inner := strings.TrimSpace(tail[m[2]:m[3]])
	runes := []rune(inner)
	if len(runes) < 2 || len(runes) > 12 || strings.ContainsAny(inner, "[]【】［］") {
		return nil
	}
	innerSimp := strings.TrimSpace(ToSimplified(inner))
	if !isValidAdjacentParenAuthorToken(innerSimp) {
		return nil
	}
	var out []string
	for _, a := range splitAuthorsToken(innerSimp) {
		if isValidAdjacentParenAuthorToken(a) {
			out = appendUniqueText(out, a)
		}
	}
	return out
}

func isValidAdjacentParenAuthorToken(tok string) bool {
	s := strings.TrimSpace(tok)
	if len([]rune(s)) < 2 {
		return false
	}
	lower := strings.ToLower(s)
	if isNoiseBracket(s) || matchPublisher(s) != "" || editionRe.MatchString(s) || ambiguousScanlators[lower] {
		return false
	}
	if microPureDateOrNumericAuthorRe.MatchString(s) || adjacentParenNonAuthorRe.MatchString(s) {
		return false
	}
	if subtitleNoiseTokenRe.MatchString(s) || spinoffMarkerRe.MatchString(s) || numberedSubfolder.MatchString(s) {
		return false
	}
	if classifyGenericSubfolderSuffix(s) != "" {
		return false
	}
	if _, ok := ExtractMagazineIssue(s); ok {
		return false
	}
	if _, ok := ExtractMagazineIssue("M " + s); ok {
		return false
	}
	letterCount := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letterCount++
		}
	}
	return letterCount >= 2
}

func stripLeadingZeroNumPrefix(s string) string {
	loc := leadingZeroNumRe.FindStringIndex(s)
	if loc == nil {
		return s
	}
	match := s[loc[0]:loc[1]]
	rest := s[loc[1]:]
	trimmedRest := strings.TrimSpace(rest)
	if trimmedRest == "" {
		return s
	}
	if strings.Contains(match, "-") {
		trimmedMatch := strings.TrimSpace(match)
		// Preserve tight-hyphen alphanumeric titles such as "07-GHOST" and "009-1"
		// unless the hyphen is spaced or immediately precedes a CJK/bracketed title.
		hasHyphenSpace := strings.Contains(trimmedMatch, " -") || strings.Contains(trimmedMatch, "- ") ||
			strings.HasSuffix(match, " ") || strings.HasSuffix(match, "\t")
		if !hasHyphenSpace {
			firstRune := []rune(trimmedRest)[0]
			isBracket := firstRune == '[' || firstRune == '【'
			isCJKStart := unicode.Is(unicode.Han, firstRune) || unicode.Is(unicode.Hiragana, firstRune) || unicode.Is(unicode.Katakana, firstRune)
			if !isBracket && !(isCJKStart && countCJKIdeographs(trimmedRest) >= 2) {
				return s
			}
		}
	} else if strings.Contains(match, ".") {
		// Preserve decimal-like tokens such as "01.5" when no space follows the dot.
		if !strings.HasSuffix(match, " ") && !strings.HasSuffix(match, "\t") {
			firstRune := []rune(trimmedRest)[0]
			if firstRune >= '0' && firstRune <= '9' {
				return s
			}
		}
	}
	return rest
}

// isDescendingHyphenCodeTitle recognizes tight zero-prefixed descending numeric
// code titles such as "009-1" (left > right, no spaces or volume/chapter units),
// distinguishing them from ascending volume ranges like "01-05" and YY-MM dates.
func isDescendingHyphenCodeTitle(s string) bool {
	s = strings.TrimSpace(s)
	if !descendingHyphenCodeTitleRe.MatchString(s) || twoDigitDateBracketRe.MatchString(s) {
		return false
	}
	idx := strings.IndexByte(s, '-')
	left, errL := strconv.Atoi(s[:idx])
	right, errR := strconv.Atoi(s[idx+1:])
	return errL == nil && errR == nil && left > right
}

// trimStrayEdgeSquareBrackets removes unpaired leading/trailing square brackets
// (or a single outer pair wrapping the entire string) while keeping valid embedded
// bracket pairs such as "Fate/stay night [Heaven's Feel]" intact.
func trimStrayEdgeSquareBrackets(s string) string {
	for {
		s = strings.TrimSpace(s)
		if s == "" || !strings.ContainsAny(s, "[]【】［］") {
			return s
		}
		runes := []rune(s)
		n := len(runes)
		pair := make([]int, n)
		for i := range pair {
			pair[i] = -1
		}
		type item struct {
			idx   int
			close rune
		}
		var stack []item
		for i, r := range runes {
			switch r {
			case '[':
				stack = append(stack, item{idx: i, close: ']'})
			case '【':
				stack = append(stack, item{idx: i, close: '】'})
			case '［':
				stack = append(stack, item{idx: i, close: '］'})
			case ']', '】', '］':
				for j := len(stack) - 1; j >= 0; j-- {
					if stack[j].close == r {
						pair[stack[j].idx] = i
						pair[i] = stack[j].idx
						stack = stack[:j]
						break
					}
				}
			}
		}
		if pair[0] == n-1 {
			s = string(runes[1 : n-1])
			continue
		}
		start, end := 0, n
		for start < end {
			r := runes[start]
			if pair[start] == -1 && (r == '[' || r == ']' || r == '【' || r == '】' || r == '［' || r == '］') {
				start++
				continue
			}
			break
		}
		for end > start {
			r := runes[end-1]
			if pair[end-1] == -1 && (r == '[' || r == ']' || r == '【' || r == '】' || r == '［' || r == '］') {
				end--
				continue
			}
			break
		}
		if start == 0 && end == n {
			return s
		}
		s = string(runes[start:end])
	}
}

func stripUnclosedTail(s string) string {
	type bracket struct {
		offset int
		close  rune
	}
	var open []bracket
	closers := map[rune]rune{'[': ']', '【': '】', '(': ')', '（': '）'}
	for offset, r := range s {
		switch r {
		case '[', '【', '(', '（':
			open = append(open, bracket{offset, closers[r]})
		case ']', '】', ')', '）':
			for i := len(open) - 1; i >= 0; i-- {
				if open[i].close == r {
					open = open[:i]
					break
				}
			}
		}
	}
	for _, b := range open {
		if !hasCloserFollowedByContent(s[b.offset:]) {
			if title := strings.TrimSpace(s[:b.offset]); title != "" {
				return title
			}
		}
	}
	return s
}

func hasCloserFollowedByContent(tail string) bool {
	seenCloser := false
	for _, r := range tail {
		if seenCloser {
			if !unicode.IsSpace(r) {
				return true
			}
			continue
		}
		switch r {
		case ']', '】', ')', '）':
			seenCloser = true
		}
	}
	return false
}

func cleanTitleSurface(s string) string {
	s = strings.TrimSpace(s)
	s = leadingDateRe.ReplaceAllString(s, "")
	s = leadingOKRe.ReplaceAllString(s, "")
	s = stripLeadingZeroNumPrefix(s)
	s = leadingSpacedNumRe.ReplaceAllString(s, "")
	for {
		loc := trailingVolRe.FindStringIndex(s)
		if loc == nil {
			break
		}
		if isTrailingMagazineIssueMatch(s, loc[0], loc[1]) {
			break
		}
		if loc[0] == 0 && isDescendingHyphenCodeTitle(s) {
			break
		}
		next := strings.TrimSpace(s[:loc[0]])
		if next == s {
			break
		}
		s = next
	}
	s = strings.Trim(s, " \t\r\n-–—─+_·•・:：/\\|")
	s = trimStrayEdgeSquareBrackets(s)
	s = strings.Trim(s, " \t\r\n-–—─+_·•・:：/\\|")
	if strings.HasPrefix(s, "《") && strings.HasSuffix(s, "》") {
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "《"), "》"))
	}
	s = strings.Join(strings.Fields(s), " ")
	return s
}

func extractParenParts(s string) (string, []string) {
	matches := parenGroupRe.FindAllStringSubmatch(s, -1)
	if len(matches) == 0 {
		return s, nil
	}
	var inners []string
	for _, m := range matches {
		tok := strings.TrimSpace(m[1])
		if tok == "" {
			tok = strings.TrimSpace(m[2])
		}
		if tok != "" {
			inners = append(inners, tok)
		}
	}
	outer := strings.TrimSpace(parenGroupRe.ReplaceAllString(s, " "))
	return outer, inners
}

func stripTrailingParens(s string) string {
	cur := strings.TrimSpace(s)
	for {
		next := strings.TrimSpace(trailingParenRe.ReplaceAllString(cur, ""))
		if next == cur || len([]rune(next)) < 2 {
			break
		}
		cur = next
	}
	return cur
}

func detectGenericSubfolder(rawName, relativePath string) (parentName string, suffix string) {
	if strings.TrimSpace(relativePath) == "" {
		return "", ""
	}
	suffix = classifyGenericSubfolderSuffix(rawName)
	if suffix == "" {
		return "", ""
	}
	rel := strings.Trim(strings.ReplaceAll(relativePath, "\\", "/"), "/")
	segments := strings.Split(rel, "/")
	// segments[0] is the library root folder name; a parent series folder requires len >= 3.
	if len(segments) < 3 {
		return "", ""
	}
	for i := len(segments) - 2; i >= 1; i-- {
		candParent := strings.TrimSpace(segments[i])
		if candParent == "" {
			continue
		}
		if classifyGenericSubfolderSuffix(candParent) != "" {
			continue
		}
		lowerParent := strings.ToLower(ToSimplified(candParent))
		if genericBucketParents[lowerParent] || len([]rune(lowerParent)) <= 1 {
			return "", ""
		}
		return candParent, suffix
	}
	return "", ""
}

func classifyGenericSubfolderSuffix(rawName string) string {
	simp := strings.TrimSpace(ToSimplified(rawName))
	if simp == "" {
		return ""
	}
	trimmed := strings.Trim(simp, "[]【】()（） \t_-.")
	lower := strings.ToLower(trimmed)
	if mapped, ok := genericSubfolderExact[lower]; ok {
		return mapped
	}
	if m := numberedSubfolder.FindStringSubmatch(trimmed); len(m) == 2 {
		sub := strings.ToLower(strings.TrimSpace(m[1]))
		if mapped, ok := genericSubfolderExact[sub]; ok {
			return mapped
		}
		return strings.TrimSpace(m[1])
	}
	if pureVolSubfolderRe.MatchString(trimmed) {
		return trimmed
	}
	return ""
}

// InferPathNSFW checks whether folder/path names contain explicit adult/18+ classification markers.
// Note: Bangumi-matched subjects rely strictly on Bangumi's official boolean `nsfw == true` field;
// this helper is used only when Bangumi auto-matching does not match a subject.
func InferPathNSFW(rawName, relativePath string) bool {
	combined := strings.ToLower(ToSimplified(rawName + " " + relativePath))
	for _, kw := range adultPathKeywords {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return r18BoundaryRe.MatchString(combined)
}

func matchPublisher(token string) string {
	lower := strings.ToLower(strings.TrimSpace(token))
	lower = strings.TrimSuffix(lower, "出版社")
	lower = strings.TrimSuffix(lower, "出版")
	for _, pub := range knownPublishers {
		if lower == pub || strings.Contains(lower, pub) {
			return pub
		}
	}
	return ""
}

// IsNoiseBracket reports whether a bracketed token is non-title/non-author release metadata.
func IsNoiseBracket(token string) bool {
	return isNoiseBracket(token)
}

func isNoiseListSep(r rune) bool {
	switch r {
	case '、', ',', '，', '/', '／', '·', '・':
		return true
	default:
		return false
	}
}

func isNonYearBareDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	if len(s) == 4 && (strings.HasPrefix(s, "19") || strings.HasPrefix(s, "20")) {
		return false
	}
	return true
}

func isNoiseBracketAtom(token string) bool {
	t := strings.TrimSpace(token)
	if t == "" {
		return true
	}
	lower := strings.ToLower(ToSimplified(t))
	if unambiguousScanlators[lower] {
		return true
	}
	if twoDigitDateBracketRe.MatchString(lower) {
		return true
	}
	if noiseWordRe.MatchString(lower) || bareVolLabelNoiseRe.MatchString(lower) || releaseTagRe.MatchString(lower) || releaseCreditNoiseRe.MatchString(lower) {
		return true
	}
	if len([]rune(lower)) <= 9 && scanlatorSuffixRe.MatchString(lower) {
		return true
	}
	if trailingVolRe.MatchString(t) && cleanTitleSurface(t) == "" {
		return true
	}
	// Combined volume+edition tags (e.g. "[13卷全完全版]", "[全18卷爱藏版]"):
	// editionRe.FindAllString already extracts the edition hint, so the bracket itself is noise.
	if editionRe.MatchString(t) {
		noEd := strings.TrimSpace(editionRe.ReplaceAllString(t, " "))
		if noEd == "" || (noEd != t && isNoiseBracket(noEd)) {
			return true
		}
	}
	return false
}

func isNoiseBracket(token string) bool {
	t := strings.TrimSpace(token)
	if t == "" {
		return true
	}
	if isNoiseBracketAtom(t) {
		return true
	}
	if strings.ContainsAny(t, "、,，/／·・") {
		parts := strings.FieldsFunc(t, isNoiseListSep)
		nonEmpty := 0
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			nonEmpty++
			if isNonYearBareDigits(part) || !isNoiseBracketAtom(part) {
				return false
			}
		}
		if nonEmpty > 0 {
			return true
		}
	}
	return false
}

func isCoAuthorBracket(token string) bool {
	if strings.Contains(token, "原作") || strings.Contains(token, "作画") || strings.Contains(token, "漫画:") || strings.Contains(token, "漫画：") || strings.Contains(token, "脚本") {
		return true
	}
	if !strings.ContainsAny(token, "×✕xX") {
		return false
	}
	parts := splitCoAuthorParts(parenGroupRe.ReplaceAllString(token, ""))
	if len(parts) < 2 || len(parts) > 4 {
		return false
	}
	var prev string
	cjkCount := 0
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if isLikelyCJKPersonName(p) {
			cjkCount++
		} else if !isLikelyLatinPersonName(p) {
			return false
		}
		if strings.EqualFold(p, prev) {
			return false
		}
		prev = p
	}
	return cjkCount >= 1
}

func splitCoAuthorParts(s string) []string {
	if strings.ContainsAny(s, "xX") {
		// An unspaced x is ambiguous in Latin pen names. Keep the legacy
		// spelling for CJK names on both sides of each separator.
		parts := coAuthorSplitRe.Split(s, -1)
		allCJK := true
		for _, part := range parts {
			if !isLikelyCJKPersonName(part) {
				allCJK = false
				break
			}
		}
		if allCJK {
			return parts
		}
	}
	return coAuthorExplicitRe.Split(s, -1)
}

func isLikelyCJKPersonName(s string) bool {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) < 2 || len(runes) > 8 {
		return false
	}
	if editionRe.MatchString(s) || isNoiseBracket(s) {
		return false
	}
	cjkCount := 0
	for _, r := range runes {
		switch {
		case unicode.Is(unicode.Han, r), unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			cjkCount++
		case r == '・' || r == '·' || r == ' ':
			continue
		default:
			return false
		}
	}
	return cjkCount >= 2
}

func isLikelyLatinPersonName(s string) bool {
	s = strings.TrimSpace(s)
	// Only ASCII is accepted, so its byte length and rune count are equal.
	if len(s) < 2 || len(s) > 16 {
		return false
	}
	letters := 0
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
			letters++
		case r >= '0' && r <= '9', r == '.', r == '_', r == ' ', r == '-':
		default:
			return false
		}
	}
	if letters < 2 || editionRe.MatchString(s) || isNoiseBracket(s) || matchPublisher(s) != "" {
		return false
	}
	switch strings.ToLower(s) {
	case "dl", "end", "fin":
		return false
	}
	return true
}

func isStrongDashPart(s string) bool {
	han := 0
	latin := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			han++
		} else if unicode.IsLetter(r) {
			latin++
		}
	}
	return han >= 2 || latin >= 4
}

func splitLatinCJKPair(s string) []string {
	if strings.ContainsAny(s, "×✕、,，") {
		return nil
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) < 5 {
		return nil
	}
	isCJK := func(r rune) bool {
		return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r)
	}
	isLat := func(r rune) bool {
		return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')
	}

	// Case 1: Leading Latin + Trailing CJK (e.g. "ARIA 水星领航员", "BASARA婆娑罗", "Sword Art Online刀剑神域")
	if isLat(runes[0]) {
		firstCJK := -1
		firstCJKByte := -1
		bytePos := 0
		for i, r := range runes {
			if isCJK(r) {
				firstCJK = i
				firstCJKByte = bytePos
				break
			}
			bytePos += len(string(r))
		}
		if firstCJK >= 3 {
			trimmed := strings.TrimSpace(s)
			if _, issueStart, issueEnd, hasIssue := extractMagazineIssueSpan(trimmed); hasIssue && firstCJKByte >= issueStart && firstCJKByte < issueEnd {
				return nil
			}
			left := cleanTitleSurface(string(runes[:firstCJK]))
			right := cleanTitleSurface(string(runes[firstCJK:]))
			if countASCIIAlpha(left) >= 3 && countCJKIdeographs(right) >= 2 && !hasParticlePrefix(right) {
				// Do not split generic anthology/fan-collection labels (e.g. "StudioAlpha恶搞系列")
				// into a bare creator/circle name ("StudioAlpha").
				if genericCollectionSuffixRe.MatchString(ToSimplified(right)) {
					return nil
				}
				// Ensure right has no trailing Latin mixed in
				return []string{right, left}
			}
		}
	}

	// Case 2: Leading CJK + Trailing Latin (e.g. "死神BLEACH")
	if isCJK(runes[0]) {
		firstLat := -1
		for i, r := range runes {
			if isLat(r) {
				firstLat = i
				break
			}
		}
		if firstLat >= 2 {
			left := cleanTitleSurface(string(runes[:firstLat]))
			right := cleanTitleSurface(string(runes[firstLat:]))
			if countCJKIdeographs(left) >= 2 && countASCIIAlpha(right) >= 3 && countCJKIdeographs(right) == 0 {
				return []string{left, right}
			}
		}
	}
	return nil
}

func countASCIIAlpha(s string) int {
	n := 0
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			n++
		}
	}
	return n
}

func countCJKIdeographs(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			n++
		}
	}
	return n
}

func hasParticlePrefix(s string) bool {
	for _, p := range []string{"的", "之", "篇", "版", "传", "记", "集", "卷", "部"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func splitAuthorsToken(token string) []string {
	cleaned := parenGroupRe.ReplaceAllString(token, "")
	for _, prefix := range []string{"原作:", "原作：", "作画:", "作画：", "作者:", "作者：", "漫画:", "漫画：", "脚本:", "脚本：", "著:", "著："} {
		cleaned = strings.ReplaceAll(cleaned, prefix, " ")
	}
	if isCoAuthorBracket(token) {
		cleaned = strings.Join(splitCoAuthorParts(cleaned), " / ")
	}
	fields := strings.FieldsFunc(cleaned, func(r rune) bool {
		switch r {
		case '×', '✕', '、', ',', '，', '/', '／', '&', ';', '；':
			return true
		default:
			return false
		}
	})
	var out []string
	for _, f := range fields {
		f = strings.TrimSpace(f)
		lower := strings.ToLower(ToSimplified(f))
		if len([]rune(f)) >= 2 && !isNoiseBracket(f) && !ambiguousScanlators[lower] {
			out = appendUniqueText(out, f)
		}
	}
	return out
}

func appendUniqueText(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" {
		return list
	}
	norm := strings.ToLower(item)
	for _, existing := range list {
		if strings.ToLower(existing) == norm {
			return list
		}
	}
	return append(list, item)
}
