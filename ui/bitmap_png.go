package ui

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"

	"github.com/egoist/mygo/internal/scene"
)

// Keep malformed dimensions from turning a thumbnail request into an
// unbounded allocation. The normal thumbnail output is much smaller than this
// limit, and the fallback decoder remains available for formats that do not
// use this path.
const maxStreamPNGAllocation = 256 << 20

type streamPNGHeader struct {
	w, h      int
	depth     uint8
	colorType uint8
	interlace uint8
}

type streamPNGPaletteEntry struct {
	r, g, b, a uint8
	nrgba      bool
}

type streamPNG struct {
	header      streamPNGHeader
	palette     []streamPNGPaletteEntry
	transparent [6]byte
	hasTRNS     bool
	idat        [][]byte
}

type streamPNGIDATReader struct {
	chunks [][]byte
	chunk  int
	offset int
}

func (r *streamPNGIDATReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	read := 0
	for len(p) > 0 && r.chunk < len(r.chunks) {
		chunk := r.chunks[r.chunk]
		if r.offset == len(chunk) {
			r.chunk++
			r.offset = 0
			continue
		}
		n := copy(p, chunk[r.offset:])
		r.offset += n
		read += n
		p = p[n:]
	}
	if read != 0 {
		return read, nil
	}
	return 0, io.EOF
}

func (r *streamPNGIDATReader) ReadByte() (byte, error) {
	for r.chunk < len(r.chunks) {
		chunk := r.chunks[r.chunk]
		if r.offset == len(chunk) {
			r.chunk++
			r.offset = 0
			continue
		}
		b := chunk[r.offset]
		r.offset++
		return b, nil
	}
	return 0, io.EOF
}

func (r *streamPNGIDATReader) remaining() int {
	remaining := 0
	if r.chunk < len(r.chunks) {
		remaining += len(r.chunks[r.chunk]) - r.offset
		for _, chunk := range r.chunks[r.chunk+1:] {
			remaining += len(chunk)
		}
	}
	return remaining
}

