package archive

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
)

type pdfLocation struct {
	kind   byte
	offset int64
	aux    int // generation for a direct object, ordinal for a compressed one
}

type pdfObject struct {
	value  any
	stream int64
}

type pdfObjectStream struct {
	data           []byte
	names, offsets []int
}

type pdfDocument struct {
	reader            *pdfReader
	xref              map[int]pdfLocation
	root              pdfRef
	encrypted         bool
	startXref         int64
	objects           map[pdfRef]pdfObject
	loading           map[pdfRef]bool
	objectStreams     map[int]pdfObjectStream
	objectStreamBytes int
}

func openPDF(reader *pdfReader) (*pdfDocument, error) {
	doc := &pdfDocument{
		reader: reader, xref: make(map[int]pdfLocation), objects: make(map[pdfRef]pdfObject),
		loading: make(map[pdfRef]bool), objectStreams: make(map[int]pdfObjectStream),
	}
	if err := doc.readXrefs(); err != nil {
		if reader.err != nil && (isTransportOrContextError(reader.err) || errors.Is(reader.err, ErrPageTooLarge)) {
			return nil, reader.err
		}
		if isTransportOrContextError(err) || errors.Is(err, ErrPageTooLarge) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: cross-reference: %w", ErrInvalidPDF, err)
	}
	return doc, nil
}

func (d *pdfDocument) readXrefs() error {
	// Search only the end of the file. A small first read avoids touching image
	// data adjacent to the trailer of a large document in the common case.
	for _, window := range []int64{2048, 16384, 65536} {
		tail := make([]byte, min(window, d.reader.size))
		if len(tail) == 0 {
			return errPDFSyntax
		}
		start := d.reader.size - int64(len(tail))
		if _, err := d.reader.ReadAt(tail, start); err != nil {
			return err
		}
		eof := bytes.LastIndex(tail, []byte("%%EOF"))
		if eof >= 0 {
			if xref := bytes.LastIndex(tail[:eof], []byte("startxref")); xref >= 0 {
				n, err := strconv.ParseInt(string(bytes.TrimSpace(tail[xref+9:eof])), 10, 64)
				if err != nil || n <= 0 || n >= start+int64(xref) {
					return errPDFSyntax
				}
				d.startXref = n
				break
			}
		}
		if start == 0 {
			break
		}
	}
	if d.startXref == 0 {
		return errPDFSyntax
	}
	visited := make(map[int64]bool)
	entriesLeft := 2 * pdfMaxObjects
	for offset := d.startXref; offset > 0; {
		if visited[offset] || len(visited) >= 128 {
			return errPDFSyntax
		}
		visited[offset] = true
		revision := make(map[int]pdfLocation)
		trailer, err := d.readXref(offset, revision, &entriesLeft)
		if err != nil {
			return err
		}
		var hybrid pdfDict
		if extra, exists := trailer["XRefStm"]; exists {
			pos, ok := pdfInt(extra)
			if !ok || pos <= 0 || pos >= d.reader.size || visited[pos] {
				return errPDFSyntax
			}
			visited[pos] = true
			hybrid, err = d.readXrefStream(pos, revision, &entriesLeft)
			if err != nil {
				return err
			}
		}
		for object, loc := range revision {
			if _, exists := d.xref[object]; !exists {
				d.xref[object] = loc
			}
		}
		if len(d.xref) > pdfMaxObjects {
			return errPDFSyntax
		}
		if d.root.number == 0 {
			d.root, _ = trailer["Root"].(pdfRef)
			if d.root.number == 0 {
				d.root, _ = hybrid["Root"].(pdfRef)
			}
		}
		d.encrypted = d.encrypted || trailer["Encrypt"] != nil || hybrid["Encrypt"] != nil
		prev, exists := trailer["Prev"]
		if !exists {
			break
		}
		var ok bool
		offset, ok = pdfInt(prev)
		if !ok || offset < 0 || offset >= d.reader.size {
			return errPDFSyntax
		}
	}
	if d.root.number == 0 {
		return errPDFSyntax
	}
	return nil
}

func (d *pdfDocument) lexerAt(offset, limit int64) *pdfLexer {
	return newPDFLexer(io.NewSectionReader(d.reader, offset, min(limit, d.reader.size-offset)), offset)
}

