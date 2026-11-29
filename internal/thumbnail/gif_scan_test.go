package thumbnail

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"math/rand/v2"
	"testing"
	"testing/iotest"

	wuffs "github.com/lbe/wuffs-wasm"
)

// noiseGIF returns an n-frame w×h GIF of random pixels, which LZW cannot
// compress, so the file is much larger than one decoded frame.
func noiseGIF(t *testing.T, n, w, h int) []byte {
	t.Helper()
	pal := make(color.Palette, 256)
	for i := range pal {
		pal[i] = color.RGBA{uint8(i), uint8(255 - i), uint8(i * 7), 255}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	anim := &gif.GIF{Config: image.Config{ColorModel: pal, Width: w, Height: h}}
	for range n {
		frame := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for i := range frame.Pix {
			frame.Pix[i] = uint8(rng.Uint32())
		}
		anim.Image = append(anim.Image, frame)
		anim.Delay = append(anim.Delay, 10)
	}
	return encoded(t, func(b *bytes.Buffer) error { return gif.EncodeAll(b, anim) })
}

// gifWithComment returns data with an n-byte comment before its first block.
func gifWithComment(t *testing.T, data []byte, n int) []byte {
	t.Helper()
	pos := gifHeaderBytes + gifTableBytes(data[10])
	out := append(bytes.Clone(data[:pos]), 0x21, 0xfe)
	for n > 0 {
		k := min(n, 255)
		out = append(out, byte(k))
		out = append(out, bytes.Repeat([]byte{'c'}, k)...)
		n -= k
	}
	out = append(out, 0)
	return append(out, data[pos:]...)
}

// twoFrameGIF returns a GIF whose first frame has a local palette and lies
// inside the canvas, followed by a second frame.
func twoFrameGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{0, 0, 0, 255}, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}}
	local := color.Palette{color.RGBA{0, 255, 0, 255}, color.RGBA{255, 255, 0, 255}}
	first := image.NewPaletted(image.Rect(5, 4, 25, 20), local)
	for y := 4; y < 20; y++ {
		for x := 5; x < 25; x++ {
			first.SetColorIndex(x, y, uint8((x+y)%2))
		}
	}
	return encoded(t, func(b *bytes.Buffer) error {
		return gif.EncodeAll(b, &gif.GIF{
			Image:  []*image.Paletted{first, image.NewPaletted(image.Rect(0, 0, 40, 30), pal)},
			Delay:  []int{10, 10},
			Config: image.Config{ColorModel: pal, Width: 40, Height: 30},
		})
	})
}

// singleFrameGIF returns an 8×8 one-frame GIF.
func singleFrameGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	return encoded(t, func(b *bytes.Buffer) error {
		return gif.Encode(b, image.NewPaletted(image.Rect(0, 0, 8, 8), pal), nil)
	})
}

func TestGIFScannerFindsFirstFrameEnd(t *testing.T) {
	single := singleFrameGIF(t)
	animated := noiseGIF(t, 3, 64, 48)
	for name, tt := range map[string]struct {
		data []byte
		want int
	}{
		// A one-frame GIF's image data ends just before its trailer byte.
		"one frame":     {single, len(single) - 1},
		"local palette": {twoFrameGIF(t), -1},
		"noise":         {animated, -1},
		"comment first": {gifWithComment(t, animated, 1000), -1},
	} {
		t.Run(name, func(t *testing.T) {
			var whole gifScanner
			end, ok := whole.scan(tt.data)
			if !ok || end <= 0 || end >= len(tt.data) {
				t.Fatalf("scan = %d, %v; want an end inside the %d-byte file", end, ok, len(tt.data))
			}
			if tt.want >= 0 && end != tt.want {
				t.Errorf("scan = %d, want %d", end, tt.want)
			}
			// The bytes before end are a GIF whose first frame decodes.
			if _, err := gif.Decode(bytes.NewReader(append(bytes.Clone(tt.data[:end]), gifTrailer))); err != nil {
				t.Errorf("first %d bytes plus a trailer: %v", end, err)
			}

			var bytewise gifScanner
			for n := 1; n <= len(tt.data); n++ {
				got, ok := bytewise.scan(tt.data[:n])
				if !ok {
					t.Fatalf("scan of the first %d bytes: not a GIF", n)
				}
				if got != 0 {
					if got != end {
						t.Errorf("byte by byte: scan = %d after %d bytes, want %d", got, n, end)
					}
					return
				}
			}
			t.Fatal("byte by byte: no end found")
		})
	}
}

func TestGIFScannerRejects(t *testing.T) {
	single := singleFrameGIF(t)
	for name, data := range map[string][]byte{
		"PNG signature":       {0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 0},
		"bad version":         append([]byte("GIF90a"), single[6:]...),
		"trailer before data": append(bytes.Clone(single[:13+gifTableBytes(single[10])]), gifTrailer),
		"unknown block":       append(bytes.Clone(single[:13+gifTableBytes(single[10])]), 0x99),
	} {
		t.Run(name, func(t *testing.T) {
			var s gifScanner
			if end, ok := s.scan(data); ok {
				t.Errorf("scan = %d, true; want not a GIF", end)
			}
		})
	}
}