// decodeBitmapScaledPNG reports handled=false for valid PNGs whose features
// intentionally use image/png's existing decoder.
func decodeBitmapScaledPNG(data []byte, maxSide int) (img *scene.Image, handled bool, err error) {
	header, ok, err := parseStreamPNGHeader(data)
	if !ok {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	if maxSide <= 0 || (header.w <= maxSide && header.h <= maxSide) {
		return nil, false, nil
	}
	if header.interlace != 0 || header.depth != 8 && header.depth != 16 ||
		(header.colorType != 0 && header.colorType != 2 && header.colorType != 3 && header.colorType != 4 && header.colorType != 6) ||
		header.colorType == 3 && header.depth != 8 {
		return nil, false, nil
	}
	p, err := parseStreamPNG(data, header)
	if err != nil {
		return nil, true, err
	}
	img, err = p.decode(maxSide)
	return img, true, err
}

func parseStreamPNGHeader(data []byte) (streamPNGHeader, bool, error) {
	var header streamPNGHeader
	if len(data) < len(pngSignature) || !bytes.Equal(data[:len(pngSignature)], pngSignature) {
		return header, false, nil
	}
	if len(data) < len(pngSignature)+12 {
		return header, true, io.ErrUnexpectedEOF
	}
	off := len(pngSignature)
	length := binary.BigEndian.Uint32(data[off : off+4])
	if length != 13 {
		return header, true, fmt.Errorf("png: invalid IHDR length %d", length)
	}
	if string(data[off+4:off+8]) != "IHDR" {
		return header, true, fmt.Errorf("png: IHDR must be first chunk")
	}
	payloadEnd := off + 8 + int(length)
	if payloadEnd < off || payloadEnd+4 > len(data) {
		return header, true, io.ErrUnexpectedEOF
	}
	payload := data[off+8 : payloadEnd]
	if !validPNGCRC(data[off+4:off+8], payload, data[payloadEnd:payloadEnd+4]) {
		return header, true, fmt.Errorf("png: invalid checksum")
	}
	w, h := binary.BigEndian.Uint32(payload), binary.BigEndian.Uint32(payload[4:])
	if w == 0 || h == 0 || uint64(w) > uint64(maxInt()) || uint64(h) > uint64(maxInt()) {
		return header, true, fmt.Errorf("png: invalid dimensions %d×%d", w, h)
	}
	if payload[10] != 0 {
		return header, true, fmt.Errorf("png: unsupported compression method")
	}
	if payload[11] != 0 {
		return header, true, fmt.Errorf("png: unsupported filter method")
	}
	if payload[12] != 0 && payload[12] != 1 {
		return header, true, fmt.Errorf("png: invalid interlace method")
	}
	header = streamPNGHeader{w: int(w), h: int(h), depth: payload[8], colorType: payload[9], interlace: payload[12]}
	return header, true, nil
}

func parseStreamPNG(data []byte, header streamPNGHeader) (streamPNG, error) {
	p := streamPNG{header: header}
	off := len(pngSignature)
	seenIHDR, seenPLTE, seenTRNS, seenIDAT, endedIDAT, seenIEND := false, false, false, false, false, false
	for off < len(data) {
		if len(data)-off < 12 {
			return p, io.ErrUnexpectedEOF
		}
		length := binary.BigEndian.Uint32(data[off : off+4])
		if uint64(length) > uint64(len(data)-off-12) {
			return p, io.ErrUnexpectedEOF
		}
		if length > uint32(maxInt()) {
			return p, fmt.Errorf("png: chunk length overflow")
		}
		chunkType := data[off+4 : off+8]
		payloadStart := off + 8
		payloadEnd := payloadStart + int(length)
		crcEnd := payloadEnd + 4
		payload := data[payloadStart:payloadEnd]
		if !validPNGCRC(chunkType, payload, data[payloadEnd:crcEnd]) {
			return p, fmt.Errorf("png: invalid checksum")
		}
		off = crcEnd

		switch string(chunkType) {
		case "IHDR":
			if seenIHDR || len(payload) != 13 || binary.BigEndian.Uint32(payload) != uint32(header.w) || binary.BigEndian.Uint32(payload[4:]) != uint32(header.h) || payload[8] != header.depth || payload[9] != header.colorType || payload[12] != header.interlace {
				return p, fmt.Errorf("png: invalid IHDR")
			}
			seenIHDR = true
		case "PLTE":
			if seenTRNS || seenIDAT || seenPLTE || (header.colorType != 2 && header.colorType != 3 && header.colorType != 6) || len(payload) == 0 || len(payload)%3 != 0 || len(payload) > 3*256 {
				return p, fmt.Errorf("png: invalid PLTE")
			}
			if len(payload)/3 > 1<<header.depth {
				return p, fmt.Errorf("png: invalid PLTE length")
			}
			seenPLTE = true
			if header.colorType == 3 {
				p.palette = make([]streamPNGPaletteEntry, len(payload)/3)
				for i := range p.palette {
					p.palette[i] = streamPNGPaletteEntry{r: payload[3*i], g: payload[3*i+1], b: payload[3*i+2], a: 255}
				}
			}
		case "tRNS":
			if seenIDAT || seenTRNS || header.colorType == 4 || header.colorType == 6 {
				return p, fmt.Errorf("png: invalid tRNS")
			}
			switch header.colorType {
			case 0:
				if len(payload) != 2 {
					return p, fmt.Errorf("png: invalid tRNS length")
				}
			case 2:
				if len(payload) != 6 {
					return p, fmt.Errorf("png: invalid tRNS length")
				}
			case 3:
				if !seenPLTE || len(payload) > len(p.palette) {
					return p, fmt.Errorf("png: invalid tRNS length")
				}
			default:
				return p, fmt.Errorf("png: invalid tRNS")
			}
			copy(p.transparent[:], payload)
			p.hasTRNS = true
			if header.colorType == 3 {
				for i, a := range payload {
					p.palette[i].a, p.palette[i].nrgba = a, true
				}
			}
			seenTRNS = true
		case "IDAT":
			if endedIDAT || (header.colorType == 3 && !seenPLTE) {
				return p, fmt.Errorf("png: IDAT out of order")
			}
			seenIDAT = true
			p.idat = append(p.idat, payload)
		case "IEND":
			if !seenIDAT || len(payload) != 0 {
				return p, fmt.Errorf("png: invalid IEND")
			}
			seenIEND = true
		default:
			if chunkType[0]&0x20 == 0 {
				return p, fmt.Errorf("png: unknown critical chunk %q", chunkType)
			}
			if seenIDAT {
				endedIDAT = true
			}
		}
		if seenIDAT && string(chunkType) != "IDAT" && string(chunkType) != "IEND" {
			endedIDAT = true
		}
		if seenIEND {
			break
		}
	}
	if !seenIEND {
		return p, io.ErrUnexpectedEOF
	}
	if !seenIHDR {
		return p, fmt.Errorf("png: missing IHDR")
	}
	if header.colorType == 3 && !seenPLTE {
		return p, fmt.Errorf("png: missing PLTE")
	}
	if !seenIDAT {
		return p, fmt.Errorf("png: missing IDAT")
	}
	return p, nil
}

func validPNGCRC(kind, payload, got []byte) bool {
	if len(got) != 4 {
		return false
	}
	h := crc32.NewIEEE()
	_, _ = h.Write(kind)
	_, _ = h.Write(payload)
	return h.Sum32() == binary.BigEndian.Uint32(got)
}

func (p streamPNG) decode(maxSide int) (img *scene.Image, err error) {
	defer func() {
		if recover() != nil {
			img = nil
			err = fmt.Errorf("png: allocation too large")
		}
	}()
	w, h := scaledPNGDimensions(p.header.w, p.header.h, maxSide)
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("png: invalid scaled dimensions")
	}
	channels := 1
	switch p.header.colorType {
	case 2:
		channels = 3
	case 3:
		channels = 1
	case 4:
		channels = 2
	case 6:
		channels = 4
	}
	bitsPerPixel := channels * int(p.header.depth)
	rowBytes64 := (uint64(p.header.w)*uint64(bitsPerPixel) + 7) / 8
	if rowBytes64 > uint64(maxStreamPNGAllocation) || rowBytes64 > uint64(maxInt()) {
		return nil, fmt.Errorf("png: row allocation too large")
	}
	outputBytes, ok := checkedPNGBytes(w, h, 4)
	if !ok || outputBytes > maxStreamPNGAllocation {
		return nil, fmt.Errorf("png: output allocation too large")
	}
	auxBytes := (uint64(rowBytes64)+1)*2 + uint64(w)*4*8*2
	if auxBytes > uint64(maxStreamPNGAllocation) || uint64(outputBytes)+auxBytes > uint64(maxStreamPNGAllocation) {
		return nil, fmt.Errorf("png: total allocation too large")
	}
	rowBytes := int(rowBytes64)
	current := make([]byte, rowBytes+1)
	previous := make([]byte, rowBytes+1)
	horizontal := make([]uint64, 4*w)
	vertical := make([]uint64, 4*w)
	out := make([]byte, outputBytes)
	x0, x1 := make([]int, w), make([]int, w)
	for x := range w {
		x0[x] = pngBoxEnd(x, w, p.header.w)
		x1[x] = max(pngBoxEnd(x+1, w, p.header.w), x0[x]+1)
	}
	y0, y1 := 0, max(pngBoxEnd(1, h, p.header.h), 1)

	idatReader := &streamPNGIDATReader{chunks: p.idat}
	zr, err := zlib.NewReader(idatReader)
	if err != nil {
		return nil, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = zr.Close()
		}
	}()
	destY := 0
	for srcY := 0; srcY < p.header.h; srcY++ {
		if _, err := io.ReadFull(zr, current); err != nil {
			return nil, fmt.Errorf("png: not enough pixel data: %w", err)
		}
		if err := unfilterPNGRow(current[1:], previous[1:], current[0], bitsPerPixel/8); err != nil {
			return nil, err
		}
		for dx := 0; dx < w; dx++ {
			var sum [4]uint64
			for sx := x0[dx]; sx < x1[dx]; sx++ {
				px, err := p.pixel(current[1:], sx)
				if err != nil {
					return nil, err
				}
				for k := range sum {
					sum[k] += uint64(px[k])
				}
			}
			for k := range sum {
				horizontal[4*dx+k] = sum[k]
				vertical[4*dx+k] += sum[k]
			}
		}
		current, previous = previous, current
		if srcY+1 == y1 {
			ny := uint64(y1 - y0)
			for dx := 0; dx < w; dx++ {
				n := uint64(x1[dx]-x0[dx]) * ny
				for k := 0; k < 4; k++ {
					out[(destY*w+dx)*4+k] = byte((vertical[4*dx+k] + n/2) / n)
					vertical[4*dx+k] = 0
				}
			}
			for k := range horizontal {
				horizontal[k] = 0
			}
			destY++
			y0 = y1
			if destY < h {
				y1 = max(pngBoxEnd(destY+1, h, p.header.h), y0+1)
			}
		}
	}
	var extra [1]byte
	if n, readErr := zr.Read(extra[:]); n != 0 {
		return nil, fmt.Errorf("png: too much pixel data")
	} else if readErr != io.EOF {
		return nil, fmt.Errorf("png: invalid zlib stream: %w", readErr)
	}
	if err := zr.Close(); err != nil {
		closed = true
		return nil, fmt.Errorf("png: invalid zlib stream: %w", err)
	}
	closed = true
	if idatReader.remaining() != 0 {
		return nil, fmt.Errorf("png: trailing IDAT data")
	}
	if destY != h {
		return nil, fmt.Errorf("png: not enough pixel data")
	}
	return scene.NewImageRGBA(w, h, out), nil
}

