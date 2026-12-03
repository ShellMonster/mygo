package ui

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"

	"github.com/egoist/mygo/internal/scene"
)

func benchmarkJPEG2000(t testing.TB) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2000, 2000))
	for y := range 2000 {
		for x := range 2000 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x + y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func BenchmarkDecodeBitmapScaledJPEG(b *testing.B) {
	data := benchmarkJPEG2000(b)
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

func TestStreamJPEGMatchesShrinkImage(t *testing.T) {
	for _, tc := range []struct{ w, h, maxSide int }{
		{37, 53, 11},
		{53, 37, 11},
		{200, 133, 31},
		{200, 200, 20},
		{2000, 2000, 200},
	} {
		img := image.NewRGBA(image.Rect(0, 0, tc.w, tc.h))
		for y := range tc.h {
			for x := range tc.w {
				img.SetRGBA(x, y, color.RGBA{uint8(x * 7), uint8(y * 11), uint8(x + y), 255})
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			t.Fatal(err)
		}
		got, err := DecodeBitmapScaled(buf.Bytes(), tc.maxSide)
		if err != nil {
			t.Fatal(err)
		}
		want := shrinkImage(mustDecodeImage(t, buf.Bytes()), tc.maxSide)
		if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
			for i := range min(len(got.img.Pix), len(want.Pix)) {
				if got.img.Pix[i] != want.Pix[i] {
					t.Fatalf("%d×%d -> %d: byte %d got %d want %d", tc.w, tc.h, tc.maxSide, i, got.img.Pix[i], want.Pix[i])
				}
			}
			t.Fatalf("%d×%d -> %d: pixels differ", tc.w, tc.h, tc.maxSide)
		}
	}
}

func TestStreamJPEGOrientation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		w, h, maxSide int
	}{
		{name: "divisible", w: 160, h: 80, maxSide: 16},
		{name: "non-divisible", w: 37, h: 53, maxSide: 11},
		{name: "non-divisible-wide", w: 100, h: 30, maxSide: 30},
		{name: "non-divisible-square", w: 100, h: 100, maxSide: 33},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, tc.w, tc.h))
			for y := range tc.h {
				for x := range tc.w {
					img.SetRGBA(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), uint8(x + y), 255})
				}
			}
			for o := uint16(1); o <= 8; o++ {
				for _, bo := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
					data := withOrientation(t, img, o, bo)
					got, err := DecodeBitmapScaled(data, tc.maxSide)
					if err != nil {
						t.Fatalf("orientation %d: %v", o, err)
					}
					want := shrinkImage(mustDecodeImage(t, data), tc.maxSide)
					if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
						for i := range min(len(got.img.Pix), len(want.Pix)) {
							if got.img.Pix[i] != want.Pix[i] {
								t.Fatalf("orientation %d byte order %T: byte %d got %d want %d", o, bo, i, got.img.Pix[i], want.Pix[i])
							}
						}
						t.Fatalf("orientation %d byte order %T: pixels differ", o, bo)
					}
				}
			}
		})
	}
}

func TestStreamJPEGAllocations(t *testing.T) {
	data := benchmarkJPEG2000(t)
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := DecodeBitmapScaled(data, 200); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 4<<20 {
		t.Fatalf("streaming JPEG decode allocated %d bytes/op", got)
	}
}

func TestStreamJPEGGrayscaleAndMalformed(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 53, 37))
	for y := range 37 {
		for x := range 53 {
			gray.SetGray(x, y, color.Gray{Y: uint8(x*3 + y*7)})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, gray, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	got, err := DecodeBitmapScaled(data, 11)
	if err != nil {
		t.Fatal(err)
	}
	want := shrinkImage(mustDecodeImage(t, data), 11)
	if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
		t.Fatal("grayscale pixels differ")
	}
	for _, bad := range [][]byte{data[:len(data)-1], append([]byte(nil), data[:len(data)-7]...)} {
		if _, err := DecodeBitmapScaled(bad, 11); err == nil {
			t.Fatal("malformed JPEG decoded successfully")
		}
	}
}

func TestStreamJPEGRejectsHugeDimensionsBeforeAllocation(t *testing.T) {
	data := []byte{
		0xff, soiMarker,
		0xff, sof0Marker, 0, 17,
		8, 0xff, 0xff, 0xff, 0xff, 3,
		1, 0x11, 0,
		2, 0x11, 0,
		3, 0x11, 0,
	}
	if got, ok := decodeBitmapScaledJPEG(data, 65534); got != nil || ok {
		t.Fatalf("decodeBitmapScaledJPEG returned image=%v, ok=%v", got, ok)
	}
}