// A GIF cut inside its first frame has no end yet.
func TestGIFScannerNeedsMore(t *testing.T) {
	data := twoFrameGIF(t)
	var whole gifScanner
	end, _ := whole.scan(data)
	for _, n := range []int{3, 12, 13, end - 1} {
		var s gifScanner
		if got, ok := s.scan(data[:n]); got != 0 || !ok {
			t.Errorf("scan of the first %d bytes = %d, %v; want 0, true", n, got, ok)
		}
	}
}

// Read keeps a GIF only through its first frame, with a trailer, hashes the
// whole file, and the kept bytes decode to the file's first frame.
func TestReadKeepsGIFFirstFrame(t *testing.T) {
	animated := noiseGIF(t, 4, 320, 240)
	readers := map[string]func([]byte) io.Reader{
		"whole reads":    func(d []byte) io.Reader { return bytes.NewReader(d) },
		"one-byte reads": func(d []byte) io.Reader { return iotest.OneByteReader(bytes.NewReader(d)) },
		"half reads":     func(d []byte) io.Reader { return iotest.HalfReader(bytes.NewReader(d)) },
	}
	for name, data := range map[string][]byte{
		"local palette": twoFrameGIF(t),
		"noise":         animated,
		"comment first": gifWithComment(t, animated, 1000),
	} {
		var s gifScanner
		end, ok := s.scan(data)
		if !ok || end <= 0 {
			t.Fatalf("%s: scan = %d, %v", name, end, ok)
		}
		wantKept := append(bytes.Clone(data[:end]), gifTrailer)
		sum := md5.Sum(data)
		wantMD5 := hex.EncodeToString(sum[:])
		want, err := gif.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		for readerName, reader := range readers {
			t.Run(name+", "+readerName, func(t *testing.T) {
				p := newPool(t)
				g := p.Get()
				defer p.Put(g)
				kept, err := g.Read(t.Context(), reader(data), int64(len(data)))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(kept, wantKept) {
					t.Fatalf("Read kept %d bytes, want the %d through the first frame and a trailer", len(kept), len(wantKept))
				}
				got, err := g.decodeWuffs(t.Context(), wuffs.FormatGIF)
				if err != nil {
					t.Fatal(err)
				}
				samePixels(t, got, want)
				thumb, md5Hex, _, err := g.GenerateThumbnailAndHashes(t.Context(), want.Bounds().Dx(), want.Bounds().Dy())
				if err != nil {
					t.Fatal(err)
				}
				PutBytesBuffer(thumb)
				if md5Hex != wantMD5 {
					t.Errorf("MD5 = %s, want the whole file's %s", md5Hex, wantMD5)
				}
			})
		}
	}
}

// Read keeps the whole file when it is not a GIF, when its GIF blocks cannot
// be followed, and when it ends inside the first frame.
func TestReadKeepsWholeFile(t *testing.T) {
	single := singleFrameGIF(t)
	two := twoFrameGIF(t)
	var s gifScanner
	end, _ := s.scan(two)
	for name, data := range map[string][]byte{
		"PNG":           encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, gradient(40, 30)) }),
		"unknown block": append(bytes.Clone(single[:13+gifTableBytes(single[10])]), 0x99, 1, 2, 3),
		"cut in frame":  two[:end-1],
	} {
		t.Run(name, func(t *testing.T) {
			p := newPool(t)
			g := p.Get()
			defer p.Put(g)
			kept, err := g.Read(t.Context(), iotest.HalfReader(bytes.NewReader(data)), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(kept, data) {
				t.Errorf("Read kept %d of %d bytes, want the whole file", len(kept), len(data))
			}
		})
	}
}

// A GIF much larger than its first frame is read without the oversized slot,
// and its in-flight charge drops to the bytes kept.
func TestReadLargeGIFKeepsLittle(t *testing.T) {
	data := noiseGIF(t, 120, 320, 240)
	if len(data) <= sourceRetainBytes {
		t.Fatalf("fixture is %d bytes, want more than the %d retained", len(data), sourceRetainBytes)
	}
	p := newPool(t)
	g := p.Get()
	defer p.Put(g)
	kept, err := g.Read(t.Context(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if g.oversized {
		t.Error("the oversized slot was taken")
	}
	if cap(kept) > sourceRetainBytes {
		t.Errorf("kept buffer has capacity %d, want at most %d", cap(kept), sourceRetainBytes)
	}
	if want := max(int64(cap(kept)), readChunk); g.inflight != want {
		t.Errorf("in-flight charge = %d after the first frame, want %d", g.inflight, want)
	}
	if !p.inflight.TryAcquire(inflightBytes - g.inflight) {
		t.Fatal("the rest of the in-flight budget is not free")
	}
	p.inflight.Release(inflightBytes - g.inflight)
}
