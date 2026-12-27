package archive

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	pdfMaxObjects  = 500_000
	pdfMaxPages    = 50_000
	pdfMaxStream   = 64 << 20
	pdfParseBudget = 96 << 20
)

var errPDFSyntax = errors.New("unsupported or malformed PDF structure")

type pdfRef struct {
	number, generation int
}

type pdfName string
type pdfWord string
type pdfString string
type pdfDict map[string]any
type pdfArray []any

// The same byte and call limits apply to metadata reads and to PDFium's callbacks.
type pdfReader struct {
	ctx             context.Context
	source          io.ReaderAt
	size, remaining int64
	calls           int
	err             error
}

func (r *pdfReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		r.err = err
		return 0, err
	}
	if off < 0 || off > r.size || int64(len(p)) > r.size-off {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining || r.calls >= 1_000_000 {
		r.err = fmt.Errorf("%w: PDF read budget exhausted", ErrPageTooLarge)
		return 0, r.err
	}
	r.remaining -= int64(len(p))
	r.calls++
	n, err := r.source.ReadAt(p, off)
	if n != len(p) {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		if r.err == nil {
			r.err = err
		}
	} else if err != nil && !errors.Is(err, io.EOF) {
		if r.err == nil {
			r.err = err
		}
	}
	return n, err
}

type pdfLexer struct {
	r       *bufio.Reader
	offset  int64
	tokens  int
	pending []string
}

func newPDFLexer(r io.Reader, offset int64) *pdfLexer {
	return &pdfLexer{r: bufio.NewReaderSize(r, 512), offset: offset}
}

func pdfSpace(b byte) bool {
	return b == 0 || b == 9 || b == 10 || b == 12 || b == 13 || b == 32
}

func pdfDelimiter(b byte) bool {
	return pdfSpace(b) || strings.ContainsRune("()<>[]{}/%", rune(b))
}

func (l *pdfLexer) read() (byte, error) {
	b, err := l.r.ReadByte()
	if err == nil {
		l.offset++
	}
	return b, err
}

func (l *pdfLexer) token() (string, error) {
	if n := len(l.pending); n > 0 {
		t := l.pending[n-1]
		l.pending = l.pending[:n-1]
		return t, nil
	}
	l.tokens++
	if l.tokens > 4_000_000 {
		return "", errPDFSyntax
	}
	var b byte
	for {
		var err error
		b, err = l.read()
		if err != nil {
			return "", err
		}
		if b == '%' {
			for b != '\r' && b != '\n' {
				b, err = l.read()
				if err != nil {
					return "", err
				}
			}
		}
		if !pdfSpace(b) {
			break
		}
	}

	switch b {
	case '[', ']', ')':
		return string(b), nil
	case '<', '>':
		if p, _ := l.r.Peek(1); len(p) == 1 && p[0] == b {
			_, _ = l.read()
			return string([]byte{b, b}), nil
		}
		if b == '>' {
			return "", errPDFSyntax
		}
		var raw []byte
		for i := 0; i < 1<<20; i++ {
			c, err := l.read()
			if err != nil {
				return "", err
			}
			if c == '>' {
				if len(raw)%2 == 1 {
					raw = append(raw, '0')
				}
				return "<" + string(raw), nil
			}
			if !pdfSpace(c) {
				raw = append(raw, c)
			}
		}
		return "", errPDFSyntax
	case '(':
		return l.literal()
	}

	var data = []byte{b}
	for len(data) < 4096 {
		p, err := l.r.Peek(1)
		if err != nil || pdfDelimiter(p[0]) {
			return string(data), nil
		}
		c, _ := l.read()
		data = append(data, c)
	}
	return "", errPDFSyntax
}

func (l *pdfLexer) literal() (string, error) {
	data := []byte{'('}
	depth := 1
	for i := 0; i < 1<<20; i++ {
		b, err := l.read()
		if err != nil {
			return "", err
		}
		switch b {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return string(data), nil
			}
		case '\\':
			b, err = l.read()
			if err != nil {
				return "", err
			}
			switch b {
			case '\n', '\r':
				if b == '\r' {
					if p, _ := l.r.Peek(1); len(p) == 1 && p[0] == '\n' {
						_, _ = l.read()
					}
				}
				continue
			case 'n':
				b = '\n'
			case 'r':
				b = '\r'
			case 't':
				b = '\t'
			case 'b':
				b = '\b'
			case 'f':
				b = '\f'
			default:
				if b >= '0' && b <= '7' {
					b -= '0'
					for j := 0; j < 2; j++ {
						p, _ := l.r.Peek(1)
						if len(p) == 0 || p[0] < '0' || p[0] > '7' {
							break
						}
						c, _ := l.read()
						b = b*8 + c - '0'
					}
				}
			}
		}
		data = append(data, b)
	}
	return "", errPDFSyntax
}

func pdfDecodeName(s string) pdfName {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i+2 < len(s) {
			if c, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(c))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return pdfName(b.String())
}

func (l *pdfLexer) value(depth int) (any, error) {
	t, err := l.token()
	if err != nil {
		return nil, err
	}
	return l.parse(t, depth)
}

func (l *pdfLexer) parse(t string, depth int) (any, error) {
	if depth > 48 {
		return nil, errPDFSyntax
	}
	switch t {
	case "<<":
		d := make(pdfDict)
		for len(d) < 4096 {
			key, err := l.token()
			if err != nil {
				return nil, err
			}
			if key == ">>" {
				return d, nil
			}
			if !strings.HasPrefix(key, "/") {
				return nil, errPDFSyntax
			}
			v, err := l.value(depth + 1)
			if err != nil {
				return nil, err
			}
			d[string(pdfDecodeName(key[1:]))] = v
		}
		return nil, errPDFSyntax
	case "[":
		var a pdfArray
		for len(a) < 2*pdfMaxObjects {
			t, err := l.token()
			if err != nil {
				return nil, err
			}
			if t == "]" {
				return a, nil
			}
			v, err := l.parse(t, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		return nil, errPDFSyntax
	case "null":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	switch t[0] {
	case '/':
		return pdfDecodeName(t[1:]), nil
	case '(':
		return pdfString(t[1:]), nil
	case '<':
		b := make([]byte, len(t[1:])/2)
		for i := range b {
			n, err := strconv.ParseUint(t[1+2*i:3+2*i], 16, 8)
			if err != nil {
				return nil, errPDFSyntax
			}
			b[i] = byte(n)
		}
		return pdfString(b), nil
	}
	if n, err := strconv.ParseInt(t, 10, 64); err == nil {
		next, err := l.token()
		if err == nil {
			if gen, err := strconv.Atoi(next); err == nil && gen >= 0 && gen <= 65535 {
				last, err := l.token()
				if err == nil {
					if last == "R" && n > 0 && n <= 2147483647 {
						return pdfRef{int(n), gen}, nil
					}
					l.pending = append(l.pending, last)
				} else if !errors.Is(err, io.EOF) {
					return nil, err
				}
			}
			l.pending = append(l.pending, next)
		} else if !errors.Is(err, io.EOF) {
			return nil, err
		}
		return n, nil
	}
	if strings.Contains(t, ".") && !strings.ContainsAny(t, "eE") {
		if n, err := strconv.ParseFloat(t, 64); err == nil {
			return n, nil
		}
	}
	return pdfWord(t), nil
}

func pdfInt(v any) (int64, bool) {
	n, ok := v.(int64)
	return n, ok
}

func pdfNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

func pdfNameIs(v any, name pdfName) bool {
	n, ok := v.(pdfName)
	return ok && n == name
}
