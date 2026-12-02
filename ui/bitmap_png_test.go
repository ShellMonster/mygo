package ui

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"slices"
	"testing"
)

func benchmarkPNG2000(t testing.TB) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2000, 2000))
	for y := range 2000 {
		for x := range 2000 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x + y), A: 200})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func BenchmarkDecodeBitmapScaledPNG(b *testing.B) {
	data := benchmarkPNG2000(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		bm, err := DecodeBitmapScaled(data, 200)
		if err != nil {
			b.Fatal(err)
		}
		if bm.w != 200 || bm.h != 200 {
			b.Fatalf("got %d×%d, want 200×200", bm.w, bm.h)
		}
	}
}

func TestStreamPNGMatchesShrinkImage(t *testing.T) {
	for _, tc := range []struct {
		w, h, maxSide int
	}{
		{37, 53, 11},
		{53, 37, 11},
		{37, 37, 11},
		{7, 5, 1},
	} {
		src := image.NewNRGBA(image.Rect(0, 0, tc.w, tc.h))
		for y := range tc.h {
			for x := range tc.w {
				src.SetNRGBA(x, y, color.NRGBA{
					R: uint8(3*x + 17*y), G: uint8(11*x + 5*y), B: uint8(7*x + 13*y), A: uint8(1 + (x*29+y*17)%255),
				})
			}
		}
		data := encodePNG(t, src)
		got, err := DecodeBitmapScaled(data, tc.maxSide)
		if err != nil {
			t.Fatalf("%d×%d: %v", tc.w, tc.h, err)
		}
		full, err := decodeImage(data)
		if err != nil {
			t.Fatal(err)
		}
		want := shrinkImage(full, tc.maxSide)
		if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
			for i := range min(len(got.img.Pix), len(want.Pix)) {
				if got.img.Pix[i] != want.Pix[i] {
					t.Errorf("%d×%d -> %d: pixel byte %d got %d want %d, got %d×%d", tc.w, tc.h, tc.maxSide, i, got.img.Pix[i], want.Pix[i], got.w, got.h)
					break
				}
			}
		}
	}
}

func TestStreamPNGColorTypes(t *testing.T) {
	images := []image.Image{
		func() image.Image {
			img := image.NewGray(image.Rect(0, 0, 19, 13))
			for y := range 13 {
				for x := range 19 {
					img.SetGray(x, y, color.Gray{Y: uint8(x*13 + y*7)})
				}
			}
			return img
		}(),
		func() image.Image {
			img := image.NewGray16(image.Rect(0, 0, 19, 13))
			for y := range 13 {
				for x := range 19 {
					img.SetGray16(x, y, color.Gray16{Y: uint16(x*3000 + y*1700)})
				}
			}
			return img
		}(),
		func() image.Image {
			img := image.NewRGBA64(image.Rect(0, 0, 19, 13))
			for y := range 13 {
				for x := range 19 {
					img.SetRGBA64(x, y, color.RGBA64{R: uint16(x * 3000), G: uint16(y * 5000), B: uint16(x * y * 700), A: uint16(20000 + x*2000)})
				}
			}
			return img
		}(),
		func() image.Image {
			palette := color.Palette{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 100}, color.RGBA{0, 0, 255, 0}}
			img := image.NewPaletted(image.Rect(0, 0, 19, 13), palette)
			for y := range 13 {
				for x := range 19 {
					img.SetColorIndex(x, y, uint8((x+y)%len(palette)))
				}
			}
			return img
		}(),
	}
	for _, src := range images {
		data := encodePNG(t, src)
		got, err := DecodeBitmapScaled(data, 7)
		if err != nil {
			t.Fatalf("%T: %v", src, err)
		}
		full, err := decodeImage(data)
		if err != nil {
			t.Fatal(err)
		}
		want := shrinkImage(full, 7)
		if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
			t.Errorf("%T pixels differ", src)
		}
	}
	for _, tc := range []struct {
		name, data string
	}{
		{"gray-tRNS", string(rawColorPNG(8, 0, []byte{0, 10, 100, 30, 100, 50, 70, 90}, nil, []byte{0, 100}))},
		{"rgb-tRNS", string(rawColorPNG(8, 2, []byte{0, 10, 20, 30, 100, 120, 140, 50, 60, 70, 80, 90, 100}, nil, []byte{0, 100, 0, 120, 0, 140}))},
		{"gray16-tRNS", string(rawColorPNG(16, 0, []byte{0, 0, 10, 1, 100, 2, 0, 3, 100}, nil, []byte{1, 100}))},
		{"rgb16-tRNS", string(rawColorPNG(16, 2, []byte{0, 0, 10, 1, 20, 2, 30, 1, 100, 2, 120, 2, 140, 3, 0, 4, 0, 5, 0}, nil, []byte{1, 100, 2, 120, 2, 140}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.data)
			got, err := DecodeBitmapScaled(data, 2)
			if err != nil {
				t.Fatal(err)
			}
			full, err := decodeImage(data)
			if err != nil {
				t.Fatal(err)
			}
			want := shrinkImage(full, 2)
			if !slices.Equal(got.img.Pix, want.Pix) {
				t.Fatalf("pixels differ: got %v want %v", got.img.Pix, want.Pix)
			}
		})
	}
}

