package archive

import (
	"bytes"
	stdlzw "compress/lzw"
	"compress/zlib"
	"encoding/ascii85"
	"encoding/hex"
	"io"

	"golang.org/x/image/tiff/lzw"
)

func (d *pdfDocument) rawStream(obj pdfObject, indirect bool) (pdfDict, []byte, error) {
	dict, ok := obj.value.(pdfDict)
	if !ok || obj.stream <= 0 {
		return nil, nil, errPDFSyntax
	}
	length := dict["Length"]
	if indirect {
		var err error
		length, err = d.resolve(length)
		if err != nil {
			return nil, nil, err
		}
	}
	n, ok := pdfInt(length)
	if !ok || n < 0 || n > d.reader.size-obj.stream {
		return nil, nil, errPDFSyntax
	}
	if n > pdfMaxStream || n > d.reader.remaining {
		return nil, nil, ErrPageTooLarge
	}
	raw := make([]byte, n)
	if n != 0 {
		if _, err := d.reader.ReadAt(raw, obj.stream); err != nil {
			return nil, nil, err
		}
	}
	return dict, raw, nil
}

func (d *pdfDocument) streamBytes(obj pdfObject, indirect bool) ([]byte, error) {
	dict, raw, err := d.rawStream(obj, indirect)
	if err != nil {
		return nil, err
	}
	filters, params, err := d.streamFilters(dict, indirect)
	if err != nil {
		return nil, err
	}
	for i, filter := range filters {
		raw, err = pdfDecodeStream(raw, filter, params[i])
		if err != nil {
			return nil, err
		}
	}
	return raw, nil
}

func (d *pdfDocument) streamFilters(dict pdfDict, indirect bool) ([]pdfName, []pdfDict, error) {
	filter, params := dict["Filter"], dict["DecodeParms"]
	resolve := func(v any) (any, error) {
		if indirect {
			return d.resolve(v)
		}
		return v, nil
	}
	filter, err := resolve(filter)
	if err != nil {
		return nil, nil, err
	}
	if filter == nil {
		return nil, nil, nil
	}
	list, ok := filter.(pdfArray)
	if !ok {
		list = pdfArray{filter}
	}
	if len(list) > 8 {
		return nil, nil, errPDFSyntax
	}
	parameters := make([]pdfDict, len(list))
	params, err = resolve(params)
	if err != nil {
		return nil, nil, err
	}
	if params != nil {
		values, ok := params.(pdfArray)
		if !ok {
			values = pdfArray{params}
		}
		if len(values) != len(list) {
			return nil, nil, errPDFSyntax
		}
		for i, value := range values {
			value, err = resolve(value)
			if err != nil {
				return nil, nil, err
			}
			if value != nil {
				if parameters[i], ok = value.(pdfDict); !ok {
					return nil, nil, errPDFSyntax
				}
			}
		}
	}
	filters := make([]pdfName, len(list))
	for i, value := range list {
		value, err = resolve(value)
		if err != nil {
			return nil, nil, err
		}
		if filters[i], ok = value.(pdfName); !ok {
			return nil, nil, errPDFSyntax
		}
	}
	return filters, parameters, nil
}

func pdfParam(d pdfDict, key string, fallback int64) int64 {
	if v, exists := d[key]; exists {
		if n, ok := pdfInt(v); ok {
			return n
		}
		return -1
	}
	return fallback
}

func pdfDecodeStream(raw []byte, filter pdfName, params pdfDict) ([]byte, error) {
	var compressed io.ReadCloser
	switch filter {
	case "FlateDecode", "Fl":
		var err error
		compressed, err = zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
	case "LZWDecode", "LZW":
		// The TIFF-style reader changes code width one code early, like PDF's
		// default EarlyChange=1. Rare EarlyChange=0 streams use the standard LZW.
		switch pdfParam(params, "EarlyChange", 1) {
		case 1:
			compressed = lzw.NewReader(bytes.NewReader(raw), lzw.MSB, 8)
		case 0:
			compressed = stdlzw.NewReader(bytes.NewReader(raw), stdlzw.MSB, 8)
		default:
			return nil, errPDFSyntax
		}
	case "ASCII85Decode", "A85":
		encoded, _, ok := bytes.Cut(raw, []byte("~>"))
		if !ok {
			return nil, errPDFSyntax
		}
		return pdfReadLimited(ascii85.NewDecoder(bytes.NewReader(encoded)))
	case "ASCIIHexDecode", "AHx":
		encoded := make([]byte, 0, len(raw))
		for _, b := range raw {
			if b == '>' {
				break
			}
			if !pdfSpace(b) {
				encoded = append(encoded, b)
			}
		}
		if len(encoded)%2 == 1 {
			encoded = append(encoded, '0')
		}
		n, err := hex.Decode(encoded, encoded)
		return encoded[:n], err
	case "RunLengthDecode", "RL":
		return pdfRunLength(raw)
	default:
		return nil, errPDFSyntax
	}
	defer compressed.Close()
	data, err := pdfReadLimited(compressed)
	if err != nil {
		return nil, err
	}
	return pdfPredictor(data, params)
}

