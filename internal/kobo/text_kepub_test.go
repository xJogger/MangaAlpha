package kobo

import (
	"archive/zip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureText = `<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>Chapter</title><link rel="stylesheet" href="style.css"/><style>p &gt; em {color: red}</style></head><body epub:type="bodymatter"><p id="first">A &amp; B <em>read&nbsp;books.</em> Next.</p><img src="Cover%20Art.png" alt="Cover"/><p>Second paragraph.</p><svg xmlns="http://www.w3.org/2000/svg"><text>SVG text</text></svg></body></html>`

func makeTextEPUB(t *testing.T, name, chapter, mediaType string, legacyCover bool) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), name)
	file, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z := zip.NewWriter(file)
	if err := writeMimetype(z); err != nil {
		t.Fatal(err)
	}
	coverMeta, coverProperty := "", ` properties="cover-image"`
	if legacyCover {
		coverMeta, coverProperty = `<meta name="cover" content="cover"/>`, ""
	}
	opf := `<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">urn:fixture:text</dc:identifier><dc:title> A &amp; B </dc:title><dc:creator>Alice</dc:creator><dc:creator>Bob</dc:creator><dc:description>Fixture summary.</dc:description><dc:language>en</dc:language><meta property="dcterms:modified">2026-01-01T00:00:00Z</meta>` + coverMeta + `</metadata><manifest><item id="cover" href="Cover%20Art.png" media-type="image/png"` + coverProperty + `/><item id="chapter" href="chapter.xhtml" media-type="` + mediaType + `"/><item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/><item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/><item id="css" href="style.css" media-type="text/css"/><item id="font" href="font.otf" media-type="font/otf"/></manifest><spine toc="ncx"><itemref idref="nav" linear="no"/><itemref idref="chapter"/></spine></package>`
	for _, entry := range []struct{ path, content string }{
		{"META-INF/container.xml", epubContainer}, {"OEBPS/content.opf", opf},
		{"OEBPS/chapter.xhtml", chapter},
		{"OEBPS/nav.xhtml", `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>Contents</title></head><body><nav epub:type="toc"><ol><li><a href="chapter.xhtml">Chapter</a></li></ol></nav></body></html>`},
		{"OEBPS/toc.ncx", `<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head><meta name="dtb:uid" content="urn:fixture:text"/></head><docTitle><text>A &amp; B</text></docTitle><navMap><navPoint id="start"><navLabel><text>Chapter</text></navLabel><content src="chapter.xhtml"/></navPoint></navMap></ncx>`},
		{"OEBPS/Cover Art.png", fixtureCover(t)}, {"OEBPS/style.css", "@font-face{font-family:Fixture;src:url(font.otf)}"},
		{"OEBPS/font.otf", "fixture-font"},
	} {
		if err := writeEPUBEntry(z, entry.path, entry.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return dest
}

func fixtureCover(t *testing.T) string {
	t.Helper()
	// A one-pixel PNG fixture.
	return "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDAT\x08\xd7c\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\x18\xdd\x8d\xb0\x00\x00\x00\x00IEND\xaeB\x60\x82"
}

func openTestEPUB(t *testing.T, path string) *zip.Reader {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { z.Close() })
	return &z.Reader
}