func (d *pdfDocument) readXref(offset int64, entries map[int]pdfLocation, left *int) (pdfDict, error) {
	l := d.lexerAt(offset, 32<<20)
	first, err := l.token()
	if err != nil {
		return nil, err
	}
	if first != "xref" {
		return d.readXrefStream(offset, entries, left)
	}
	for {
		start, err := l.token()
		if err != nil {
			return nil, err
		}
		if start == "trailer" {
			v, err := l.value(0)
			dict, ok := v.(pdfDict)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, errPDFSyntax
			}
			return dict, nil
		}
		first, err := strconv.Atoi(start)
		if err != nil {
			return nil, errPDFSyntax
		}
		count, err := pdfTokenInt(l)
		if err != nil || !pdfXrefRange(int64(first), count, left) {
			return nil, errPDFSyntax
		}
		for i := 0; i < int(count); i++ {
			at, err1 := pdfTokenInt(l)
			gen, err2 := pdfTokenInt(l)
			status, err3 := l.token()
			if err1 != nil || err2 != nil || err3 != nil || at < 0 || gen < 0 || gen > 65535 {
				return nil, errPDFSyntax
			}
			switch status {
			case "f":
				entries[first+i] = pdfLocation{}
			case "n":
				if at <= 0 || at >= d.reader.size {
					return nil, errPDFSyntax
				}
				entries[first+i] = pdfLocation{1, at, int(gen)}
			default:
				return nil, errPDFSyntax
			}
		}
	}
}

func pdfTokenInt(l *pdfLexer) (int64, error) {
	t, err := l.token()
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(t, 10, 64)
}

func pdfXrefRange(first, count int64, left *int) bool {
	if first < 0 || first > 2147483647 || count < 0 || count > int64(*left) || first+count > 2147483648 {
		return false
	}
	*left -= int(count)
	return true
}

func (d *pdfDocument) readXrefStream(offset int64, entries map[int]pdfLocation, left *int) (pdfDict, error) {
	_, obj, err := d.indirect(offset)
	if err != nil {
		return nil, err
	}
	dict, ok := obj.value.(pdfDict)
	if !ok || !pdfNameIs(dict["Type"], "XRef") {
		return nil, errPDFSyntax
	}
	w, ok := dict["W"].(pdfArray)
	if !ok || len(w) != 3 {
		return nil, errPDFSyntax
	}
	var widths [3]int
	stride := 0
	for i, v := range w {
		n, ok := pdfInt(v)
		if !ok || n < 0 || n > 8 {
			return nil, errPDFSyntax
		}
		widths[i] = int(n)
		stride += int(n)
	}
	size, ok := pdfInt(dict["Size"])
	if !ok || size <= 0 || size > 2147483648 || stride == 0 {
		return nil, errPDFSyntax
	}
	spans := pdfArray{int64(0), size}
	if v, exists := dict["Index"]; exists {
		spans, ok = v.(pdfArray)
		if !ok || len(spans)%2 != 0 {
			return nil, errPDFSyntax
		}
	}
	total := 0
	for i := 0; i < len(spans); i += 2 {
		first, firstOK := pdfInt(spans[i])
		count, countOK := pdfInt(spans[i+1])
		if !firstOK || !countOK || !pdfXrefRange(first, count, left) || first+count > size {
			return nil, errPDFSyntax
		}
		total += int(count)
	}
	raw, err := d.streamBytes(obj, false)
	if err != nil {
		return nil, err
	}
	if len(raw) != total*stride {
		return nil, errPDFSyntax
	}
	pos := 0
	for i := 0; i < len(spans); i += 2 {
		first, _ := pdfInt(spans[i])
		count, _ := pdfInt(spans[i+1])
		for j := 0; j < int(count); j++ {
			var row [3]uint64
			if widths[0] == 0 {
				row[0] = 1
			}
			for col, width := range widths {
				for range width {
					row[col] = row[col]<<8 | uint64(raw[pos])
					pos++
				}
			}
			loc := pdfLocation{}
			switch row[0] {
			case 1:
				if row[1] == 0 || row[1] >= uint64(d.reader.size) || row[2] > 65535 {
					return nil, errPDFSyntax
				}
				loc = pdfLocation{1, int64(row[1]), int(row[2])}
			case 2:
				if row[1] == 0 || row[1] > 2147483647 || row[2] >= pdfMaxObjects {
					return nil, errPDFSyntax
				}
				loc = pdfLocation{2, int64(row[1]), int(row[2])}
			}
			entries[int(first)+j] = loc
		}
	}
	return dict, nil
}