func mustDecodeImage(t *testing.T, data []byte) *scene.Image {
	t.Helper()
	s, err := decodeImage(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func assertScaledJPEGMatches(t *testing.T, data []byte, maxSide int) {
	t.Helper()
	got, err := DecodeBitmapScaled(data, maxSide)
	if err != nil {
		t.Fatal(err)
	}
	want := shrinkImage(mustDecodeImage(t, data), maxSide)
	if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
		t.Fatalf("got %d×%d, want %d×%d, pixels differ", got.w, got.h, want.W, want.H)
	}
}

func jpegSegment(data []byte, marker byte) (start, payload, end int, ok bool) {
	for i := 2; i+1 < len(data); {
		if data[i] != 0xff {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			return 0, 0, 0, false
		}
		m := data[i]
		i++
		if m == 0 || m == eoiMarker || rst0Marker <= m && m <= rst7Marker {
			continue
		}
		if i+2 > len(data) {
			return 0, 0, 0, false
		}
		n := int(data[i])<<8 | int(data[i+1])
		if n < 2 || i+n > len(data) {
			return 0, 0, 0, false
		}
		if m == marker {
			return i - 2, i + 2, i + n, true
		}
		if m == sosMarker {
			return 0, 0, 0, false
		}
		i += n
	}
	return 0, 0, 0, false
}

func TestStreamJPEGRGBMetadataFallsBack(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 53, 37))
	for y := range 37 {
		for x := range 53 {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 5), uint8(y * 7), uint8(x + y*3), 255})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	data := append([]byte(nil), encoded.Bytes()...)
	_, payload, _, ok := jpegSegment(data, sof0Marker)
	if !ok {
		t.Fatal("missing SOF0 segment")
	}
	data[payload+6], data[payload+9], data[payload+12] = 10, 20, 30
	_, sosPayload, _, ok := jpegSegment(data, sosMarker)
	if !ok {
		t.Fatal("missing SOS segment")
	}
	data[sosPayload+1], data[sosPayload+3], data[sosPayload+5] = 10, 20, 30
	assertScaledJPEGMatches(t, data, 11)
}

func TestStreamJPEGAdobeRGBFallsBack(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 53, 37))
	for y := range 37 {
		for x := range 53 {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 5), uint8(y * 7), uint8(x + y*3), 255})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	data := append([]byte(nil), encoded.Bytes()...)
	app14 := []byte{0xff, app14Marker, 0, 14, 'A', 'd', 'o', 'b', 'e', 0, 100, 0, 0, 0, 0, 0}
	rest := append([]byte(nil), data[2:]...)
	data = append(append([]byte(nil), data[:2]...), app14...)
	data = append(data, rest...)
	assertScaledJPEGMatches(t, data, 11)
}

func TestStreamJPEGRequiresQuantizationTables(t *testing.T) {
	data := benchmarkJPEG2000(t)
	start, _, end, ok := jpegSegment(data, dqtMarker)
	if !ok {
		t.Fatal("missing DQT segment")
	}
	data = append(append([]byte(nil), data[:start]...), data[end:]...)
	assertScaledJPEGMatches(t, data, 200)
}

func TestStreamJPEGRejectsOversubscribedHuffmanTable(t *testing.T) {
	data := benchmarkJPEG2000(t)
	_, payload, _, ok := jpegSegment(data, dhtMarker)
	if !ok {
		t.Fatal("missing DHT segment")
	}
	data[payload+1] = 3
	if _, err := jpeg.Decode(bytes.NewReader(data)); err == nil {
		t.Fatal("image/jpeg.Decode accepted oversubscribed DHT")
	}
	if _, err := DecodeBitmapScaled(data, 200); err == nil {
		t.Fatal("DecodeBitmapScaled accepted oversubscribed DHT")
	}
}

func TestStreamJPEGRestartFillBytes(t *testing.T) {
	data, err := base64.StdEncoding.DecodeString("/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAMCAgMCAgMDAwMEAwMEBQgFBQQEBQoHBwYIDAoMDAsKCwsNDhIQDQ4RDgsLEBYQERMUFRUVDA8XGBYUGBIUFRT/2wBDAQMEBAUEBQkFBQkUDQsNFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBT/wAARCAAQACADASIAAhEBAxEB/8QAHwAAAQUBAQEBAQEAAAAAAAAAAAECAwQFBgcICQoL/8QAtRAAAgEDAwIEAwUFBAQAAAF9AQIDAAQRBRIhMUEGE1FhByJxFDKBkaEII0KxwRVS0fAkM2JyggkKFhcYGRolJicoKSo0NTY3ODk6Q0RFRkdISUpTVFVWV1hZWmNkZWZnaGlqc3R1dnd4eXqDhIWGh4iJipKTlJWWl5iZmqKjpKWmp6ipqrKztLW2t7i5usLDxMXGx8jJytLT1NXW19jZ2uHi4+Tl5ufo6erx8vP09fb3+Pn6/8QAHwEAAwEBAQEBAQEBAQAAAAAAAAECAwQFBgcICQoL/8QAtREAAgECBAQDBAcFBAQAAQJ3AAECAxEEBSExBhJBUQdhcRMiMoEIFEKRobHBCSMzUvAVYnLRChYkNOEl8RcYGRomJygpKjU2Nzg5OkNERUZHSElKU1RVVldYWVpjZGVmZ2hpanN0dXZ3eHl6goOEhYaHiImKkpOUlZaXmJmaoqOkpaanqKmqsrO0tba3uLm6wsPExcbHyMnK0tPU1dbX2Nna4uPk5ebn6Onq8vP09fb3+Pn6/90ABAAB/9oADAMBAAIRAxEAPwD4i0L4S/d/c/pXoeh/CX7v7n9K+j9D+Ev3f3P6V3+lfC2O2hMssYSNRksRX2uS4iFGHtKklGMVdtuySW7b6JH5XkvH7bSUz//Q8k0r4Wx20JlljEaKMliKtr4Ak1aZQIClup+RMfqff+VfR6+AJNWmUCEpbqfkTH6n3/lXYaF8Jfu/uf0ryuJ/EmfEE/7LyuTWFi9Xs6jXV9oLouu76JfovDXGqpJTnP3vyP/Z")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(data); i++ {
		if data[i] == 0xff && rst0Marker <= data[i+1] && data[i+1] <= rst7Marker {
			withFill := append(append([]byte(nil), data[:i]...), append([]byte{0xff}, data[i:]...)...)
			assertScaledJPEGMatches(t, withFill, 11)

			wrong := append([]byte(nil), data...)
			wrong[i+1] = rst0Marker + 1
			if _, err := DecodeBitmapScaled(wrong, 11); err == nil {
				t.Fatal("DecodeBitmapScaled accepted wrong restart marker")
			}
			return
		}
	}
	t.Fatal("missing restart marker")
}

