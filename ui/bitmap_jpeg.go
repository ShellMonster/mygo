// Copyright 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains the zero-dependency baseline JPEG streaming decoder.
//
// JPEG is defined in ITU-T T.81: https://www.w3.org/Graphics/JPEG/itu-t81.pdf.
package ui

import (
	"bytes"
	"errors"
	"io"
	"strconv"

	"github.com/egoist/mygo/internal/scene"
)

var errJPEGStreamUnsupported = errors.New("jpeg: streaming decoder unsupported feature")

const maxStreamJPEGRowBytes = 64 << 20

// Keep malformed dimensions from turning a thumbnail request into an
// unbounded allocation. The normal thumbnail output is much smaller than this
// limit, and the fallback decoder remains available for formats that do not
// use this path.
const maxStreamJPEGAllocation = 256 << 20

// A jpegFormatError reports that the input is not a valid JPEG.
type jpegFormatError string

func (e jpegFormatError) Error() string { return "invalid JPEG format: " + string(e) }

// An jpegUnsupportedError reports that the input uses a valid but unimplemented JPEG feature.
type jpegUnsupportedError string

func (e jpegUnsupportedError) Error() string { return "unsupported JPEG feature: " + string(e) }

var errUnsupportedSubsamplingRatio = jpegUnsupportedError("luma/chroma subsampling ratio")

// Component specification, specified in section B.2.2.
type component struct {
	h       int   // Horizontal sampling factor.
	v       int   // Vertical sampling factor.
	c       uint8 // Component identifier.
	tq      uint8 // Quantization table destination selector.
	expandH int   // Horizontal expansion factor for non-standard subsampling.
	expandV int   // Vertical expansion factor for non-standard subsampling.
}

const (
	dcTable = 0
	acTable = 1
	maxTc   = 1
	maxTh   = 3
	maxTq   = 3

	maxComponents = 4
)

const (
	sof0Marker = 0xc0 // Start Of Frame (Baseline Sequential).
	sof1Marker = 0xc1 // Start Of Frame (Extended Sequential).
	sof2Marker = 0xc2 // Start Of Frame (Progressive).
	dhtMarker  = 0xc4 // Define Huffman Table.
	rst0Marker = 0xd0 // ReSTart (0).
	rst7Marker = 0xd7 // ReSTart (7).
	soiMarker  = 0xd8 // Start Of Image.
	eoiMarker  = 0xd9 // End Of Image.
	sosMarker  = 0xda // Start Of Scan.
	dqtMarker  = 0xdb // Define Quantization Table.
	driMarker  = 0xdd // Define Restart Interval.
	comMarker  = 0xfe // COMment.
	// "APPlication specific" markers aren't part of the JPEG spec per se,
	// but in practice, their use is described at
	// https://www.sno.phy.queensu.ca/~phil/exiftool/TagNames/JPEG.html
	app0Marker  = 0xe0
	app14Marker = 0xee
	app15Marker = 0xef
)

// See https://www.sno.phy.queensu.ca/~phil/exiftool/TagNames/JPEG.html#Adobe
const (
	adobeTransformUnknown = 0
	adobeTransformYCbCr   = 1
	adobeTransformYCbCrK  = 2
)

