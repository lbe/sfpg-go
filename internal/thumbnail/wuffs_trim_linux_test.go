package thumbnail

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	wuffs "github.com/lbe/wuffs-wasm"
)

// noisePNG returns a w×h PNG of random pixels.
func noisePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewPCG(3, 4))
	for i := range img.Pix {
		img.Pix[i] = uint8(rng.Uint32())
	}
	return encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, img) })
}

// pngWithText returns data with an n-byte tEXt chunk after IHDR.
func pngWithText(data []byte, n int) []byte {
	const ihdrEnd = 8 + 4 + 4 + 13 + 4
	body := append([]byte("tEXtComment\x00"), bytes.Repeat([]byte{'c'}, n)...)
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(body)-4))
	chunk = append(chunk, body...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(body))
	out := append(bytes.Clone(data[:ihdrEnd]), chunk...)
	return append(out, data[ihdrEnd:]...)
}

// vmRSS returns the process's resident set size in bytes.
func vmRSS(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(status)) {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kib, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(rest), " kB"))
			if err != nil {
				t.Fatal(err)
			}
			return kib << 10
		}
	}
	t.Fatal("no VmRSS in /proc/self/status")
	return 0
}

// A PNG whose file is large but whose image is small leaves no copy of the
// file resident in the decoder's guest memory after it is decoded.
func TestWuffsTrimsLargeSourceWithSmallImage(t *testing.T) {
	const w, h = 320, 240
	data := pngWithText(noisePNG(t, w, h), 3*wuffsTrimBytes)
	if len(data) <= 2*wuffsTrimBytes || w*h*4 > wuffsTrimBytes {
		t.Fatalf("fixture: %d-byte file with %d bytes of pixels does not have a large source and a small image", len(data), w*h*4)
	}
	p := newPool(t)
	g := p.Get()
	defer p.Put(g)
	generateOn(t, g)
	readInto(t, g, data)

	before := vmRSS(t)
	if _, err := g.decodeWuffs(t.Context(), wuffs.FormatPNG); err != nil {
		t.Fatal(err)
	}
	if grown := vmRSS(t) - before; grown > len(data)/2 {
		t.Errorf("RSS grew %d bytes decoding a %d-byte PNG, want under %d", grown, len(data), len(data)/2)
	}
}