func (d *pdfDocument) indirect(offset int64) (pdfRef, pdfObject, error) {
	l := d.lexerAt(offset, 1<<20)
	number, err1 := pdfTokenInt(l)
	gen, err2 := pdfTokenInt(l)
	tag, err3 := l.token()
	if err1 != nil || err2 != nil || err3 != nil || number <= 0 || number > 2147483647 || gen < 0 || gen > 65535 || tag != "obj" {
		return pdfRef{}, pdfObject{}, errPDFSyntax
	}
	value, err := l.value(0)
	if err != nil {
		return pdfRef{}, pdfObject{}, err
	}
	obj := pdfObject{value: value}
	tag, err = l.token()
	if err != nil {
		return pdfRef{}, pdfObject{}, err
	}
	if tag == "stream" {
		if _, ok := value.(pdfDict); !ok {
			return pdfRef{}, pdfObject{}, errPDFSyntax
		}
		b, err := l.read()
		for err == nil && (b == ' ' || b == '\t') {
			b, err = l.read()
		}
		if b == '\r' {
			if p, _ := l.r.Peek(1); len(p) == 1 && p[0] == '\n' {
				_, _ = l.read()
			}
		} else if err != nil || b != '\n' {
			return pdfRef{}, pdfObject{}, errPDFSyntax
		}
		obj.stream = l.offset
	} else if tag != "endobj" {
		return pdfRef{}, pdfObject{}, errPDFSyntax
	}
	return pdfRef{int(number), int(gen)}, obj, nil
}

func (d *pdfDocument) object(ref pdfRef) (pdfObject, error) {
	if obj, ok := d.objects[ref]; ok {
		return obj, nil
	}
	if len(d.loading) >= 48 || d.loading[ref] {
		return pdfObject{}, errPDFSyntax
	}
	d.loading[ref] = true
	defer delete(d.loading, ref)
	loc := d.xref[ref.number]
	var obj pdfObject
	var err error
	switch {
	case loc.kind == 1 && loc.aux == ref.generation:
		var found pdfRef
		found, obj, err = d.indirect(loc.offset)
		if err == nil && found != ref {
			err = errPDFSyntax
		}
	case loc.kind == 2 && ref.generation == 0:
		stream, ok := d.objectStreams[int(loc.offset)]
		if !ok {
			stream, err = d.readObjectStream(int(loc.offset))
			if err != nil {
				return obj, err
			}
		}
		if loc.aux >= len(stream.names) || stream.names[loc.aux] != ref.number {
			return obj, errPDFSyntax
		}
		l := newPDFLexer(bytes.NewReader(stream.data[stream.offsets[loc.aux]:stream.offsets[loc.aux+1]]), 0)
		obj.value, err = l.value(0)
	default:
		return obj, errPDFSyntax
	}
	if err == nil {
		d.objects[ref] = obj
	}
	return obj, err
}

func (d *pdfDocument) readObjectStream(number int) (pdfObjectStream, error) {
	obj, err := d.object(pdfRef{number, 0})
	if err != nil {
		return pdfObjectStream{}, err
	}
	dict, ok := obj.value.(pdfDict)
	if !ok || !pdfNameIs(dict["Type"], "ObjStm") {
		return pdfObjectStream{}, errPDFSyntax
	}
	count, countOK := pdfInt(dict["N"])
	first, firstOK := pdfInt(dict["First"])
	if !countOK || !firstOK || count <= 0 || count > pdfMaxObjects || first <= 0 {
		return pdfObjectStream{}, errPDFSyntax
	}
	raw, err := d.streamBytes(obj, true)
	if err != nil {
		return pdfObjectStream{}, err
	}
	d.objectStreamBytes += len(raw)
	if first >= int64(len(raw)) || d.objectStreamBytes > pdfParseBudget {
		return pdfObjectStream{}, errPDFSyntax
	}
	header := newPDFLexer(bytes.NewReader(raw[:first]), 0)
	names := make([]int, count)
	offsets := make([]int, count+1)
	offsets[count] = len(raw)
	for i := range names {
		n, err1 := pdfTokenInt(header)
		at, err2 := pdfTokenInt(header)
		if err1 != nil || err2 != nil || n <= 0 || n > 2147483647 || at < 0 || at >= int64(len(raw))-first {
			return pdfObjectStream{}, errPDFSyntax
		}
		names[i], offsets[i] = int(n), int(first+at)
		if i > 0 && offsets[i] <= offsets[i-1] {
			return pdfObjectStream{}, errPDFSyntax
		}
	}
	stream := pdfObjectStream{data: raw, names: names, offsets: offsets}
	d.objectStreams[number] = stream
	return stream, nil
}

func (d *pdfDocument) resolve(v any) (any, error) {
	for i := 0; i < 16; i++ {
		ref, ok := v.(pdfRef)
		if !ok {
			return v, nil
		}
		obj, err := d.object(ref)
		if err != nil {
			return nil, err
		}
		v = obj.value
	}
	return nil, errPDFSyntax
}

func (d *pdfDocument) dictionary(v any) (pdfDict, error) {
	v, err := d.resolve(v)
	if err != nil {
		return nil, err
	}
	dict, ok := v.(pdfDict)
	if !ok {
		return nil, errPDFSyntax
	}
	return dict, nil
}