// unzig maps from the zig-zag ordering to the natural ordering. For example,
// unzig[3] is the column and row of the fourth element in zig-zag order. The
// value is 16, which means first column (16%8 == 0) and third row (16/8 == 2).
var unzig = [blockSize]int{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

// jpegBits holds the unprocessed jpegBits that have been taken from the byte-stream.
// The n least significant jpegBits of a form the unread jpegBits, to be read in MSB to
// LSB order.
type jpegBits struct {
	a uint32 // accumulator.
	m uint32 // mask. m==1<<(n-1) when n>0, with m==0 when n==0.
	n int32  // the number of unread jpegBits in a.
}

type jpegDecoder struct {
	r        io.Reader
	jpegBits jpegBits
	// bytes is a byte buffer, similar to a bufio.Reader, except that it
	// has to be able to unread more than 1 byte, due to byte stuffing.
	// Byte stuffing is specified in section F.1.2.3.
	bytes struct {
		// buf[i:j] are the buffered bytes read from the underlying
		// io.Reader that haven't yet been passed further on.
		buf  [4096]byte
		i, j int
		// nUnreadable is the number of bytes to back up i after
		// overshooting. It can be 0, 1 or 2.
		nUnreadable int
	}
	width, height int

	stream     *jpegStream
	currentMCU int

	// For non-standard subsampling ratios (flex mode).
	flex       bool // True if using non-standard subsampling that requires manual pixel expansion.
	maxH, maxV int  // Maximum horizontal and vertical sampling factors across all components.

	ri    int // Restart Interval.
	nComp int

	// As per section 4.5, there are four modes of operation (selected by the
	// SOF? markers): sequential DCT, progressive DCT, lossless and
	// hierarchical, although this implementation does not support the latter
	// two non-DCT modes. Sequential DCT is further split into baseline and
	// extended, as per section 4.11.
	baseline    bool
	progressive bool

	jfif                bool
	adobeTransformValid bool
	adobeTransform      uint8
	eobRun              uint16 // End-of-Band run, specified in section G.1.2.2.

	comp         [maxComponents]component
	progCoeffs   [maxComponents][]block // Saved state between progressive-mode scans.
	huff         [maxTc + 1][maxTh + 1]huffman
	quant        [maxTq + 1]block // Quantization tables, in zig-zag order.
	quantDefined [maxTq + 1]bool
	tmp          [2 * blockSize]byte
}

// fill fills up the d.bytes.buf buffer from the underlying io.Reader. It
// should only be called when there are no unread bytes in d.bytes.
func (d *jpegDecoder) fill() error {
	if d.bytes.i != d.bytes.j {
		panic("jpeg: fill called when unread bytes exist")
	}
	// Move the last 2 bytes to the start of the buffer, in case we need
	// to call unreadByteStuffedByte.
	if d.bytes.j > 2 {
		d.bytes.buf[0] = d.bytes.buf[d.bytes.j-2]
		d.bytes.buf[1] = d.bytes.buf[d.bytes.j-1]
		d.bytes.i, d.bytes.j = 2, 2
	}
	// Fill in the rest of the buffer.
	n, err := d.r.Read(d.bytes.buf[d.bytes.j:])
	d.bytes.j += n
	if n > 0 {
		return nil
	}
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// unreadByteStuffedByte undoes the most recent readByteStuffedByte call,
// giving a byte of data back from d.jpegBits to d.bytes. The Huffman look-up table
// requires at least 8 jpegBits for look-up, which means that Huffman decoding can
// sometimes overshoot and read one or two too many bytes. Two-byte overshoot
// can happen when expecting to read a 0xff 0x00 byte-stuffed byte.
func (d *jpegDecoder) unreadByteStuffedByte() {
	d.bytes.i -= d.bytes.nUnreadable
	d.bytes.nUnreadable = 0
	if d.jpegBits.n >= 8 {
		d.jpegBits.a >>= 8
		d.jpegBits.n -= 8
		d.jpegBits.m >>= 8
	}
}

// readByte returns the next byte, whether buffered or not buffered. It does
// not care about byte stuffing.
func (d *jpegDecoder) readByte() (x byte, err error) {
	for d.bytes.i == d.bytes.j {
		if err = d.fill(); err != nil {
			return 0, err
		}
	}
	x = d.bytes.buf[d.bytes.i]
	d.bytes.i++
	d.bytes.nUnreadable = 0
	return x, nil
}

// errMissingFF00 means that readByteStuffedByte encountered an 0xff byte (a
// marker byte) that wasn't the expected byte-stuffed sequence 0xff, 0x00.
var errMissingFF00 = jpegFormatError("missing 0xff00 sequence")

// readByteStuffedByte is like readByte but is for byte-stuffed Huffman data.
func (d *jpegDecoder) readByteStuffedByte() (x byte, err error) {
	// Take the fast path if d.bytes.buf contains at least two bytes.
	if d.bytes.i+2 <= d.bytes.j {
		x = d.bytes.buf[d.bytes.i]
		d.bytes.i++
		d.bytes.nUnreadable = 1
		if x != 0xff {
			return x, err
		}
		if d.bytes.buf[d.bytes.i] != 0x00 {
			return 0, errMissingFF00
		}
		d.bytes.i++
		d.bytes.nUnreadable = 2
		return 0xff, nil
	}

	d.bytes.nUnreadable = 0

	x, err = d.readByte()
	if err != nil {
		return 0, err
	}
	d.bytes.nUnreadable = 1
	if x != 0xff {
		return x, nil
	}

	x, err = d.readByte()
	if err != nil {
		return 0, err
	}
	d.bytes.nUnreadable = 2
	if x != 0x00 {
		return 0, errMissingFF00
	}
	return 0xff, nil
}

// readFull reads exactly len(p) bytes into p. It does not care about byte
// stuffing.
func (d *jpegDecoder) readFull(p []byte) error {
	// Unread the overshot bytes, if any.
	if d.bytes.nUnreadable != 0 {
		if d.jpegBits.n >= 8 {
			d.unreadByteStuffedByte()
		}
		d.bytes.nUnreadable = 0
	}

	for {
		n := copy(p, d.bytes.buf[d.bytes.i:d.bytes.j])
		p = p[n:]
		d.bytes.i += n
		if len(p) == 0 {
			break
		}
		if err := d.fill(); err != nil {
			return err
		}
	}
	return nil
}

// ignore ignores the next n bytes.
func (d *jpegDecoder) ignore(n int) error {
	// Unread the overshot bytes, if any.
	if d.bytes.nUnreadable != 0 {
		if d.jpegBits.n >= 8 {
			d.unreadByteStuffedByte()
		}
		d.bytes.nUnreadable = 0
	}

	for {
		m := d.bytes.j - d.bytes.i
		if m > n {
			m = n
		}
		d.bytes.i += m
		n -= m
		if n == 0 {
			break
		}
		if err := d.fill(); err != nil {
			return err
		}
	}
	return nil
}

// Specified in section B.2.2.
func (d *jpegDecoder) processSOF(n int) error {
	if n < 0 || n > len(d.tmp) {
		return jpegFormatError("SOF too long")
	}
	if d.nComp != 0 {
		return jpegFormatError("multiple SOF markers")
	}
	switch n {
	case 6 + 3*1: // Grayscale image.
		d.nComp = 1
	case 6 + 3*3: // YCbCr or RGB image.
		d.nComp = 3
	case 6 + 3*4: // YCbCrK or CMYK image.
		d.nComp = 4
	default:
		return jpegUnsupportedError("number of components")
	}
	if err := d.readFull(d.tmp[:n]); err != nil {
		return err
	}
	// We only support 8-bit precision.
	if d.tmp[0] != 8 {
		return jpegUnsupportedError("precision")
	}
	d.height = int(d.tmp[1])<<8 + int(d.tmp[2])
	d.width = int(d.tmp[3])<<8 + int(d.tmp[4])
	if d.width <= 0 || d.height <= 0 {
		return jpegFormatError("invalid dimensions")
	}
	if int(d.tmp[5]) != d.nComp {
		return jpegFormatError("SOF has wrong length")
	}

	for i := 0; i < d.nComp; i++ {
		d.comp[i].c = d.tmp[6+3*i]
		// Section B.2.2 states that "the value of C_i shall be different from
		// the values of C_1 through C_(i-1)".
		for j := 0; j < i; j++ {
			if d.comp[i].c == d.comp[j].c {
				return jpegFormatError("repeated component identifier")
			}
		}

		d.comp[i].tq = d.tmp[8+3*i]
		if d.comp[i].tq > maxTq {
			return jpegFormatError("bad Tq value")
		}

		hv := d.tmp[7+3*i]
		h, v := int(hv>>4), int(hv&0x0f)
		if h < 1 || 4 < h || v < 1 || 4 < v {
			return jpegFormatError("luma/chroma subsampling ratio")
		}
		if h == 3 || v == 3 {
			return errUnsupportedSubsamplingRatio
		}
		switch d.nComp {
		case 1:
			// If a JPEG image has only one component, section A.2 says "this data
			// is non-interleaved by definition" and section A.2.2 says "[in this
			// case...] the order of data units within a scan shall be left-to-right
			// and top-to-bottom... regardless of the values of H_1 and V_1". Section
			// 4.8.2 also says "[for non-interleaved data], the MCU is defined to be
			// one data unit". Similarly, section A.1.1 explains that it is the ratio
			// of H_i to max_j(H_j) that matters, and similarly for V. For grayscale
			// images, H_1 is the maximum H_j for all components j, so that ratio is
			// always 1. The component's (h, v) is effectively always (1, 1): even if
			// the nominal (h, v) is (2, 1), a 20x5 image is encoded in three 8x8
			// MCUs, not two 16x8 MCUs.
			h, v = 1, 1

		case 3:
			// For YCbCr images, we support both standard subsampling ratios
			// (4:4:4, 4:4:0, 4:2:2, 4:2:0, 4:1:1, 4:1:0) and non-standard ratios
			// where components may have different sampling factors. The only
			// restriction is that each component's sampling factors must evenly
			// divide the maximum factors (validated after the loop).

		case 4:
			// For 4-component images (either CMYK or YCbCrK), we only support two
			// hv vectors: [0x11 0x11 0x11 0x11] and [0x22 0x11 0x11 0x22].
			// Theoretically, 4-component JPEG images could mix and match hv values
			// but in practice, those two combinations are the only ones in use,
			// and it simplifies the applyBlack code below if we can assume that:
			//	- for CMYK, the C and K channels have full samples, and if the M
			//	  and Y channels subsample, they subsample both horizontally and
			//	  vertically.
			//	- for YCbCrK, the Y and K channels have full samples.
			switch i {
			case 0:
				if hv != 0x11 && hv != 0x22 {
					return errUnsupportedSubsamplingRatio
				}
			case 1, 2:
				if hv != 0x11 {
					return errUnsupportedSubsamplingRatio
				}
			case 3:
				if d.comp[0].h != h || d.comp[0].v != v {
					return errUnsupportedSubsamplingRatio
				}
			}
		}

		d.maxH, d.maxV = max(d.maxH, h), max(d.maxV, v)
		d.comp[i].h = h
		d.comp[i].v = v
	}

	// For 3-component images, validate that maxH and maxV are evenly divisible
	// by each component's sampling factors.
	if d.nComp == 3 {
		for i := 0; i < 3; i++ {
			if d.maxH%d.comp[i].h != 0 || d.maxV%d.comp[i].v != 0 {
				return errUnsupportedSubsamplingRatio
			}
		}
	}

	// Compute expansion factors for each component.
	for i := 0; i < d.nComp; i++ {
		d.comp[i].expandH = d.maxH / d.comp[i].h
		d.comp[i].expandV = d.maxV / d.comp[i].v
	}

	return nil
}

// Specified in section B.2.4.1.
func (d *jpegDecoder) processDQT(n int) error {
loop:
	for n > 0 {
		n--
		x, err := d.readByte()
		if err != nil {
			return err
		}
		tq := x & 0x0f
		if tq > maxTq {
			return jpegFormatError("bad Tq value")
		}
		switch x >> 4 {
		default:
			return jpegFormatError("bad Pq value")
		case 0:
			if n < blockSize {
				break loop
			}
			n -= blockSize
			if err := d.readFull(d.tmp[:blockSize]); err != nil {
				return err
			}
			for i := range d.quant[tq] {
				d.quant[tq][i] = int32(d.tmp[i])
			}
			d.quantDefined[tq] = true
		case 1:
			if n < 2*blockSize {
				break loop
			}
			n -= 2 * blockSize
			if err := d.readFull(d.tmp[:2*blockSize]); err != nil {
				return err
			}
			for i := range d.quant[tq] {
				d.quant[tq][i] = int32(d.tmp[2*i])<<8 | int32(d.tmp[2*i+1])
			}
			d.quantDefined[tq] = true
		}
	}
	if n != 0 {
		return jpegFormatError("DQT has wrong length")
	}
	return nil
}

// Specified in section B.2.4.4.
func (d *jpegDecoder) processDRI(n int) error {
	if n != 2 {
		return jpegFormatError("DRI has wrong length")
	}
	if err := d.readFull(d.tmp[:2]); err != nil {
		return err
	}
	d.ri = int(d.tmp[0])<<8 + int(d.tmp[1])
	return nil
}

func (d *jpegDecoder) processApp0Marker(n int) error {
	if n < 5 {
		return d.ignore(n)
	}
	if err := d.readFull(d.tmp[:5]); err != nil {
		return err
	}
	n -= 5

	d.jfif = d.tmp[0] == 'J' && d.tmp[1] == 'F' && d.tmp[2] == 'I' && d.tmp[3] == 'F' && d.tmp[4] == '\x00'

	if n > 0 {
		return d.ignore(n)
	}
	return nil
}

func (d *jpegDecoder) processApp14Marker(n int) error {
	if n < 12 {
		return d.ignore(n)
	}
	if err := d.readFull(d.tmp[:12]); err != nil {
		return err
	}
	n -= 12

	if d.tmp[0] == 'A' && d.tmp[1] == 'd' && d.tmp[2] == 'o' && d.tmp[3] == 'b' && d.tmp[4] == 'e' {
		d.adobeTransformValid = true
		d.adobeTransform = d.tmp[11]
	}

	if n > 0 {
		return d.ignore(n)
	}
	return nil
}

// decode reads a JPEG image from r and returns it as an image.Image.
func (d *jpegDecoder) decode(r io.Reader, configOnly bool) error {
	d.r = r
	sawSOS := false

	// Check for the Start Of Image marker.
	if err := d.readFull(d.tmp[:2]); err != nil {
		return err
	}
	if d.tmp[0] != 0xff || d.tmp[1] != soiMarker {
		return jpegFormatError("missing SOI marker")
	}

	// Process the remaining segments until the End Of Image marker.
	for {
		err := d.readFull(d.tmp[:2])
		if err != nil {
			return err
		}
		for d.tmp[0] != 0xff {
			// Strictly speaking, this is a format error. However, libjpeg is
			// liberal in what it accepts. As of version 9, next_marker in
			// jdmarker.c treats this as a warning (JWRN_EXTRANEOUS_DATA) and
			// continues to decode the stream. Even before next_marker sees
			// extraneous data, jpeg_fill_bit_buffer in jdhuff.c reads as many
			// bytes as it can, possibly past the end of a scan's data. It
			// effectively puts back any markers that it overscanned (e.g. an
			// "\xff\xd9" EOI marker), but it does not put back non-marker data,
			// and thus it can silently ignore a small number of extraneous
			// non-marker bytes before next_marker has a chance to see them (and
			// print a warning).
			//
			// We are therefore also liberal in what we accept. Extraneous data
			// is silently ignored.
			//
			// This is similar to, but not exactly the same as, the restart
			// mechanism within a scan (the RST[0-7] markers).
			//
			// Note that extraneous 0xff bytes in e.g. SOS data are escaped as
			// "\xff\x00", and so are detected a little further down below.
			d.tmp[0] = d.tmp[1]
			d.tmp[1], err = d.readByte()
			if err != nil {
				return err
			}
		}
		marker := d.tmp[1]
		if marker == 0 {
			// Treat "\xff\x00" as extraneous data.
			continue
		}
		for marker == 0xff {
			// Section B.1.1.2 says, "Any marker may optionally be preceded by any
			// number of fill bytes, which are bytes assigned code X'FF'".
			marker, err = d.readByte()
			if err != nil {
				return err
			}
		}
		if marker == eoiMarker { // End Of Image.
			break
		}
		if rst0Marker <= marker && marker <= rst7Marker {
			// Figures B.2 and B.16 of the specification suggest that restart markers should
			// only occur between Entropy Coded Segments and not after the final ECS.
			// However, some encoders may generate incorrect JPEGs with a final restart
			// marker. That restart marker will be seen here instead of inside the processSOS
			// method, and is ignored as a harmless error. Restart markers have no extra data,
			// so we check for this before we read the 16-bit length of the segment.
			continue
		}

		// Read the 16-bit length of the segment. The value includes the 2 bytes for the
		// length itself, so we subtract 2 to get the number of remaining bytes.
		if err = d.readFull(d.tmp[:2]); err != nil {
			return err
		}
		n := int(d.tmp[0])<<8 + int(d.tmp[1]) - 2
		if n < 0 {
			return jpegFormatError("short segment length")
		}

		switch marker {
		case sof0Marker, sof1Marker, sof2Marker:
			d.baseline = marker == sof0Marker
			d.progressive = marker == sof2Marker
			err = d.processSOF(n)
			if configOnly && d.jfif {
				return err
			}
		case dhtMarker:
			if configOnly {
				err = d.ignore(n)
			} else {
				err = d.processDHT(n)
			}
		case dqtMarker:
			if configOnly {
				err = d.ignore(n)
			} else {
				err = d.processDQT(n)
			}
		case sosMarker:
			sawSOS = true
			if configOnly {
				return nil
			}
			err = d.processSOS(n)
		case driMarker:
			if configOnly {
				err = d.ignore(n)
			} else {
				err = d.processDRI(n)
			}
		case app0Marker:
			err = d.processApp0Marker(n)
		case app14Marker:
			err = d.processApp14Marker(n)
		default:
			if app0Marker <= marker && marker <= app15Marker || marker == comMarker {
				err = d.ignore(n)
			} else if marker < 0xc0 { // See Table B.1 "Marker code assignments".
				err = jpegFormatError("unknown marker")
			} else {
				err = jpegUnsupportedError("unknown marker")
			}
		}
		if err != nil {
			return err
		}
	}

	if d.stream == nil || d.nComp == 0 || !sawSOS {
		return jpegFormatError("missing SOS marker")
	}
	return nil
}

// makeImg allocates only the current MCU row and thumbnail accumulators.
func (d *jpegDecoder) makeImg(mxx, myy int) {
	if d.stream == nil {
		return
	}
	s := d.stream
	s.mcuWidth, s.mcuHeight, s.mcuRows = 8*d.maxH, 8*d.maxV, myy
	s.y = make([]byte, d.width*s.mcuHeight)
	if d.nComp == 3 {
		cw := (d.width + d.comp[1].expandH - 1) / d.comp[1].expandH
		ch := (s.mcuHeight + d.comp[1].expandV - 1) / d.comp[1].expandV
		s.cb, s.cr, s.cw, s.ch = make([]byte, cw*ch), make([]byte, cw*ch), cw, ch
	}
}

// Specified in section B.2.3.
func (d *jpegDecoder) processSOS(n int) error {
	if d.nComp == 0 {
		return jpegFormatError("missing SOF marker")
	}
	if n < 6 || n > len(d.tmp) || 4+2*d.nComp < n || n%2 != 0 {
		return jpegFormatError("SOS has wrong length")
	}
	if err := d.readFull(d.tmp[:n]); err != nil {
		return err
	}
	nComp := int(d.tmp[0])
	if nComp < 1 || nComp > maxComponents || n != 4+2*nComp {
		return jpegFormatError("SOS length inconsistent with number of components")
	}
	if d.stream != nil && nComp != d.nComp {
		return errJPEGStreamUnsupported
	}
	var scan [maxComponents]struct {
		compIndex uint8
		td        uint8 // DC table selector.
		ta        uint8 // AC table selector.
	}
	totalHV := 0
	for i := 0; i < nComp; i++ {
		cs := d.tmp[1+2*i] // Component selector.
		compIndex := -1
		for j, comp := range d.comp[:d.nComp] {
			if cs == comp.c {
				compIndex = j
			}
		}
		if compIndex < 0 {
			return jpegFormatError("unknown component selector")
		}
		scan[i].compIndex = uint8(compIndex)
		// Section B.2.3 states that "the value of Cs_j shall be different from
		// the values of Cs_1 through Cs_(j-1)". Since we have previously
		// verified that a frame's component identifiers (C_i values in section
		// B.2.2) are unique, it suffices to check that the implicit indexes
		// into d.comp are unique.
		for j := 0; j < i; j++ {
			if scan[i].compIndex == scan[j].compIndex {
				return jpegFormatError("repeated component selector")
			}
		}
		totalHV += d.comp[compIndex].h * d.comp[compIndex].v

		// The baseline t <= 1 restriction is specified in table B.3.
		scan[i].td = d.tmp[2+2*i] >> 4
		if t := scan[i].td; t > maxTh || (d.baseline && t > 1) {
			return jpegFormatError("bad Td value")
		}
		scan[i].ta = d.tmp[2+2*i] & 0x0f
		if t := scan[i].ta; t > maxTh || (d.baseline && t > 1) {
			return jpegFormatError("bad Ta value")
		}
	}
	// Section B.2.3 states that if there is more than one component then the
	// total H*V values in a scan must be <= 10.
	if d.nComp > 1 && totalHV > 10 {
		return jpegFormatError("total sampling factors too large")
	}
	if d.nComp == 3 && !d.streamYCbCr() {
		return errJPEGStreamUnsupported
	}
	for i := 0; i < d.nComp; i++ {
		if !d.quantDefined[d.comp[i].tq] {
			return jpegFormatError("quantization table not defined")
		}
	}

	// zigStart and zigEnd are the spectral selection bounds.
	// ah and al are the successive approximation high and low values.
	// The spec calls these values Ss, Se, Ah and Al.
	//
	// For progressive JPEGs, these are the two more-or-less independent
	// aspects of progression. Spectral selection progression is when not
	// all of a block's 64 DCT coefficients are transmitted in one pass.
	// For example, three passes could transmit coefficient 0 (the DC
	// component), coefficients 1-5, and coefficients 6-63, in zig-zag
	// order. Successive approximation is when not all of the jpegBits of a
	// band of coefficients are transmitted in one pass. For example,
	// three passes could transmit the 6 most significant jpegBits, followed
	// by the second-least significant bit, followed by the least
	// significant bit.
	//
	// For sequential JPEGs, these parameters are hard-coded to 0/63/0/0, as
	// per table B.3.
	zigStart, zigEnd, ah, al := int32(0), int32(blockSize-1), uint32(0), uint32(0)
	if d.progressive {
		zigStart = int32(d.tmp[1+2*nComp])
		zigEnd = int32(d.tmp[2+2*nComp])
		ah = uint32(d.tmp[3+2*nComp] >> 4)
		al = uint32(d.tmp[3+2*nComp] & 0x0f)
		if (zigStart == 0 && zigEnd != 0) || zigStart > zigEnd || blockSize <= zigEnd {
			return jpegFormatError("bad spectral selection bounds")
		}
		if zigStart != 0 && nComp != 1 {
			return jpegFormatError("progressive AC coefficients for more than one component")
		}
		if ah != 0 && ah != al+1 {
			return jpegFormatError("bad successive approximation values")
		}
	}

	// mxx and myy are the number of MCUs (Minimum Coded Units) in the image.
	// The MCU dimensions are based on the maximum sampling factors.
	// For standard subsampling, maxH/maxV equals h0/v0 (Y's factors).
	// For flex mode, Y may not have the maximum factors.
	mxx := (d.width + 8*d.maxH - 1) / (8 * d.maxH)
	myy := (d.height + 8*d.maxV - 1) / (8 * d.maxV)
	if d.stream != nil {
		if int64(d.width)*int64(8*d.maxV) > maxStreamJPEGRowBytes {
			return jpegFormatError("streaming row too large")
		}
		d.makeImg(mxx, myy)
	}
	if d.progressive {
		for i := 0; i < nComp; i++ {
			compIndex := scan[i].compIndex
			if d.progCoeffs[compIndex] == nil {
				d.progCoeffs[compIndex] = make([]block, mxx*myy*d.comp[compIndex].h*d.comp[compIndex].v)
			}
		}
	}

	d.jpegBits = jpegBits{}
	mcu, expectedRST := 0, uint8(rst0Marker)
	var (
		// b is the decoded coefficients, in natural (not zig-zag) order.
		b  block
		dc [maxComponents]int32
		// bx and by are the location of the current block, in units of 8x8
		// blocks: the third block in the first row has (bx, by) = (2, 0).
		bx, by     int
		blockCount int
	)
	for my := 0; my < myy; my++ {
		d.currentMCU = my
		for mx := 0; mx < mxx; mx++ {
			for i := 0; i < nComp; i++ {
				compIndex := scan[i].compIndex
				hi := d.comp[compIndex].h
				vi := d.comp[compIndex].v
				for j := 0; j < hi*vi; j++ {
					// The blocks are traversed one MCU at a time. For 4:2:0 chroma
					// subsampling, there are four Y 8x8 blocks in every 16x16 MCU.
					//
					// For a sequential 32x16 pixel image, the Y blocks visiting order is:
					//	0 1 4 5
					//	2 3 6 7
					//
					// For progressive images, the interleaved scans (those with nComp > 1)
					// are traversed as above, but non-interleaved scans are traversed left
					// to right, top to bottom:
					//	0 1 2 3
					//	4 5 6 7
					// Only DC scans (zigStart == 0) can be interleaved. AC scans must have
					// only one component.
					//
					// To further complicate matters, for non-interleaved scans, there is no
					// data for any blocks that are inside the image at the MCU level but
					// outside the image at the pixel level. For example, a 24x16 pixel 4:2:0
					// progressive image consists of two 16x16 MCUs. The interleaved scans
					// will process 8 Y blocks:
					//	0 1 4 5
					//	2 3 6 7
					// The non-interleaved scans will process only 6 Y blocks:
					//	0 1 2
					//	3 4 5
					if nComp != 1 {
						bx = hi*mx + j%hi
						by = vi*my + j/hi
					} else {
						q := mxx * hi
						bx = blockCount % q
						by = blockCount / q
						blockCount++
						if bx*8 >= d.width || by*8 >= d.height {
							continue
						}
					}

					// Load the previous partially decoded coefficients, if applicable.
					if d.progressive {
						b = d.progCoeffs[compIndex][by*mxx*hi+bx]
					} else {
						b = block{}
					}

					if ah != 0 {
						if err := d.refine(&b, &d.huff[acTable][scan[i].ta], zigStart, zigEnd, 1<<al); err != nil {
							return err
						}
					} else {
						zig := zigStart
						if zig == 0 {
							zig++
							// Decode the DC coefficient, as specified in section F.2.2.1.
							value, err := d.decodeHuffman(&d.huff[dcTable][scan[i].td])
							if err != nil {
								return err
							}
							if value > 16 {
								return jpegUnsupportedError("excessive DC component")
							}
							dcDelta, err := d.receiveExtend(value)
							if err != nil {
								return err
							}
							dc[compIndex] += dcDelta
							b[0] = dc[compIndex] << al
						}

						if zig <= zigEnd && d.eobRun > 0 {
							d.eobRun--
						} else {
							// Decode the AC coefficients, as specified in section F.2.2.2.
							huff := &d.huff[acTable][scan[i].ta]
							for ; zig <= zigEnd; zig++ {
								value, err := d.decodeHuffman(huff)
								if err != nil {
									return err
								}
								val0 := value >> 4
								val1 := value & 0x0f
								if val1 != 0 {
									zig += int32(val0)
									if zig > zigEnd {
										break
									}
									ac, err := d.receiveExtend(val1)
									if err != nil {
										return err
									}
									b[unzig[zig]] = ac << al
								} else {
									if val0 != 0x0f {
										d.eobRun = uint16(1 << val0)
										if val0 != 0 {
											jpegBits, err := d.decodeBits(int32(val0))
											if err != nil {
												return err
											}
											d.eobRun |= uint16(jpegBits)
										}
										d.eobRun--
										break
									}
									zig += 0x0f
								}
							}
						}
					}

					if d.progressive {
						// Save the coefficients.
						d.progCoeffs[compIndex][by*mxx*hi+bx] = b
						// At this point, we could call reconstructBlock to dequantize and perform the
						// inverse DCT, to save early stages of a progressive image to the *image.YCbCr
						// buffers (the whole point of progressive encoding), but in Go, the jpeg.Decode
						// function does not return until the entire image is decoded, so we "continue"
						// here to avoid wasted computation. Instead, reconstructBlock is called on each
						// accumulated block by the reconstructProgressiveImage method after all of the
						// SOS markers are processed.
						continue
					}
					if err := d.reconstructBlock(&b, bx, by, int(compIndex)); err != nil {
						return err
					}
				} // for j
			} // for i
			mcu++
			if d.ri > 0 && mcu%d.ri == 0 && mcu < mxx*myy {
				// For well-formed input, the RST[0-7] restart marker follows
				// immediately. For corrupt input, call findRST to try to
				// resynchronize.
				if err := d.readFull(d.tmp[:2]); err != nil {
					return err
				} else if d.tmp[0] != 0xff || d.tmp[1] != expectedRST {
					if err := d.findRST(expectedRST); err != nil {
						return err
					}
				}
				expectedRST++
				if expectedRST == rst7Marker+1 {
					expectedRST = rst0Marker
				}
				// Reset the Huffman jpegDecoder.
				d.jpegBits = jpegBits{}
				// Reset the DC components, as per section F.2.1.3.1.
				dc = [maxComponents]int32{}
				// Reset the progressive jpegDecoder state, as per section G.1.2.2.
				d.eobRun = 0
			}
		} // for mx
		if d.stream != nil {
			d.stream.finishRow(d, my)
		}
	} // for my

	return nil
}

func (d *jpegDecoder) streamYCbCr() bool {
	if d.adobeTransformValid && d.adobeTransform != adobeTransformYCbCr {
		return false
	}
	return d.comp[0].c == 1 && d.comp[1].c == 2 && d.comp[2].c == 3
}

// refine decodes a successive approximation refinement block, as specified in
// section G.1.2.
func (d *jpegDecoder) refine(b *block, h *huffman, zigStart, zigEnd, delta int32) error {
	// Refining a DC component is trivial.
	if zigStart == 0 {
		if zigEnd != 0 {
			panic("unreachable")
		}
		bit, err := d.decodeBit()
		if err != nil {
			return err
		}
		if bit {
			b[0] |= delta
		}
		return nil
	}

	// Refining AC components is more complicated; see sections G.1.2.2 and G.1.2.3.
	zig := zigStart
	if d.eobRun == 0 {
	loop:
		for ; zig <= zigEnd; zig++ {
			z := int32(0)
			value, err := d.decodeHuffman(h)
			if err != nil {
				return err
			}
			val0 := value >> 4
			val1 := value & 0x0f

			switch val1 {
			case 0:
				if val0 != 0x0f {
					d.eobRun = uint16(1 << val0)
					if val0 != 0 {
						jpegBits, err := d.decodeBits(int32(val0))
						if err != nil {
							return err
						}
						d.eobRun |= uint16(jpegBits)
					}
					break loop
				}
			case 1:
				z = delta
				bit, err := d.decodeBit()
				if err != nil {
					return err
				}
				if !bit {
					z = -z
				}
			default:
				return jpegFormatError("unexpected Huffman code")
			}

			zig, err = d.refineNonZeroes(b, zig, zigEnd, int32(val0), delta)
			if err != nil {
				return err
			}
			if zig > zigEnd {
				return jpegFormatError("too many coefficients")
			}
			if z != 0 {
				b[unzig[zig]] = z
			}
		}
	}
	if d.eobRun > 0 {
		d.eobRun--
		if _, err := d.refineNonZeroes(b, zig, zigEnd, -1, delta); err != nil {
			return err
		}
	}
	return nil
}

// refineNonZeroes refines non-zero entries of b in zig-zag order. If nz >= 0,
// the first nz zero entries are skipped over.
func (d *jpegDecoder) refineNonZeroes(b *block, zig, zigEnd, nz, delta int32) (int32, error) {
	for ; zig <= zigEnd; zig++ {
		u := unzig[zig]
		if b[u] == 0 {
			if nz == 0 {
				break
			}
			nz--
			continue
		}
		bit, err := d.decodeBit()
		if err != nil {
			return 0, err
		}
		if !bit {
			continue
		}
		if b[u] >= 0 {
			b[u] += delta
		} else {
			b[u] -= delta
		}
	}
	return zig, nil
}

func (d *jpegDecoder) reconstructProgressiveImage() error {
	// The mxx, by and bx variables have the same meaning as in the
	// processSOS method.
	mxx := (d.width + 8*d.maxH - 1) / (8 * d.maxH)
	for i := 0; i < d.nComp; i++ {
		if d.progCoeffs[i] == nil {
			continue
		}
		v := 8 * d.maxV / d.comp[i].v
		h := 8 * d.maxH / d.comp[i].h
		stride := mxx * d.comp[i].h
		for by := 0; by*v < d.height; by++ {
			for bx := 0; bx*h < d.width; bx++ {
				if err := d.reconstructBlock(&d.progCoeffs[i][by*stride+bx], bx, by, i); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// reconstructBlock dequantizes, performs the inverse DCT and stores the block
// to the image.
func (d *jpegDecoder) reconstructBlock(b *block, bx, by, compIndex int) error {
	if d.stream == nil {
		return errors.New("jpeg: missing streaming destination")
	}
	qt := &d.quant[d.comp[compIndex].tq]
	for zig := 0; zig < blockSize; zig++ {
		b[unzig[zig]] *= qt[zig]
	}
	idct(b)

	s := d.stream
	c := &d.comp[compIndex]
	rowBlock := by - d.currentMCU*c.v
	if rowBlock < 0 {
		return jpegFormatError("invalid MCU row")
	}
	var dst []byte
	stride, limitX, limitY := d.width, d.width, s.mcuHeight
	if compIndex != 0 {
		if d.nComp != 3 {
			return jpegUnsupportedError("component count")
		}
		dst = s.cb
		if compIndex == 2 {
			dst = s.cr
		}
		stride, limitX, limitY = s.cw, (d.width+c.expandH-1)/c.expandH, (s.mcuHeight+c.expandV-1)/c.expandV
	} else {
		dst = s.y
	}
	baseX, baseY := bx*8, rowBlock*8
	for y := 0; y < 8; y++ {
		if baseY+y >= limitY {
			break
		}
		row := dst[(baseY+y)*stride:]
		for x := 0; x < 8 && baseX+x < limitX; x++ {
			v := b[y*8+x] + 128
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			row[baseX+x] = uint8(v)
		}
	}
	return nil
}

func (d *jpegDecoder) findRST(expectedRST uint8) error {
	for {
		// i is the index such that, at the bottom of the loop, we read 2-i
		// bytes into d.tmp[i:2], maintaining the invariant that d.tmp[:2]
		// holds the next two bytes of JPEG-encoded input. It is either 0 or 1,
		// so that each iteration advances by 1 or 2 bytes (or returns).
		i := 0

		if d.tmp[0] == 0xff {
			if d.tmp[1] == expectedRST {
				return nil
			} else if d.tmp[1] == 0xff {
				i = 1
			} else if d.tmp[1] != 0x00 {
				// libjpeg's jdmarker.c's jpeg_resync_to_restart does something
				// fancy here, treating RST markers within two (modulo 8) of
				// expectedRST differently from RST markers that are 'more
				// distant'. Until we see evidence that recovering from such
				// cases is frequent enough to be worth the complexity, we take
				// a simpler approach for now. Any marker that's not 0x00, 0xff
				// or expectedRST is a fatal jpegFormatError.
				return jpegFormatError("bad RST marker")
			}

		} else if d.tmp[1] == 0xff {
			d.tmp[0] = 0xff
			i = 1
		}

		if err := d.readFull(d.tmp[i:2]); err != nil {
			return err
		}
	}
}

// Copyright 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// maxCodeLength is the maximum (inclusive) number of jpegBits in a Huffman code.
const maxCodeLength = 16

// maxNCodes is the maximum (inclusive) number of codes in a Huffman tree.
const maxNCodes = 256

// lutSize is the log-2 size of the Huffman jpegDecoder's look-up table.
const lutSize = 8

// huffman is a Huffman jpegDecoder, specified in section C.
type huffman struct {
	// length is the number of codes in the tree.
	nCodes int32
	// lut is the look-up table for the next lutSize jpegBits in the bit-stream.
	// The high 8 jpegBits of the uint16 are the encoded value. The low 8 jpegBits
	// are 1 plus the code length, or 0 if the value is too large to fit in
	// lutSize jpegBits.
	lut [1 << lutSize]uint16
	// vals are the decoded values, sorted by their encoding.
	vals [maxNCodes]uint8
	// minCodes[i] is the minimum code of length i, or -1 if there are no
	// codes of that length.
	minCodes [maxCodeLength]int32
	// maxCodes[i] is the maximum code of length i, or -1 if there are no
	// codes of that length.
	maxCodes [maxCodeLength]int32
	// valsIndices[i] is the index into vals of minCodes[i].
	valsIndices [maxCodeLength]int32
}

// errShortHuffmanData means that an unexpected EOF occurred while decoding
// Huffman data.
var errShortHuffmanData = jpegFormatError("short Huffman data")

// ensureNBits reads bytes from the byte buffer to ensure that d.jpegBits.n is at
// least n. For best performance (avoiding function calls inside hot loops),
// the caller is the one responsible for first checking that d.jpegBits.n < n.
func (d *jpegDecoder) ensureNBits(n int32) error {
	for {
		c, err := d.readByteStuffedByte()
		if err != nil {
			if err == io.ErrUnexpectedEOF {
				return errShortHuffmanData
			}
			return err
		}
		d.jpegBits.a = d.jpegBits.a<<8 | uint32(c)
		d.jpegBits.n += 8
		if d.jpegBits.m == 0 {
			d.jpegBits.m = 1 << 7
		} else {
			d.jpegBits.m <<= 8
		}
		if d.jpegBits.n >= n {
			break
		}
	}
	return nil
}

// receiveExtend is the composition of RECEIVE and EXTEND, specified in section
// F.2.2.1.
//
// It returns the signed integer that's encoded in t jpegBits, where t < 16. The
// possible return values are:
//
//   - t ==  0:   0
//   - t ==  1:   -1, +1
//   - t ==  2:   -3, -2, +2, +3
//   - t ==  3:   -7, -6, -5, -4, +4, +5, +6, +7
//   - ...
//   - t == 15:   -32767, -32766, ..., -16384, +16384, ..., +32766, +32767
func (d *jpegDecoder) receiveExtend(t uint8) (int32, error) {
	if d.jpegBits.n < int32(t) {
		if err := d.ensureNBits(int32(t)); err != nil {
			return 0, err
		}
	}
	d.jpegBits.n -= int32(t)
	d.jpegBits.m >>= t
	s := int32(1) << t
	x := int32(d.jpegBits.a>>uint8(d.jpegBits.n)) & (s - 1)

	// This adjustment, assuming two's complement, is a branchless equivalent of:
	//
	// if x < s>>1 {
	//   x += ((-1) << t) + 1
	// }
	//
	// sign is either -1 or 0, depending on whether x is in the low or high
	// half of the range 0 .. 1<<t.
	sign := (x >> (t - 1)) - 1
	x += sign & (((-1) << t) + 1)

	return x, nil
}

// processDHT processes a Define Huffman Table marker, and initializes a huffman
// struct from its contents. Specified in section B.2.4.2.
func (d *jpegDecoder) processDHT(n int) error {
	for n > 0 {
		if n < 17 {
			return jpegFormatError("DHT has wrong length")
		}
		if err := d.readFull(d.tmp[:17]); err != nil {
			return err
		}
		tc := d.tmp[0] >> 4
		if tc > maxTc {
			return jpegFormatError("bad Tc value")
		}
		th := d.tmp[0] & 0x0f
		// The baseline th <= 1 restriction is specified in table B.5.
		if th > maxTh || (d.baseline && th > 1) {
			return jpegFormatError("bad Th value")
		}
		h := &d.huff[tc][th]

		// Read nCodes and h.vals (and derive h.nCodes).
		// nCodes[i] is the number of codes with code length i.
		// h.nCodes is the total number of codes.
		h.nCodes = 0
		var nCodes [maxCodeLength]int32
		for i := range nCodes {
			nCodes[i] = int32(d.tmp[i+1])
			h.nCodes += nCodes[i]
		}
		if h.nCodes == 0 {
			return jpegFormatError("Huffman table has zero length")
		}
		if h.nCodes > maxNCodes {
			return jpegFormatError("Huffman table has excessive length")
		}
		var kraftCode uint32
		for i, count := range nCodes {
			kraftCode <<= 1
			if kraftCode+uint32(count) > 1<<uint(i+1) {
				return jpegFormatError("Huffman table is oversubscribed")
			}
			kraftCode += uint32(count)
		}
		n -= int(h.nCodes) + 17
		if n < 0 {
			return jpegFormatError("DHT has wrong length")
		}
		if err := d.readFull(h.vals[:h.nCodes]); err != nil {
			return err
		}

		// Derive the look-up table.
		clear(h.lut[:])
		var x, code uint32
		for i := uint32(0); i < lutSize; i++ {
			code <<= 1
			for j := int32(0); j < nCodes[i]; j++ {
				// The codeLength is 1+i, so shift code by 8-(1+i) to
				// calculate the high jpegBits for every 8-bit sequence
				// whose codeLength's high jpegBits matches code.
				// The high 8 jpegBits of lutValue are the encoded value.
				// The low 8 jpegBits are 1 plus the codeLength.
				base := uint8(code << (7 - i))
				lutValue := uint16(h.vals[x])<<8 | uint16(2+i)
				for k := uint8(0); k < 1<<(7-i); k++ {
					h.lut[base|k] = lutValue
				}
				code++
				x++
			}
		}

		// Derive minCodes, maxCodes, and valsIndices.
		var c, index int32
		for i, n := range nCodes {
			if n == 0 {
				h.minCodes[i] = -1
				h.maxCodes[i] = -1
				h.valsIndices[i] = -1
			} else {
				h.minCodes[i] = c
				h.maxCodes[i] = c + n - 1
				h.valsIndices[i] = index
				c += n
				index += n
			}
			c <<= 1
		}
	}
	return nil
}

// decodeHuffman returns the next Huffman-coded value from the bit-stream,
// decoded according to h.
func (d *jpegDecoder) decodeHuffman(h *huffman) (uint8, error) {
	if h.nCodes == 0 {
		return 0, jpegFormatError("uninitialized Huffman table")
	}

	if d.jpegBits.n < 8 {
		if err := d.ensureNBits(8); err != nil {
			if err != errMissingFF00 && err != errShortHuffmanData {
				return 0, err
			}
			// There are no more bytes of data in this segment, but we may still
			// be able to read the next symbol out of the previously read jpegBits.
			// First, undo the readByte that the ensureNBits call made.
			if d.bytes.nUnreadable != 0 {
				d.unreadByteStuffedByte()
			}
			goto slowPath
		}
	}
	if v := h.lut[(d.jpegBits.a>>uint32(d.jpegBits.n-lutSize))&0xff]; v != 0 {
		n := (v & 0xff) - 1
		d.jpegBits.n -= int32(n)
		d.jpegBits.m >>= n
		return uint8(v >> 8), nil
	}

slowPath:
	for i, code := 0, int32(0); i < maxCodeLength; i++ {
		if d.jpegBits.n == 0 {
			if err := d.ensureNBits(1); err != nil {
				return 0, err
			}
		}
		if d.jpegBits.a&d.jpegBits.m != 0 {
			code |= 1
		}
		d.jpegBits.n--
		d.jpegBits.m >>= 1
		if code <= h.maxCodes[i] {
			return h.vals[h.valsIndices[i]+code-h.minCodes[i]], nil
		}
		code <<= 1
	}
	return 0, jpegFormatError("bad Huffman code")
}

func (d *jpegDecoder) decodeBit() (bool, error) {
	if d.jpegBits.n == 0 {
		if err := d.ensureNBits(1); err != nil {
			return false, err
		}
	}
	ret := d.jpegBits.a&d.jpegBits.m != 0
	d.jpegBits.n--
	d.jpegBits.m >>= 1
	return ret, nil
}

func (d *jpegDecoder) decodeBits(n int32) (uint32, error) {
	if d.jpegBits.n < n {
		if err := d.ensureNBits(n); err != nil {
			return 0, err
		}
	}
	ret := d.jpegBits.a >> uint32(d.jpegBits.n-n)
	ret &= (1 << uint32(n)) - 1
	d.jpegBits.n -= n
	d.jpegBits.m >>= uint32(n)
	return ret, nil
}

type jpegStreamHeader struct {
	width, height int
	components    int
	orientation   int
	h, v          [3]int
}

type jpegStream struct {
	header              jpegStreamHeader
	maxSide             int
	outW, outH          int
	mcuWidth, mcuHeight int
	mcuRows             int
	y, cb, cr           []byte
	cw, ch              int
	sums                []uint64
	// xBins and yBins map source coordinates to output bins. For orientations
	// 1 through 4 they map x and y independently. For orientations 5 through 8
	// they are transposed, so xBins is indexed by source y and yBins by source x.
	xBins, yBins []int
}

func parseJPEGStreamHeader(data []byte, maxSide int) (jpegStreamHeader, bool, error) {
	var h jpegStreamHeader
	jfif := false
	adobeTransformValid := false
	var adobeTransform uint8
	if len(data) < 2 || data[0] != 0xff || data[1] != soiMarker {
		return h, false, nil
	}
	for i := 2; ; {
		if i >= len(data) || data[i] != 0xff {
			return h, true, jpegFormatError("missing marker")
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			return h, true, io.ErrUnexpectedEOF
		}
		marker := data[i]
		i++
		if marker == eoiMarker || marker == sosMarker {
			return h, true, jpegFormatError("missing SOF marker")
		}
		if marker == 0 || marker == 0xff || marker >= rst0Marker && marker <= rst7Marker {
			return h, true, jpegFormatError("invalid marker")
		}
		if marker == soiMarker {
			continue
		}
		if i+2 > len(data) {
			return h, true, io.ErrUnexpectedEOF
		}
		n := int(data[i])<<8 | int(data[i+1])
		if n < 2 || n > len(data)-i {
			return h, true, io.ErrUnexpectedEOF
		}
		payload := data[i+2 : i+n]
		i += n
		switch marker {
		case app0Marker:
			jfif = len(payload) >= 5 && bytes.Equal(payload[:5], []byte{'J', 'F', 'I', 'F', 0})
		case app14Marker:
			if len(payload) >= 12 && bytes.Equal(payload[:5], []byte{'A', 'd', 'o', 'b', 'e'}) {
				adobeTransformValid = true
				adobeTransform = payload[11]
			}
		}
		if marker != sof0Marker && marker != sof1Marker && marker != sof2Marker {
			continue
		}
		if marker != sof0Marker {
			return h, false, nil
		}
		if len(payload) < 6 {
			return h, true, jpegFormatError("short SOF")
		}
		h.components = int(payload[5])
		if h.components != 1 && h.components != 3 || len(payload) != 6+3*h.components {
			return h, false, nil
		}
		if payload[0] != 8 {
			return h, false, nil
		}
		h.width = int(payload[3])<<8 | int(payload[4])
		h.height = int(payload[1])<<8 | int(payload[2])
		if h.width <= 0 || h.height <= 0 {
			return h, true, jpegFormatError("invalid dimensions")
		}
		for c := 0; c < h.components; c++ {
			h.h[c] = int(payload[7+3*c] >> 4)
			h.v[c] = int(payload[7+3*c] & 15)
			if h.h[c] < 1 || h.h[c] > 4 || h.v[c] < 1 || h.v[c] > 4 || h.h[c] == 3 || h.v[c] == 3 {
				return h, false, nil
			}
		}
		if h.components == 1 {
			h.h[0], h.v[0] = 1, 1
		} else {
			// The streaming path always converts three components as YCbCr. Match
			// image/jpeg's isRGB decision and require standard YCbCr identifiers,
			// falling back for RGB and other ambiguous color models.
			if adobeTransformValid && adobeTransform != adobeTransformYCbCr ||
				payload[6] != 1 || payload[9] != 2 || payload[12] != 3 ||
				!jfif && payload[6] == 'R' && payload[9] == 'G' && payload[12] == 'B' ||
				h.h[0]%h.h[1] != 0 || h.h[0]%h.h[2] != 0 || h.v[0]%h.v[1] != 0 || h.v[0]%h.v[2] != 0 ||
				h.h[1] != h.h[2] || h.v[1] != h.v[2] {
				return h, false, nil
			}
		}
		h.orientation = exifOrientation(data)
		ow, oh := h.width, h.height
		if h.orientation >= 5 {
			ow, oh = oh, ow
		}
		if maxSide <= 0 || ow <= maxSide && oh <= maxSide {
			return h, false, nil
		}
		return h, true, nil
	}
}

func decodeBitmapScaledJPEG(data []byte, maxSide int) (*scene.Image, bool) {
	header, candidate, err := parseJPEGStreamHeader(data, maxSide)
	if !candidate || err != nil || header.width <= 0 || header.height <= 0 {
		return nil, false
	}
	storedW, storedH := header.width, header.height
	if !jpegProductFitsInt(storedW, maxSide) || !jpegProductFitsInt(storedH, maxSide) {
		return nil, false
	}
	outW, outH := maxSide, maxSide
	if storedW > storedH {
		outH = max(storedH*maxSide/storedW, 1)
	} else {
		outW = max(storedW*maxSide/storedH, 1)
	}
	if header.orientation >= 5 {
		outW, outH = outH, outW
	}
	if !jpegStreamAllocationsFit(header, storedW, storedH, outW, outH) {
		return nil, false
	}
	s := &jpegStream{header: header, maxSide: maxSide, outW: outW, outH: outH, sums: make([]uint64, 3*outW*outH)}
	s.initBins(storedW, storedH)
	d := jpegDecoder{stream: s}
	if err := d.decode(bytes.NewReader(data), false); err != nil {
		return nil, false
	}
	return s.image(storedW, storedH), true
}

func jpegProductFitsInt(a, b int) bool {
	if a < 0 || b < 0 {
		return false
	}
	if b != 0 && uint64(a) > uint64(maxInt())/uint64(b) {
		return false
	}
	return true
}

func jpegCheckedProduct(a, b uint64) (uint64, bool) {
	if b != 0 && a > ^uint64(0)/b {
		return 0, false
	}
	return a * b, true
}

func jpegAddAllocation(total *uint64, count, size uint64) bool {
	bytes, ok := jpegCheckedProduct(count, size)
	if !ok || bytes > uint64(maxStreamJPEGAllocation)-*total {
		return false
	}
	*total += bytes
	return true
}

func jpegStreamAllocationsFit(header jpegStreamHeader, storedW, storedH, outW, outH int) bool {
	var total uint64
	area, ok := jpegCheckedProduct(uint64(outW), uint64(outH))
	if !ok {
		return false
	}
	// sums stores three uint64 values per output pixel, and image stores four
	// output bytes per pixel.
	if !jpegAddAllocation(&total, area, 3*8) || !jpegAddAllocation(&total, area, 4) {
		return false
	}
	intBytes := uint64(strconv.IntSize / 8)
	if !jpegAddAllocation(&total, uint64(storedW), intBytes) || !jpegAddAllocation(&total, uint64(storedH), intBytes) {
		return false
	}

	maxH, maxV := 0, 0
	for i := 0; i < header.components; i++ {
		maxH = max(maxH, header.h[i])
		maxV = max(maxV, header.v[i])
	}
	if maxH <= 0 || maxV <= 0 {
		return false
	}
	mcuHeight := 8 * maxV
	if !jpegAddAllocation(&total, uint64(storedW), uint64(mcuHeight)) {
		return false
	}
	if header.components == 3 {
		if header.h[1] <= 0 || header.v[1] <= 0 || maxH%header.h[1] != 0 || maxV%header.v[1] != 0 {
			return false
		}
		expandH, expandV := maxH/header.h[1], maxV/header.v[1]
		cw := (storedW + expandH - 1) / expandH
		ch := (mcuHeight + expandV - 1) / expandV
		chromaBytes, ok := jpegCheckedProduct(uint64(cw), uint64(ch))
		if !ok || !jpegAddAllocation(&total, chromaBytes, 2) {
			return false
		}
	}
	return true
}

func (s *jpegStream) initBins(storedW, storedH int) {
	orientedW, orientedH := s.orientedWidth(storedW, storedH), s.orientedHeight(storedW, storedH)
	if s.header.orientation >= 5 {
		s.xBins = make([]int, storedH)
		s.yBins = make([]int, storedW)
		for sy := range s.xBins {
			ox, _ := orientJPEGPixel(0, sy, storedW, storedH, s.header.orientation)
			s.xBins[sy] = int((int64(ox)*int64(s.outW) + int64(s.outW) - 1) / int64(orientedW))
		}
		for sx := range s.yBins {
			_, oy := orientJPEGPixel(sx, 0, storedW, storedH, s.header.orientation)
			s.yBins[sx] = int((int64(oy)*int64(s.outH) + int64(s.outH) - 1) / int64(orientedH))
		}
		return
	}
	s.xBins = make([]int, storedW)
	s.yBins = make([]int, storedH)
	for sx := range s.xBins {
		ox, _ := orientJPEGPixel(sx, 0, storedW, storedH, s.header.orientation)
		s.xBins[sx] = int((int64(ox)*int64(s.outW) + int64(s.outW) - 1) / int64(orientedW))
	}
	for sy := range s.yBins {
		_, oy := orientJPEGPixel(0, sy, storedW, storedH, s.header.orientation)
		s.yBins[sy] = int((int64(oy)*int64(s.outH) + int64(s.outH) - 1) / int64(orientedH))
	}
}

func (s *jpegStream) finishRow(d *jpegDecoder, row int) {
	startY := row * s.mcuHeight
	endY := min(startY+s.mcuHeight, d.height)
	if s.header.orientation <= 1 {
		// The usual JPEG orientation avoids all coordinate transforms in the
		// inner loop. The cached bins also make this path free of divisions.
		s.finishRowNormal(d, startY, endY)
	} else if s.header.orientation < 5 {
		s.finishRowNormal(d, startY, endY)
	} else {
		s.finishRowRotated(d, startY, endY)
	}
	// The MCU strip is reused for the next row.
	clear(s.y)
	clear(s.cb)
	clear(s.cr)
}

func (s *jpegStream) finishRowNormal(d *jpegDecoder, startY, endY int) {
	if d.nComp == 1 {
		for sy := startY; sy < endY; sy++ {
			ly := sy - startY
			dst := 3 * s.outW * s.yBins[sy]
			src := s.y[ly*d.width:]
			for sx := 0; sx < d.width; sx++ {
				i := dst + 3*s.xBins[sx]
				v := uint64(src[sx])
				s.sums[i], s.sums[i+1], s.sums[i+2] = s.sums[i]+v, s.sums[i+1]+v, s.sums[i+2]+v
			}
		}
		return
	}
	expandH, expandV := d.comp[1].expandH, d.comp[1].expandV
	for sy := startY; sy < endY; sy++ {
		ly := sy - startY
		cy := ly / expandV
		cbrow, crrow := s.cb[cy*s.cw:], s.cr[cy*s.cw:]
		src := s.y[ly*d.width:]
		dst := 3 * s.outW * s.yBins[sy]
		for cx, x0 := 0, 0; x0 < d.width; cx, x0 = cx+1, x0+expandH {
			x1 := min(x0+expandH, d.width)
			cb, cr := cbrow[cx], crrow[cx]
			cb1, cr1 := int32(cb)-128, int32(cr)-128
			for sx := x0; sx < x1; sx++ {
				yy1 := int32(src[sx]) * 0x10101
				rr := yy1 + 91881*cr1
				if uint32(rr)&0xff000000 == 0 {
					rr >>= 16
				} else {
					rr = ^(rr >> 31)
				}
				gg := yy1 - 22554*cb1 - 46802*cr1
				if uint32(gg)&0xff000000 == 0 {
					gg >>= 16
				} else {
					gg = ^(gg >> 31)
				}
				bb := yy1 + 116130*cb1
				if uint32(bb)&0xff000000 == 0 {
					bb >>= 16
				} else {
					bb = ^(bb >> 31)
				}
				i := dst + 3*s.xBins[sx]
				s.sums[i] += uint64(uint8(rr))
				s.sums[i+1] += uint64(uint8(gg))
				s.sums[i+2] += uint64(uint8(bb))
			}
		}
	}
}

func (s *jpegStream) finishRowRotated(d *jpegDecoder, startY, endY int) {
	if d.nComp == 1 {
		for sy := startY; sy < endY; sy++ {
			ly := sy - startY
			dx := s.xBins[sy]
			src := s.y[ly*d.width:]
			for sx := 0; sx < d.width; sx++ {
				i := 3 * (s.yBins[sx]*s.outW + dx)
				v := uint64(src[sx])
				s.sums[i], s.sums[i+1], s.sums[i+2] = s.sums[i]+v, s.sums[i+1]+v, s.sums[i+2]+v
			}
		}
		return
	}
	expandH, expandV := d.comp[1].expandH, d.comp[1].expandV
	for sy := startY; sy < endY; sy++ {
		ly := sy - startY
		cy := ly / expandV
		cbrow, crrow := s.cb[cy*s.cw:], s.cr[cy*s.cw:]
		src := s.y[ly*d.width:]
		dx := s.xBins[sy]
		for cx, x0 := 0, 0; x0 < d.width; cx, x0 = cx+1, x0+expandH {
			x1 := min(x0+expandH, d.width)
			cb, cr := cbrow[cx], crrow[cx]
			cb1, cr1 := int32(cb)-128, int32(cr)-128
			for sx := x0; sx < x1; sx++ {
				yy1 := int32(src[sx]) * 0x10101
				rr := yy1 + 91881*cr1
				if uint32(rr)&0xff000000 == 0 {
					rr >>= 16
				} else {
					rr = ^(rr >> 31)
				}
				gg := yy1 - 22554*cb1 - 46802*cr1
				if uint32(gg)&0xff000000 == 0 {
					gg >>= 16
				} else {
					gg = ^(gg >> 31)
				}
				bb := yy1 + 116130*cb1
				if uint32(bb)&0xff000000 == 0 {
					bb >>= 16
				} else {
					bb = ^(bb >> 31)
				}
				i := 3 * (s.yBins[sx]*s.outW + dx)
				s.sums[i] += uint64(uint8(rr))
				s.sums[i+1] += uint64(uint8(gg))
				s.sums[i+2] += uint64(uint8(bb))
			}
		}
	}
}

func (s *jpegStream) orientedWidth(w, h int) int {
	if s.header.orientation >= 5 {
		return h
	}
	return w
}

func (s *jpegStream) orientedHeight(w, h int) int {
	if s.header.orientation >= 5 {
		return w
	}
	return h
}

func orientJPEGPixel(x, y, w, h, o int) (int, int) {
	switch o {
	case 2:
		return w - 1 - x, y
	case 3:
		return w - 1 - x, h - 1 - y
	case 4:
		return x, h - 1 - y
	case 5:
		return y, x
	case 6:
		return h - 1 - y, x
	case 7:
		return h - 1 - y, w - 1 - x
	case 8:
		return y, w - 1 - x
	default:
		return x, y
	}
}

func (s *jpegStream) image(storedW, storedH int) *scene.Image {
	out := make([]byte, 4*s.outW*s.outH)
	for i := 0; i < s.outW*s.outH; i++ {
		x, y := i%s.outW, i/s.outW
		x0, x1 := x*s.orientedWidth(storedW, storedH)/s.outW, max((x+1)*s.orientedWidth(storedW, storedH)/s.outW, x*s.orientedWidth(storedW, storedH)/s.outW+1)
		y0, y1 := y*s.orientedHeight(storedW, storedH)/s.outH, max((y+1)*s.orientedHeight(storedW, storedH)/s.outH, y*s.orientedHeight(storedW, storedH)/s.outH+1)
		n := uint64(x1-x0) * uint64(y1-y0)
		j := 4 * i
		k := 3 * i
		out[j], out[j+1], out[j+2] = byte((s.sums[k]+n/2)/n), byte((s.sums[k+1]+n/2)/n), byte((s.sums[k+2]+n/2)/n)
		out[j+3] = 255
	}
	return scene.NewImageRGBA(s.outW, s.outH, out)
}

// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Discrete Cosine Transformation (DCT) implementations using the algorithm from
// Christoph Loeffler, Adriaan Lightenberg, and George S. Mostchytz,
// “Practical Fast 1-D DCT Algorithms with 11 Multiplications,” ICASSP 1989.
// https://ieeexplore.ieee.org/document/266596
//
// Since the paper is paywalled, the rest of this comment gives a summary.
//
// A 1-dimensional forward DCT (1D FDCT) takes as input 8 values x0..x7
// and transforms them in place into the result values.
//
// The mathematical definition of the N-point 1D FDCT is:
//
//	X[k] = α_k Σ_n x[n] * cos (2n+1)*k*π/2N
//
// where α₀ = √2 and α_k = 1 for k > 0.
//
// For our purposes, N=8, so the angles end up being multiples of π/16.
// The most direct implementation of this definition would require 64 multiplications.
//
// Loeffler's paper presents a more efficient computation that requires only
// 11 multiplications and works in terms of three basic operations:
//
//  - A “butterfly” x0, x1 = x0+x1, x0-x1.
//    The inverse is x0, x1 = (x0+x1)/2, (x0-x1)/2.
//
//  - A scaling of x0 by k: x0 *= k. The inverse is scaling by 1/k.
//
//  - A rotation of x0, x1 by θ, defined as:
//    x0, x1 = x0 cos θ + x1 sin θ, -x0 sin θ + x1 cos θ.
//    The inverse is rotation by -θ.
//
// The algorithm proceeds in four stages:
//
// Stage 1:
//  - butterfly x0, x7; x1, x6; x2, x5; x3, x4.
//
// Stage 2:
//  - butterfly x0, x3; x1, x2
//  - rotate x4, x7 by 3π/16
//  - rotate x5, x6 by π/16.
//
// Stage 3:
//  - butterfly x0, x1; x4, x6; x7, x5
//  - rotate x2, x3 by 6π/16 and scale by √2.
//
// Stage 4:
//  - butterfly x7, x4
//  - scale x5, x6 by √2.
//
// Finally, the values are permuted. The permutation can be read as either:
//  - x0, x4, x2, x6, x7, x3, x5, x1 = x0, x1, x2, x3, x4, x5, x6, x7 (paper's form)
//  - x0, x1, x2, x3, x4, x5, x6, x7 = x0, x7, x2, x5, x1, x6, x3, x4 (sorted by LHS)
// The code below uses the second form to make it easier to merge adjacent stores.
// (Note that unlike in recursive FFT implementations, the permutation here is
// not always mapping indexes to their bit reversals.)
//
// As written above, the rotation requires four multiplications, but it can be
// reduced to three by refactoring (see [dctBox] below), and the scaling in
// stage 3 can be merged into the rotation constants, so the overall cost
// of a 1D FDCT is 11 multiplies.
//
// The 1D inverse DCT (IDCT) is the 1D FDCT run backward
// with all the basic operations inverted.

// dctBox implements a 3-multiply, 3-add rotation+scaling.
// Given x0, x1, k*cos θ, and k*sin θ, dctBox returns the
// rotated and scaled coordinates.
// (It is called dctBox because the rotate+scale operation
// is drawn as a box in Figures 1 and 2 in the paper.)
func dctBox(x0, x1, kcos, ksin int32) (y0, y1 int32) {
	// y0 = x0*kcos + x1*ksin
	// y1 = -x0*ksin + x1*kcos
	ksum := kcos * (x0 + x1)
	y0 = ksum + (ksin-kcos)*x1
	y1 = ksum - (kcos+ksin)*x0
	return y0, y1
}

// A block is an 8x8 input to a 2D DCT (either the FDCT or IDCT).
// The input is actually only 8x8 uint8 values, and the outputs are 8x8 int16,
// but it is convenient to use int32s for intermediate storage,
// so we define only a single block type of [8*8]int32.
//
// A 2D DCT is implemented as 1D DCTs over the rows and columns.
//
// dct_test.go defines a String method for nice printing in tests.
type block [blockSize]int32

const blockSize = 8 * 8

// Note on Numerical Precision
//
// The inputs to both the FDCT and IDCT are uint8 values stored in a block,
// and the outputs are int16s in the same block, but the overall operation
// uses int32 values as fixed-point intermediate values.
// In the code comments below, the notation “QN.M” refers to a
// signed value of 1+N+M significant jpegBits, one of which is the sign bit,
// and M of which hold fractional (sub-integer) precision.
// For example, 255 as a Q8.0 value is stored as int32(255),
// while 255 as a Q8.1 value is stored as int32(510),
// and 255.5 as a Q8.1 value is int32(511).
// The notation UQN.M refers to an unsigned value of N+M significant jpegBits.
// See https://en.wikipedia.org/wiki/Q_(number_format) for more.
//
// In general we only need to keep about 16 significant jpegBits, but it is more
// efficient and somewhat more precise to let unnecessary fractional jpegBits
// accumulate and shift them away in bulk rather than after every operation.
// As such, it is important to keep track of the number of fractional jpegBits
// in each variable at different points in the code, to avoid mistakes like
// adding numbers with different fractional precisions, as well as to keep
// track of the total number of jpegBits, to avoid overflow. A comment like:
//
//	// x[123] now Q8.2.
//
// means that x1, x2, and x3 are all Q8.2 (11-bit) values.
// Keeping extra precision jpegBits also reduces the size of the errors introduced
// by using right shift to approximate rounded division.

// Constants needed for the implementation.
// These are all 60-bit precision fixed-point constants.
// The function c(val, b) rounds the constant to b jpegBits.
// c is simple enough that calls to it with constant args
// are inlined and constant-propagated down to an inline constant.
// Each constant is commented with its Ivy definition (see robpike.io/ivy),
// using this scaling helper function:
//
//	op fix x = floor 0.5 + x * 2**60
const (
	cos1          = 1130768441178740757 // fix cos 1*pi/16
	sin1          = 224923827593068887  // fix sin 1*pi/16
	cos3          = 958619196450722178  // fix cos 3*pi/16
	sin3          = 640528868967736374  // fix sin 3*pi/16
	sqrt2         = 1630477228166597777 // fix sqrt 2
	sqrt2_cos6    = 623956622067911264  // fix (sqrt 2)*cos 6*pi/16
	sqrt2_sin6    = 1506364539328854985 // fix (sqrt 2)*sin 6*pi/16
	sqrt2inv      = 815238614083298888  // fix 1/sqrt 2
	sqrt2inv_cos6 = 311978311033955632  // fix (1/sqrt 2)*cos 6*pi/16
	sqrt2inv_sin6 = 753182269664427492  // fix (1/sqrt 2)*sin 6*pi/16
)

func c(x uint64, jpegBits int) int32 {
	return int32((x + (1 << (59 - jpegBits))) >> (60 - jpegBits))
}

// fdct implements the forward DCT.
// Inputs are UQ8.0; outputs are Q13.0.
func idct(b *block) {
	// A 2D IDCT is a 1D IDCT on rows followed by columns.
	idctRows(b)
	idctCols(b)
}

// idctRows applies the 1D IDCT to the rows of b.
// Inputs are UQ8.0; outputs are Q9.20.
func idctRows(b *block) {
	for i := range 8 {
		x := b[8*i : 8*i+8 : 8*i+8]
		x0 := x[0]
		x7 := x[1]
		x2 := x[2]
		x5 := x[3]
		x1 := x[4]
		x6 := x[5]
		x3 := x[6]
		x4 := x[7]

		// Run FDCT backward.
		// Independent operations have been reordered somewhat
		// to make precision tracking easier.
		//
		// Note that “x0, x1 = x0+x1, x0-x1” is now a reverse butterfly
		// and carries with it an implicit divide by two: the extra bit
		// is added to the precision, not the value size.

		// x[01234567] are UQ8.0 in [0, 255].

		// Stages 4, 3, 2: x0, x1, x2, x3.

		x0 <<= 17
		x1 <<= 17
		// x0, x1 now UQ8.17.
		x0, x1 = x0+x1, x0-x1
		// x0 now UQ8.18 in [0, 255].
		// x1 now Q7.18 in [-127½, 127½].

		// Note: (1/sqrt 2)*((cos 6*pi/16)+(sin 6*pi/16)) < 0.924, so no new high bit.
		x2, x3 = dctBox(x2, x3, c(sqrt2inv_cos6, 18), -c(sqrt2inv_sin6, 18))
		// x[23] now Q8.18 in [-236, 236].
		x1, x2 = x1+x2, x1-x2
		x0, x3 = x0+x3, x0-x3
		// x[0123] now Q8.19 in [-246, 246].

		// Stages 4, 3, 2: x4, x5, x6, x7.

		x4 <<= 7
		x7 <<= 7
		// x[47] now UQ8.7
		x7, x4 = x7+x4, x7-x4
		// x7 now UQ8.8 in [0, 255].
		// x4 now Q7.8 in [-127½, 127½].

		x6 = x6 * c(sqrt2inv, 8)
		x5 = x5 * c(sqrt2inv, 8)
		// x[56] now UQ8.8 in [0, 181].
		// Note that 1/√2 has five 0s in its binary representation after
		// the 8th bit, so this multipliy is actually producing 12 jpegBits of precision.

		x7, x5 = x7+x5, x7-x5
		x4, x6 = x4+x6, x4-x6
		// x[4567] now Q8.9 in [-218, 218].

		x4, x7 = dctBox(x4>>2, x7>>2, c(cos3, 12), -c(sin3, 12))
		x5, x6 = dctBox(x5>>2, x6>>2, c(cos1, 12), -c(sin1, 12))
		// x[4567] now Q9.19 in [-303, 303].

		// Stage 1.

		x0, x7 = x0+x7, x0-x7
		x1, x6 = x1+x6, x1-x6
		x2, x5 = x2+x5, x2-x5
		x3, x4 = x3+x4, x3-x4
		// x[01234567] now Q9.20 in [-275, 275].

		// Note: we don't need all 20 jpegBits of “precision”,
		// but it is faster to let idctCols shift it away as part
		// of other operations rather than downshift here.

		x[0] = x0
		x[1] = x1
		x[2] = x2
		x[3] = x3
		x[4] = x4
		x[5] = x5
		x[6] = x6
		x[7] = x7
	}
}

// idctCols applies the 1D IDCT to the columns of b.
// Inputs are Q9.20.
// Outputs are Q10.3. That is, the result is the IDCT*8.
func idctCols(b *block) {
	for i := range 8 {
		x0 := b[0*8+i]
		x7 := b[1*8+i]
		x2 := b[2*8+i]
		x5 := b[3*8+i]
		x1 := b[4*8+i]
		x6 := b[5*8+i]
		x3 := b[6*8+i]
		x4 := b[7*8+i]

		// x[012345678] are Q9.20.

		// Start by adding 0.5 to x0 (the incoming DC signal).
		// The butterflies will add it to all the other values,
		// and then the final shifts will round properly.
		x0 += 1 << 19

		// Stages 4, 3, 2: x0, x1, x2, x3.

		x0, x1 = (x0+x1)>>2, (x0-x1)>>2
		// x[01] now Q9.19.
		// Note: (1/sqrt 2)*((cos 6*pi/16)+(sin 6*pi/16)) < 1, so no new high bit.
		x2, x3 = dctBox(x2>>13, x3>>13, c(sqrt2inv_cos6, 12), -c(sqrt2inv_sin6, 12))
		// x[0123] now Q9.19.

		x1, x2 = x1+x2, x1-x2
		x0, x3 = x0+x3, x0-x3
		// x[0123] now Q9.20.

		// Stages 4, 3, 2: x4, x5, x6, x7.

		x7, x4 = x7+x4, x7-x4
		// x[47] now Q9.21.

		x5 = (x5 >> 13) * c(sqrt2inv, 14)
		x6 = (x6 >> 13) * c(sqrt2inv, 14)
		// x[56] now Q9.21.

		x7, x5 = x7+x5, x7-x5
		x4, x6 = x4+x6, x4-x6
		// x[4567] now Q9.22.

		x4, x7 = dctBox(x4>>14, x7>>14, c(cos3, 12), -c(sin3, 12))
		x5, x6 = dctBox(x5>>14, x6>>14, c(cos1, 12), -c(sin1, 12))
		// x[4567] now Q10.20.

		x0, x7 = x0+x7, x0-x7
		x1, x6 = x1+x6, x1-x6
		x2, x5 = x2+x5, x2-x5
		x3, x4 = x3+x4, x3-x4
		// x[01234567] now Q10.21.

		x0 >>= 18
		x1 >>= 18
		x2 >>= 18
		x3 >>= 18
		x4 >>= 18
		x5 >>= 18
		x6 >>= 18
		x7 >>= 18
		// x[01234567] now Q10.3.

		b[0*8+i] = x0
		b[1*8+i] = x1
		b[2*8+i] = x2
		b[3*8+i] = x3
		b[4*8+i] = x4
		b[5*8+i] = x5
		b[6*8+i] = x6
		b[7*8+i] = x7
	}
}
