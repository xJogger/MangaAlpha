package kobo

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const xhtmlNS = "http://www.w3.org/1999/xhtml"

var namedEntity = regexp.MustCompile(`&[A-Za-z][A-Za-z0-9]+;`)

type textGroup struct {
	paragraph, segments int
}

type textFrame struct {
	body, insideBody, skip bool
	group                  *textGroup
}

func xhtmlPrefix(raw []byte) string {
	start := 1
	for i := start; i < len(raw); i++ {
		switch raw[i] {
		case ':':
			return string(raw[start : i+1])
		case ' ', '\t', '\r', '\n', '/', '>':
			return ""
		}
	}
	return ""
}

func koboTextBlock(name string) bool {
	switch name {
	case "address", "article", "aside", "blockquote", "dd", "div", "dt", "figcaption", "figure", "footer",
		"h1", "h2", "h3", "h4", "h5", "h6", "header", "li", "main", "nav", "p", "pre", "section", "td", "th":
		return true
	default:
		return false
	}
}

func wrapKoboText(out io.Writer, source []byte) error {
	decoder := xml.NewDecoder(bytes.NewReader(source))
	decoder.Entity = make(map[string]string)
	for _, entity := range namedEntity.FindAll(source, -1) {
		ref := string(entity)
		if value := html.UnescapeString(ref); value != ref {
			decoder.Entity[ref[1:len(ref)-1]] = value
		}
	}
	// Translate HTML named entities to XML-safe text. The rest of the source
	// retains its original markup, namespace prefixes, and declarations.
	normalizeEntities := func(raw []byte) []byte {
		return namedEntity.ReplaceAllFunc(raw, func(ref []byte) []byte {
			if value, ok := decoder.Entity[string(ref[1:len(ref)-1])]; ok {
				return []byte(xmlText(value))
			}
			return ref
		})
	}
	var frames []textFrame
	var prefix string
	var seenBody bool
	var paragraph int
	var offset int64
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if !seenBody {
				return errors.New("missing XHTML body")
			}
			return nil
		}
		if err != nil {
			return err
		}
		end := decoder.InputOffset()
		raw := source[offset:end]
		offset = end
		frame := textFrame{}
		if len(frames) > 0 {
			frame = frames[len(frames)-1]
		}
		switch t := token.(type) {
		case xml.StartElement:
			body := !frame.insideBody && t.Name.Local == "body" && (t.Name.Space == xhtmlNS || t.Name.Space == "")
			frame.body = body
			if body {
				if seenBody {
					return errors.New("duplicate XHTML body")
				}
				seenBody, frame.insideBody = true, true
				frame.group = &textGroup{}
				prefix = xhtmlPrefix(raw)
			} else if frame.insideBody {
				if t.Name.Space != xhtmlNS && t.Name.Space != "" {
					frame.skip = true
				}
				switch t.Name.Local {
				case "script", "style", "textarea", "title", "svg", "math":
					frame.skip = true
				}
				if koboTextBlock(t.Name.Local) {
					frame.group = &textGroup{}
				}
			}
			frames = append(frames, frame)
			if body && bytes.HasSuffix(raw, []byte("/>")) {
				raw = append(append([]byte(nil), raw[:len(raw)-2]...), '>')
			}
			if _, err := out.Write(normalizeEntities(raw)); err != nil {
				return err
			}
			if body {
				if _, err := fmt.Fprintf(out, `<%[1]sdiv id="book-columns"><%[1]sdiv id="book-inner">`, prefix); err != nil {
					return err
				}
			}
		case xml.EndElement:
			frames = frames[:len(frames)-1]
			if frame.body {
				if _, err := fmt.Fprintf(out, `</%[1]sdiv></%[1]sdiv>`, prefix); err != nil {
					return err
				}
				if len(raw) == 0 {
					raw = []byte("</" + prefix + "body>")
				}
			}
			if _, err := out.Write(raw); err != nil {
				return err
			}
		case xml.CharData:
			if !bytes.HasPrefix(raw, []byte("<![CDATA[")) {
				raw = normalizeEntities(raw)
			}
			if frame.insideBody && !frame.skip && strings.TrimSpace(string(t)) != "" {
				group := frame.group
				if group.paragraph == 0 {
					paragraph++
					group.paragraph = paragraph
				}
				group.segments++
				// Text outside a block can resume after a nested block.
				// Start a new group so IDs remain ordered through the file.
				if group.paragraph != paragraph {
					paragraph++
					group.paragraph, group.segments = paragraph, 1
				}
				if _, err := fmt.Fprintf(out, `<%[1]sspan class="koboSpan" id="kobo.%[2]d.%[3]d">%[4]s</%[1]sspan>`, prefix, group.paragraph, group.segments, raw); err != nil {
					return err
				}
			} else if _, err := out.Write(raw); err != nil {
				return err
			}
		default:
			if _, err := out.Write(raw); err != nil {
				return err
			}
		}
	}
}

func htmlAsXHTML(source []byte) ([]byte, error) {
	root, err := html.Parse(bytes.NewReader(source))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := writeXHTMLNode(&out, root, ""); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeXHTMLNode(out *bytes.Buffer, node *html.Node, parentNS string) error {
	ns := node.Namespace
	switch node.Type {
	case html.TextNode:
		return xml.EscapeText(out, []byte(node.Data))
	case html.CommentNode:
		safe := sanitizeXMLComment(node.Data)
		fmt.Fprintf(out, "<!--%s -->", safe)
		return nil
	case html.DoctypeNode:
		out.WriteString("<!DOCTYPE html>")
		return nil
	case html.ElementNode:
		fmt.Fprintf(out, "<%s", node.Data)
		needsNamespace := ns != parentNS || node.Data == "html"
		for _, attr := range node.Attr {
			if attr.Namespace == "" && attr.Key == "xmlns" {
				needsNamespace = false
			}
			name := attr.Key
			if attr.Namespace != "" {
				name = attr.Namespace + ":" + name
			}
			fmt.Fprintf(out, ` %s="%s"`, name, xmlText(attr.Val))
		}
		if needsNamespace {
			uri := xhtmlNS
			switch ns {
			case "svg":
				uri = "http://www.w3.org/2000/svg"
			case "math":
				uri = "http://www.w3.org/1998/Math/MathML"
			}
			fmt.Fprintf(out, ` xmlns="%s"`, uri)
		}
		if ns == "svg" && ns != parentNS {
			hasXLink := false
			for _, attr := range node.Attr {
				hasXLink = hasXLink || attr.Namespace == "xmlns" && attr.Key == "xlink"
			}
			if !hasXLink {
				out.WriteString(` xmlns:xlink="http://www.w3.org/1999/xlink"`)
			}
		}
		if node.FirstChild == nil && (ns != "" || htmlVoidElement(node.Data)) {
			out.WriteString("/>")
			return nil
		}
		out.WriteByte('>')
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if err := writeXHTMLNode(out, child, ns); err != nil {
			return err
		}
	}
	if node.Type == html.ElementNode {
		fmt.Fprintf(out, "</%s>", node.Data)
	}
	return nil
}

func sanitizeXMLComment(data string) string {
	safe := data
	for strings.Contains(safe, "--") {
		safe = strings.ReplaceAll(safe, "--", "- -")
	}
	if strings.HasSuffix(safe, "-") {
		safe += " "
	}
	return safe
}

func htmlVoidElement(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "keygen", "link", "meta", "param", "source", "track", "wbr":
		return true
	default:
		return false
	}
}