func pdfReadLimited(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, pdfMaxStream+1))
	if len(raw) > pdfMaxStream {
		return nil, ErrPageTooLarge
	}
	return raw, err
}

func pdfRunLength(raw []byte) ([]byte, error) {
	var out []byte
	for len(raw) > 0 {
		tag := int(raw[0])
		raw = raw[1:]
		if tag == 128 {
			return out, nil
		}
		if tag < 128 {
			n := tag + 1
			if n > len(raw) || len(out)+n > pdfMaxStream {
				return nil, errPDFSyntax
			}
			out = append(out, raw[:n]...)
			raw = raw[n:]
		} else {
			n := 257 - tag
			if len(raw) == 0 || len(out)+n > pdfMaxStream {
				return nil, errPDFSyntax
			}
			for range n {
				out = append(out, raw[0])
			}
			raw = raw[1:]
		}
	}
	return nil, errPDFSyntax
}

func pdfPredictorStride(columns, colors, bits int64) (stride, bpp int, ok bool) {
	if columns <= 0 || columns > pdfMaxStream || colors <= 0 || colors > 32 ||
		(bits != 1 && bits != 2 && bits != 4 && bits != 8 && bits != 16) {
		return 0, 0, false
	}
	stride64 := (columns*colors*bits + 7) / 8
	if stride64 <= 0 || stride64 > pdfMaxStream {
		return 0, 0, false
	}
	bpp = int((colors*bits + 7) / 8)
	stride = int(stride64)
	if bpp <= 0 || bpp > stride {
		return 0, 0, false
	}
	return stride, bpp, true
}

func pdfPredictor(data []byte, params pdfDict) ([]byte, error) {
	predictor := pdfParam(params, "Predictor", 1)
	if predictor == 1 {
		return data, nil
	}
	columns := pdfParam(params, "Columns", 1)
	colors := pdfParam(params, "Colors", 1)
	bits := pdfParam(params, "BitsPerComponent", 8)
	stride, bpp, ok := pdfPredictorStride(columns, colors, bits)
	if !ok {
		return nil, errPDFSyntax
	}
	switch {
	case predictor == 2 && bits == 8:
		if len(data)%stride != 0 {
			return nil, errPDFSyntax
		}
		for row := 0; row < len(data); row += stride {
			for col := bpp; col < stride; col++ {
				data[row+col] += data[row+col-bpp]
			}
		}
		return data, nil
	case predictor >= 10 && predictor <= 15:
		if len(data)%(stride+1) != 0 {
			return nil, errPDFSyntax
		}
		rows := len(data) / (stride + 1)
		for row := 0; row < rows; row++ {
			start := row * (stride + 1)
			filter := data[start]
			if filter > 4 {
				return nil, errPDFSyntax
			}
			line := data[row*stride : (row+1)*stride]
			copy(line, data[start+1:start+1+stride])
			for x := range line {
				var a, b, c byte
				if x >= bpp {
					a = line[x-bpp]
				}
				if row > 0 {
					b = data[(row-1)*stride+x]
					if x >= bpp {
						c = data[(row-1)*stride+x-bpp]
					}
				}
				switch filter {
				case 1:
					line[x] += a
				case 2:
					line[x] += b
				case 3:
					line[x] += byte((int(a) + int(b)) / 2)
				case 4:
					line[x] += pdfPaeth(a, b, c)
				}
			}
		}
		return data[:rows*stride], nil
	default:
		return nil, errPDFSyntax
	}
}

func pdfPaeth(a, b, c byte) byte {
	pa, pb, pc := pdfAbs(int(b)-int(c)), pdfAbs(int(a)-int(c)), pdfAbs(int(a)+int(b)-2*int(c))
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func pdfAbs(v int) int {
	return max(v, -v)
}