// TestStreamJPEGMatchesImageJPEG checks that every result accepted by the
// streaming decoder is byte-for-byte identical to image/jpeg followed by the
// normal shrink path, while malformed inputs have the same success decision.
func TestStreamJPEGMatchesImageJPEG(t *testing.T) {
	r := rand.New(rand.NewPCG(0x2732, 0x2750))
	for i := range 1000 {
		data, maxSide := randomJPEG(t, r)
		cases := [][]byte{data}
		if len(data) > 32 {
			cases = append(cases,
				data[:len(data)-1-r.IntN(min(24, len(data)-1))],
				data[:1+r.IntN(len(data)-1)],
			)
		}
		mutated := slices.Clone(data)
		mutated[r.IntN(len(mutated))] ^= byte(1 + r.IntN(255))
		cases = append(cases, mutated)
		badMarker := slices.Clone(data)
		badMarker[1] = 0xd7
		cases = append(cases, badMarker)
		for j, candidate := range cases {
			t.Run(strconv.Itoa(i)+"/"+strconv.Itoa(j), func(t *testing.T) {
				assertJPEGOutcomeMatchesImageJPEG(t, candidate, maxSide)
			})
		}
	}
}

func randomJPEG(t *testing.T, r *rand.Rand) ([]byte, int) {
	t.Helper()
	w, h := 1+r.IntN(96), 1+r.IntN(96)
	var src image.Image
	switch r.IntN(4) {
	case 0:
		gray := image.NewGray(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				gray.SetGray(x, y, color.Gray{Y: uint8(r.IntN(256))})
			}
		}
		src = gray
	default:
		ratios := []image.YCbCrSubsampleRatio{
			image.YCbCrSubsampleRatio444,
			image.YCbCrSubsampleRatio422,
			image.YCbCrSubsampleRatio420,
		}
		ycbcr := image.NewYCbCr(image.Rect(0, 0, w, h), ratios[r.IntN(len(ratios))])
		for y := range h {
			for x := range w {
				ycbcr.Y[y*ycbcr.YStride+x] = uint8(r.IntN(256))
				i := ycbcr.COffset(x, y)
				ycbcr.Cb[i], ycbcr.Cr[i] = uint8(r.IntN(256)), uint8(r.IntN(256))
			}
		}
		src = ycbcr
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, src, &jpeg.Options{Quality: 10 + r.IntN(91)}); err != nil {
		t.Fatal(err)
	}
	data := encoded.Bytes()
	if r.IntN(2) == 0 {
		data = withOrientation(t, src, uint16(1+r.IntN(8)), []binary.ByteOrder{binary.LittleEndian, binary.BigEndian}[r.IntN(2)])
	}
	maxSide := []int{0, 1, 2, 3, 7, 16, 32, 64, 128}[r.IntN(9)]
	return data, maxSide
}

func assertJPEGOutcomeMatchesImageJPEG(t *testing.T, data []byte, maxSide int) {
	t.Helper()
	want, wantErr := decodeImage(data)
	if wantErr == nil {
		want = shrinkImage(want, maxSide)
	}
	got, gotErr := DecodeBitmapScaled(data, maxSide)
	if (gotErr != nil) != (wantErr != nil) {
		t.Fatalf("success mismatch: DecodeBitmapScaled=%v, image/jpeg=%v", gotErr, wantErr)
	}
	if wantErr != nil {
		return
	}
	if got.w != want.W || got.h != want.H || !slices.Equal(got.img.Pix, want.Pix) {
		t.Fatalf("got %d×%d, want %d×%d, pixels differ", got.w, got.h, want.W, want.H)
	}
}