func (p streamPNG) pixel(row []byte, x int) ([4]byte, error) {
	var out [4]byte
	switch p.header.colorType {
	case 0:
		if p.header.depth == 8 {
			y := row[x]
			a := uint8(255)
			if p.hasTRNS && y == p.transparent[1] {
				a = 0
			}
			out = [4]byte{premultiplyPNG8(y, a), premultiplyPNG8(y, a), premultiplyPNG8(y, a), a}
		} else {
			off := 2 * x
			y := binary.BigEndian.Uint16(row[off:])
			a := uint16(0xffff)
			if p.hasTRNS && y == binary.BigEndian.Uint16(p.transparent[:2]) {
				a = 0
			}
			out = [4]byte{premultiplyPNG16(y, a), premultiplyPNG16(y, a), premultiplyPNG16(y, a), byte(a >> 8)}
		}
	case 2:
		if p.header.depth == 8 {
			off := 3 * x
			r, g, b := row[off], row[off+1], row[off+2]
			a := uint8(255)
			if p.hasTRNS && r == p.transparent[1] && g == p.transparent[3] && b == p.transparent[5] {
				a = 0
			}
			out = [4]byte{premultiplyPNG8(r, a), premultiplyPNG8(g, a), premultiplyPNG8(b, a), a}
		} else {
			off := 6 * x
			r := binary.BigEndian.Uint16(row[off:])
			g := binary.BigEndian.Uint16(row[off+2:])
			b := binary.BigEndian.Uint16(row[off+4:])
			a := uint16(0xffff)
			if p.hasTRNS && r == binary.BigEndian.Uint16(p.transparent[:2]) && g == binary.BigEndian.Uint16(p.transparent[2:4]) && b == binary.BigEndian.Uint16(p.transparent[4:6]) {
				a = 0
			}
			out = [4]byte{premultiplyPNG16(r, a), premultiplyPNG16(g, a), premultiplyPNG16(b, a), byte(a >> 8)}
		}
	case 3:
		idx := row[x]
		if int(idx) >= len(p.palette) {
			return out, fmt.Errorf("png: invalid palette index %d", idx)
		}
		entry := p.palette[idx]
		if entry.nrgba {
			out = [4]byte{premultiplyPNG8(entry.r, entry.a), premultiplyPNG8(entry.g, entry.a), premultiplyPNG8(entry.b, entry.a), entry.a}
		} else {
			out = [4]byte{entry.r, entry.g, entry.b, 255}
		}
	case 4:
		if p.header.depth == 8 {
			off := 2 * x
			y, a := row[off], row[off+1]
			out = [4]byte{premultiplyPNG8(y, a), premultiplyPNG8(y, a), premultiplyPNG8(y, a), a}
		} else {
			off := 4 * x
			y, a := binary.BigEndian.Uint16(row[off:]), binary.BigEndian.Uint16(row[off+2:])
			out = [4]byte{premultiplyPNG16(y, a), premultiplyPNG16(y, a), premultiplyPNG16(y, a), byte(a >> 8)}
		}
	case 6:
		if p.header.depth == 8 {
			off := 4 * x
			r, g, b, a := row[off], row[off+1], row[off+2], row[off+3]
			out = [4]byte{premultiplyPNG8(r, a), premultiplyPNG8(g, a), premultiplyPNG8(b, a), a}
		} else {
			off := 8 * x
			r, g, b, a := binary.BigEndian.Uint16(row[off:]), binary.BigEndian.Uint16(row[off+2:]), binary.BigEndian.Uint16(row[off+4:]), binary.BigEndian.Uint16(row[off+6:])
			out = [4]byte{premultiplyPNG16(r, a), premultiplyPNG16(g, a), premultiplyPNG16(b, a), byte(a >> 8)}
		}
	}
	return out, nil
}