func TestStreamPNGFiltersAndMultipleIDAT(t *testing.T) {
	for filter := byte(0); filter <= 4; filter++ {
		data := filteredPNG(17, 13, filter)
		got, err := DecodeBitmapScaled(data, 7)
		if err != nil {
			t.Fatalf("filter %d: %v", filter, err)
		}
		full, err := decodeImage(data)
		if err != nil {
			t.Fatal(err)
		}
		want := shrinkImage(full, 7)
		if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
			t.Errorf("filter %d pixels differ", filter)
		}
	}
}

func TestStreamPNGRejectsCorruptData(t *testing.T) {
	data := encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 20, 20)))
	for name, corrupt := range map[string][]byte{
		"crc": func() []byte {
			out := slices.Clone(data)
			out[len(out)-1] ^= 1
			return out
		}(),
		"truncated": data[:len(data)-3],
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeBitmapScaled(corrupt, 5); err == nil {
				t.Fatal("accepted corrupt PNG")
			}
		})
	}
}

func TestStreamPNGRejectsTrailingIDATData(t *testing.T) {
	data := mutatePNGChunk(encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 20, 20))), "IDAT", func(payload []byte) []byte {
		return append(slices.Clone(payload), 0xde, 0xad, 0xbe, 0xef)
	})
	if _, err := DecodeBitmapScaled(data, 5); err == nil {
		t.Fatal("accepted trailing IDAT data")
	}
}

func TestStreamPNGRejectsPLTEAfterTRNS(t *testing.T) {
	data := rawColorPNG(8, 2, []byte{0, 255, 0, 0, 0, 255, 0}, []byte{1, 2, 3}, []byte{0, 0, 0, 0, 0, 0})
	data = reorderPNGChunks(data, "IHDR", "tRNS", "PLTE", "IDAT", "IEND")

	if _, err := png.Decode(bytes.NewReader(data)); err == nil {
		t.Fatal("image/png accepted PLTE after tRNS")
	}
	if _, err := DecodeBitmapScaled(data, 1); err == nil {
		t.Fatal("DecodeBitmapScaled accepted PLTE after tRNS")
	}
}

func TestStreamPNGChunkHandling(t *testing.T) {
	base := encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 20, 20)))
	for _, tc := range []struct {
		name    string
		chunk   string
		wantErr bool
	}{
		{name: "unknown critical", chunk: "ABCD", wantErr: true},
		{name: "unknown ancillary", chunk: "abcd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := insertPNGChunkAfterIHDR(base, pngChunk(tc.chunk, []byte("payload")))
			_, err := DecodeBitmapScaled(data, 5)
			if tc.wantErr {
				if err == nil {
					t.Fatal("accepted unknown critical chunk")
				}
				return
			}
			if err != nil {
				t.Fatalf("rejected unknown ancillary chunk: %v", err)
			}
		})
	}
}

func TestStreamPNGAllocations(t *testing.T) {
	data := benchmarkPNG2000(t)
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := DecodeBitmapScaled(data, 200); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 4<<20 {
		t.Fatalf("streaming decode allocated %d bytes/op", got)
	}
}

func encodePNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func filteredPNG(w, h int, filter byte) []byte {
	bpp := 4
	previous := make([]byte, w*bpp)
	var raw bytes.Buffer
	for y := 0; y < h; y++ {
		source := make([]byte, w*bpp)
		for x := 0; x < w; x++ {
			source[4*x+0] = uint8(7*x + 13*y)
			source[4*x+1] = uint8(11*x + 5*y)
			source[4*x+2] = uint8(3*x + 17*y)
			source[4*x+3] = uint8(31 + x + 9*y)
		}
		encoded := make([]byte, len(source))
		for i := range source {
			left, up, upLeft := byte(0), previous[i], byte(0)
			if i >= bpp {
				left, upLeft = source[i-bpp], previous[i-bpp]
			}
			var predictor byte
			switch filter {
			case 0:
			case 1:
				predictor = left
			case 2:
				predictor = up
			case 3:
				predictor = byte((int(left) + int(up)) / 2)
			case 4:
				predictor = paethPNG(left, up, upLeft)
			}
			encoded[i] = source[i] - predictor
		}
		raw.WriteByte(filter)
		raw.Write(encoded)
		previous = source
	}
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8], ihdr[9], ihdr[10], ihdr[11], ihdr[12] = 8, 6, 0, 0, 0
	data := append([]byte{}, pngSignature...)
	data = append(data, pngChunk("IHDR", ihdr)...)
	idat := compressed.Bytes()
	mid := len(idat) / 2
	data = append(data, pngChunk("IDAT", idat[:mid])...)
	data = append(data, pngChunk("IDAT", idat[mid:])...)
	data = append(data, pngChunk("IEND", nil)...)
	return data
}

func pngChunk(kind string, payload []byte) []byte {
	chunk := make([]byte, 8+len(payload)+4)
	binary.BigEndian.PutUint32(chunk, uint32(len(payload)))
	copy(chunk[4:8], kind)
	copy(chunk[8:], payload)
	h := crc32.NewIEEE()
	_, _ = h.Write(chunk[4 : 8+len(payload)])
	binary.BigEndian.PutUint32(chunk[8+len(payload):], h.Sum32())
	return chunk
}

func mutatePNGChunk(data []byte, kind string, mutate func([]byte) []byte) []byte {
	out := append([]byte{}, data[:len(pngSignature)]...)
	for off := len(pngSignature); off < len(data); {
		length := int(binary.BigEndian.Uint32(data[off:]))
		end := off + 12 + length
		payload := data[off+8 : off+8+length]
		if string(data[off+4:off+8]) == kind {
			payload = mutate(payload)
		}
		out = append(out, pngChunk(string(data[off+4:off+8]), payload)...)
		off = end
	}
	return out
}

func insertPNGChunkAfterIHDR(data, chunk []byte) []byte {
	ihdrLength := int(binary.BigEndian.Uint32(data[len(pngSignature):]))
	ihdrEnd := len(pngSignature) + 12 + ihdrLength
	out := make([]byte, 0, len(data)+len(chunk))
	out = append(out, data[:ihdrEnd]...)
	out = append(out, chunk...)
	out = append(out, data[ihdrEnd:]...)
	return out
}

func rawColorPNG(depth byte, colorType byte, raw, palette, transparent []byte) []byte {
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	pixelBytes := 1
	if colorType == 2 {
		pixelBytes = 3
	}
	if depth == 16 {
		pixelBytes *= 2
	}
	width := (len(raw) - 1) / pixelBytes
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, uint32(width))
	binary.BigEndian.PutUint32(ihdr[4:], 1)
	ihdr[8], ihdr[9], ihdr[10], ihdr[11], ihdr[12] = depth, colorType, 0, 0, 0
	data := append([]byte{}, pngSignature...)
	data = append(data, pngChunk("IHDR", ihdr)...)
	if palette != nil {
		data = append(data, pngChunk("PLTE", palette)...)
	}
	if transparent != nil {
		data = append(data, pngChunk("tRNS", transparent)...)
	}
	data = append(data, pngChunk("IDAT", compressed.Bytes())...)
	return append(data, pngChunk("IEND", nil)...)
}

func reorderPNGChunks(data []byte, order ...string) []byte {
	chunks := make(map[string][]byte, len(order))
	for off := len(pngSignature); off < len(data); {
		length := int(binary.BigEndian.Uint32(data[off:]))
		end := off + 12 + length
		kind := string(data[off+4 : off+8])
		chunks[kind] = slices.Clone(data[off:end])
		off = end
	}
	out := append([]byte{}, pngSignature...)
	for _, kind := range order {
		out = append(out, chunks[kind]...)
	}
	return out
}