func TestEPUBMetadataAndTextConversion(t *testing.T) {
	src := makeTextEPUB(t, "text.epub", fixtureText, "application/xhtml+xml", false)
	meta, err := ExtractEPUBMetadata(src)
	if err != nil || meta.Title != "A & B" || meta.Summary != "Fixture summary." || meta.Language != "en" ||
		!slices.Equal(meta.Authors, []string{"Alice", "Bob"}) || meta.IsAlreadyKepub ||
		string(meta.Cover) != fixtureCover(t) || meta.CoverMediaType != "image/png" {
		t.Fatalf("EPUB metadata: %+v, %v", meta, err)
	}
	legacy := makeTextEPUB(t, "legacy.epub", fixtureText, "application/xhtml+xml", true)
	if m, err := ExtractEPUBMetadata(legacy); err != nil || string(m.Cover) != string(meta.Cover) {
		t.Fatalf("EPUB legacy cover: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "converted.epub")
	if err := ConvertTextEPUBToKepub(src, dst); err != nil {
		t.Fatal(err)
	}
	got := openTestEPUB(t, dst)
	if got.File[0].Name != "mimetype" || got.File[0].Method != zip.Store {
		t.Fatalf("bad mimetype member: %+v", got.File[0].FileHeader)
	}
	chapter := entryText(t, got, "OEBPS/chapter.xhtml")
	assertXML(t, chapter)
	for _, want := range []string{
		`<div id="book-columns"><div id="book-inner">`, `<span class="koboSpan" id="kobo.1.1">A &amp; B </span>`,
		`<em><span class="koboSpan" id="kobo.1.2">read` + "\u00a0" + `books.</span></em>`,
		`id="kobo.1.3"> Next.</span>`, `id="kobo.2.1">Second paragraph.</span>`,
		`epub:type="bodymatter"`, `<text>SVG text</text>`,
	} {
		if !strings.Contains(chapter, want) {
			t.Errorf("converted chapter missing %s: %s", want, chapter)
		}
	}
	original := openTestEPUB(t, src)
	for _, name := range []string{"content.opf", "nav.xhtml", "toc.ncx", "style.css", "font.otf", "Cover Art.png"} {
		if name = "OEBPS/" + name; entryText(t, original, name) != entryText(t, got, name) {
			t.Errorf("changed preserved EPUB entry %s", name)
		}
	}
	if m, err := ExtractEPUBMetadata(dst); err != nil || !m.IsAlreadyKepub {
		t.Fatalf("Kobo spans not detected: %+v, %v", m, err)
	}
	again := filepath.Join(t.TempDir(), "again.kepub.epub")
	if err := ConvertTextEPUBToKepub(dst, again); err != nil {
		t.Fatal(err)
	}
	if second := entryText(t, openTestEPUB(t, again), "OEBPS/chapter.xhtml"); second != chapter {
		t.Fatalf("existing Kobo spans changed: %s", second)
	}
}

func TestLegacyHTMLAndPrefixedXHTML(t *testing.T) {
	for _, test := range []struct {
		media, markup, want string
	}{
		{"text/html", `<!doctype html><title>Legacy</title><p>first<br>second<p>third`, `<br/>`},
		{"application/xhtml+xml", `<x:html xmlns:x="http://www.w3.org/1999/xhtml"><x:head><x:title>T</x:title></x:head><x:body><x:p>T</x:p></x:body></x:html>`,
			`<x:span class="koboSpan" id="kobo.1.1">T</x:span>`},
	} {
		src := makeTextEPUB(t, "source.epub", test.markup, test.media, false)
		dst := filepath.Join(t.TempDir(), "output.epub")
		if err := ConvertTextEPUBToKepub(src, dst); err != nil {
			t.Fatal(err)
		}
		chapter := entryText(t, openTestEPUB(t, dst), "OEBPS/chapter.xhtml")
		assertXML(t, chapter)
		if !strings.Contains(chapter, test.want) {
			t.Errorf("missing %s in %s", test.want, chapter)
		}
	}
}

func TestLegacyHTMLTripleDashCommentsValidXML(t *testing.T) {
	markup := `<!doctype html><html><head><title>C</title></head><body><!-- --- --><!-- -------- --><!-- trailing- --><p>Hello</p></body></html>`
	src := makeTextEPUB(t, "comments.epub", markup, "text/html", false)
	dst := filepath.Join(t.TempDir(), "comments.kepub.epub")
	if err := ConvertTextEPUBToKepub(src, dst); err != nil {
		t.Fatalf("ConvertTextEPUBToKepub with --- HTML comments failed: %v", err)
	}
	chapter := entryText(t, openTestEPUB(t, dst), "OEBPS/chapter.xhtml")
	assertXML(t, chapter)
	if !strings.Contains(chapter, "Hello") {
		t.Fatalf("converted chapter missing text: %s", chapter)
	}
}