func unfilterPNGRow(row, previous []byte, filter byte, bpp int) error {
	switch filter {
	case 0:
	case 1:
		for i := bpp; i < len(row); i++ {
			row[i] += row[i-bpp]
		}
	case 2:
		for i := range row {
			row[i] += previous[i]
		}
	case 3:
		for i := 0; i < min(bpp, len(row)); i++ {
			row[i] += previous[i] / 2
		}
		for i := bpp; i < len(row); i++ {
			row[i] += byte((int(row[i-bpp]) + int(previous[i])) / 2)
		}
	case 4:
		for i := range row {
			left := byte(0)
			if i >= bpp {
				left = row[i-bpp]
			}
			up := previous[i]
			upLeft := byte(0)
			if i >= bpp {
				upLeft = previous[i-bpp]
			}
			row[i] += paethPNG(left, up, upLeft)
		}
	default:
		return fmt.Errorf("png: bad filter type %d", filter)
	}
	return nil
}

func paethPNG(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := absPNG(p-int(a)), absPNG(p-int(b)), absPNG(p-int(c))
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func premultiplyPNG8(c, a uint8) uint8 {
	v := uint32(c)
	v |= v << 8
	return uint8((v * uint32(a) / 255) >> 8)
}

func premultiplyPNG16(c, a uint16) uint8 {
	return uint8((uint32(c) * uint32(a) / 0xffff) >> 8)
}

func scaledPNGDimensions(srcW, srcH, maxSide int) (int, int) {
	if srcW > srcH {
		return maxSide, max(scaledPNGDimension(srcH, maxSide, srcW), 1)
	}
	return max(scaledPNGDimension(srcW, maxSide, srcH), 1), maxSide
}

func scaledPNGDimension(n, maxSide, d int) int {
	if n != 0 && uint64(n) > ^uint64(0)/uint64(maxSide) {
		return maxInt()
	}
	return int(uint64(n) * uint64(maxSide) / uint64(d))
}

func pngBoxEnd(index, destination, source int) int {
	return int(uint64(index) * uint64(source) / uint64(destination))
}

func checkedPNGBytes(w, h, channels int) (int, bool) {
	if w < 0 || h < 0 || channels < 0 || uint64(w) > uint64(maxInt()) || uint64(h) > uint64(maxInt()) {
		return 0, false
	}
	n := uint64(w) * uint64(h)
	if h != 0 && n/uint64(h) != uint64(w) {
		return 0, false
	}
	if channels != 0 && n > ^uint64(0)/uint64(channels) {
		return 0, false
	}
	n *= uint64(channels)
	if n > uint64(maxInt()) {
		return 0, false
	}
	return int(n), true
}

func maxInt() int { return int(^uint(0) >> 1) }

func absPNG(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
