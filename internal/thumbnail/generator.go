package thumbnail

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sync"
	"sync/atomic"

	wuffs "github.com/lbe/wuffs-wasm"
	"golang.org/x/image/draw"
	"golang.org/x/sync/semaphore"
)

// RetainedBytes is the most scratch memory all Generators keep between files.
const RetainedBytes = 256 << 20

// DecodeBudgetBytes is the most memory decodes that do not fit the retained
// decode memory use at once, as estimated before each decode. A decode
// estimated at more than the budget takes all of it and runs alone.
const DecodeBudgetBytes = 512 << 20

const (
	// A Generator keeps at most this much source buffer and this much decode
	// memory (decoded pixels plus the gallery canvas) between files. A larger
	// source is bounded by the in-flight budget, a larger decode by
	// DecodeBudgetBytes, and their memory is dropped after the file.
	sourceRetainBytes = 8 << 20
	decodeRetainBytes = 16 << 20

	// inflightBytes bounds the source bytes being read by all Generators at
	// once. Each file is charged its size from the walk, at least readChunk,
	// so a file this large or larger reads alone.
	inflightBytes = 192 << 20
	readChunk     = 32 << 10

	galleryCanvasBytes = galleryThumbMaxW * galleryThumbMaxH * 4
)

// Pool hands out Generators and owns the memory budgets they share.
type Pool struct {
	inflight *semaphore.Weighted
	decodes  *semaphore.Weighted // DecodeBudgetBytes
	retained atomic.Int64        // bytes kept by all Generators, at most RetainedBytes

	mu     sync.Mutex
	idle   []*Generator
	closed bool
}

// NewPool returns an empty pool.
func NewPool() *Pool {
	return &Pool{
		inflight: semaphore.NewWeighted(inflightBytes),
		decodes:  semaphore.NewWeighted(DecodeBudgetBytes),
	}
}

// Get returns an idle Generator or a new one. The caller owns it until Put.
func (p *Pool) Get() *Generator {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := len(p.idle); n > 0 {
		g := p.idle[n-1]
		p.idle[n-1] = nil
		p.idle = p.idle[:n-1]
		return g
	}
	return &Generator{pool: p, md5: md5.New()}
}

// Put ends g's current file and keeps g for reuse. After Close, g is
// released instead.
func (p *Pool) Put(g *Generator) {
	g.endFile()
	p.mu.Lock()
	closed := p.closed
	if !closed {
		p.idle = append(p.idle, g)
	}
	p.mu.Unlock()
	if closed {
		g.release()
	}
}

// Close releases every idle Generator's memory and decoder. A Generator still
// out is released when it is Put.
func (p *Pool) Close() {
	p.mu.Lock()
	idle := p.idle
	p.idle = nil
	p.closed = true
	p.mu.Unlock()
	for _, g := range idle {
		g.release()
	}
}

// retain charges n bytes against RetainedBytes and reports whether they fit.
// It never waits: a file that does not fit uses memory dropped after it.
func (p *Pool) retain(n int64) bool {
	for {
		used := p.retained.Load()
		if used+n > RetainedBytes {
			return false
		}
		if p.retained.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

// Generator makes the thumbnail and hashes for one file at a time. It keeps
// the file's bytes, and reuses its scratch memory and decoder for the next
// file. It is not safe for concurrent use.
type Generator struct {
	pool *Pool

	// Kept between files and charged to the pool's retention budget.
	source []byte // backing for data, up to sourceRetainBytes
	decode []byte // decoded PNG and GIF pixels
	canvas []byte // the gallery thumbnail's pixels

	// decoder is made on the first PNG or GIF and kept for later files. It is
	// closed after a failed Wuffs decode and at release.
	decoder *wuffs.Decoder
	probe   [1]byte   // reads past a full buffer
	md5     hash.Hash // MD5 of the current file, reset by Read

	// The current file.
	data         []byte         // the bytes kept by Read
	sum          [md5.Size]byte // MD5 of all the file's bytes
	inflight     int64          // charge held against the pool's in-flight budget
	decodeCharge int64          // charge held against the pool's decode budget
}

// Read reads the file from r, ending any file g read before, and hashes all of
// it. It keeps the whole file, except a GIF: the thumbnail is made from its
// first frame, so it keeps the GIF through its first image, followed by a
// trailer. A GIF whose blocks it cannot follow, or that ends inside its first
// image, is kept whole.
//
// size is the size seen by the walk: it sets the file's charge against the
// in-flight budget, taken before reading, and pre-sizes the buffer of a file
// that is not a GIF. A GIF's charge drops to the memory kept once its first
// image is read. The returned bytes belong to g until it is Put.
func (g *Generator) Read(ctx context.Context, r io.Reader, size int64) ([]byte, error) {
	g.endFile()
	weight := min(max(size, readChunk), inflightBytes)
	if err := g.pool.inflight.Acquire(ctx, weight); err != nil {
		return nil, err
	}
	g.inflight = weight
	g.md5.Reset()

	buf := g.source[:0]
	if cap(buf) < readChunk {
		buf = g.grow(buf, readChunk)
	}
	var gif gifScanner
	scanning := true  // the file may be a GIF whose first image is not yet read
	hashOnly := false // the GIF's first image is kept; the rest is only hashed
	for empty := 0; ; {
		var n int
		var readErr error
		switch {
		case hashOnly:
			// keepFirstImage left at least readChunk bytes free after the kept ones.
			n, readErr = r.Read(buf[len(buf):cap(buf)])
			g.md5.Write(buf[len(buf) : len(buf)+n])
		case len(buf) < cap(buf):
			n, readErr = r.Read(buf[len(buf):min(cap(buf), len(buf)+readChunk)])
			g.md5.Write(buf[len(buf) : len(buf)+n])
			buf = buf[:len(buf)+n]
		default:
			// The buffer is full, often because the walk size was exact. Grow
			// only if the file has more.
			if n, readErr = r.Read(g.probe[:]); n > 0 {
				buf = g.grow(buf, nextCapacity(len(buf)))
				g.md5.Write(g.probe[:])
				buf = append(buf, g.probe[0])
			}
		}
		if scanning {
			end, ok := gif.scan(buf)
			switch {
			case end > 0:
				buf = g.keepFirstImage(buf, end)
				scanning, hashOnly = false, true
			case !ok:
				// Not a GIF to cut: read the whole file, pre-sized by the walk.
				scanning = false
				if size > 0 && size <= inflightBytes && int(size) > cap(buf) {
					buf = g.grow(buf, int(size))
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
		if n > 0 {
			empty = 0
		} else if empty++; empty >= 100 {
			return nil, io.ErrNoProgress
		}
	}
	g.data = buf
	g.md5.Sum(g.sum[:0])
	return buf, nil
}

// keepFirstImage cuts buf after a GIF's first image, which ends at end, and
// appends a trailer, leaving at least readChunk bytes free after it for
// reading the rest of the file to hash. The file's in-flight charge drops to
// the buffer's capacity.
func (g *Generator) keepFirstImage(buf []byte, end int) []byte {
	buf = buf[:end]
	if cap(buf)-end < 1+readChunk {
		buf = g.grow(buf, end+1+readChunk)
	}
	buf = append(buf, gifTrailer)
	if keep := max(int64(cap(buf)), readChunk); keep < g.inflight {
		g.pool.inflight.Release(g.inflight - keep)
		g.inflight = keep
	}
	return buf
}

// nextCapacity returns the capacity to grow a full buffer of n bytes to:
// double, but no more than sourceRetainBytes while the file still fits in it.
func nextCapacity(n int) int {
	need := n + readChunk
	capacity := max(need, 2*n)
	if need <= sourceRetainBytes {
		capacity = min(capacity, sourceRetainBytes)
	}
	return capacity
}

// grow returns buf copied into a backing of the given capacity. A backing
// within sourceRetainBytes is kept for later files if the budget allows.
func (g *Generator) grow(buf []byte, capacity int) []byte {
	next := make([]byte, len(buf), capacity)
	copy(next, buf)
	if capacity <= sourceRetainBytes && g.pool.retain(int64(capacity-cap(g.source))) {
		g.source = next
	}
	return next
}

// chargeDecode charges the current file's decode, estimated to need need
// bytes, against the pool's decode budget, waiting until it fits. A decode
// that fits the retained decode memory is not charged, and one larger than
// the budget is charged all of it. A file already charged less gives its
// charge back before waiting, so no Generator waits while holding any.
func (g *Generator) chargeDecode(ctx context.Context, need int64) error {
	if need <= decodeRetainBytes {
		return nil
	}
	charge := min(need, DecodeBudgetBytes)
	if charge <= g.decodeCharge {
		return nil
	}
	g.releaseDecode()
	if err := g.pool.decodes.Acquire(ctx, charge); err != nil {
		return err
	}
	g.decodeCharge = charge
	return nil
}

// releaseDecode gives back the current file's decode charge.
func (g *Generator) releaseDecode() {
	if g.decodeCharge > 0 {
		g.pool.decodes.Release(g.decodeCharge)
		g.decodeCharge = 0
	}
}

// GenerateThumbnailAndHashes decodes the file read by Read, makes the gallery
// thumbnail, and returns the file's hashes: MD5 of all its bytes, from Read,
// and pHash of its decoded pixels. srcW and srcH are the image's dimensions. A pHash that cannot be
// computed is logged and returned as 0.
func (g *Generator) GenerateThumbnailAndHashes(ctx context.Context, srcW, srcH int) (thumb *bytes.Buffer, md5Hex string, phash int64, err error) {
	if g.data == nil {
		return nil, "", 0, errors.New("thumbnail: no file read")
	}
	if err = ctx.Err(); err != nil {
		return nil, "", 0, err
	}
	var src image.Image
	switch mime := http.DetectContentType(g.data); mime {
	case "image/png":
		src, err = g.decodeWuffs(ctx, wuffs.FormatPNG)
	case "image/gif":
		src, err = g.decodeWuffs(ctx, wuffs.FormatGIF)
	default:
		src, err = g.decodeOther(ctx, mime == "image/jpeg", srcW, srcH)
	}
	if err != nil {
		return nil, "", 0, err
	}
	if err = ctx.Err(); err != nil {
		return nil, "", 0, err
	}

	view := g.galleryCanvas(fitInsideBoxDims(galleryThumbMaxW, galleryThumbMaxH, src.Bounds().Dx(), src.Bounds().Dy()))
	draw.ApproxBiLinear.Scale(view, view.Bounds(), src, src.Bounds(), draw.Src, nil)
	thumb = GetBytesBuffer()
	if err = jpeg.Encode(thumb, view, nil); err != nil {
		PutBytesBuffer(thumb)
		return nil, "", 0, err
	}

	hash, phashErr := sourcePHash64(src)
	if phashErr != nil {
		slog.Error("GenerateThumbnailAndHashes source pHash", "err", phashErr)
		hash = 0
	}
	if err = ctx.Err(); err != nil {
		PutBytesBuffer(thumb)
		return nil, "", 0, err
	}
	return thumb, hex.EncodeToString(g.sum[:]), int64(hash), nil
}

// decodeOther decodes a JPEG or a format registered with the image package.
// The decode is charged its estimate first.
func (g *Generator) decodeOther(ctx context.Context, jpegFile bool, srcW, srcH int) (image.Image, error) {
	estimate, ok := estimateDecodeBytes(srcW, srcH, jpegFile)
	if !ok {
		return nil, fmt.Errorf("invalid decode dimensions %dx%d", srcW, srcH)
	}
	if jpegFile {
		// go-scaled-jpeg keeps a progressive frame's full coefficients
		// between scans.
		if f, ok := parseJPEGFrame(g.data); ok && f.progressive {
			coefficients, ok := progressiveCoefficientBytes(f)
			if !ok {
				return nil, fmt.Errorf("invalid progressive JPEG dimensions %dx%d", f.width, f.height)
			}
			estimate += coefficients
		}
	}
	if err := g.chargeDecode(ctx, estimate); err != nil {
		return nil, err
	}
	return decodeImage(g.data, jpegFile, srcW, srcH)
}

// estimateDecodeBytes returns the RGBA bytes a decode of a srcW×srcH image
// needs, at the DCT scale for a JPEG. ok is false when the dimensions are
// invalid or the size would overflow.
func estimateDecodeBytes(srcW, srcH int, jpegFile bool) (int64, bool) {
	if srcW < 1 || srcH < 1 || srcW > math.MaxInt/galleryThumbMaxW || srcH > math.MaxInt/galleryThumbMaxW {
		return 0, false
	}
	width, height := int64(srcW), int64(srcH)
	if jpegFile {
		dct := int64(chooseJPEGDCTSize(srcW, srcH))
		width, height = (width*dct+7)/8, (height*dct+7)/8
	}
	if width > math.MaxInt/4/height {
		return 0, false
	}
	return width * height * 4, true
}

// galleryCanvas returns a cleared w×h view at the origin of the 200×150 canvas
// the thumbnail is drawn into: g's retained canvas, or a new one when the
// budget is spent.
func (g *Generator) galleryCanvas(w, h int) *image.RGBA {
	if cap(g.canvas) == 0 && g.pool.retain(galleryCanvasBytes) {
		g.canvas = make([]byte, galleryCanvasBytes)
	}
	pix := g.canvas
	if pix == nil {
		pix = make([]byte, galleryCanvasBytes)
	}
	clear(pix)
	return &image.RGBA{Pix: pix, Stride: galleryThumbMaxW * 4, Rect: image.Rect(0, 0, w, h)}
}

// endFile releases the current file's in-flight and decode charges and its
// bytes. The decoder is kept for the next file.
func (g *Generator) endFile() {
	g.data = nil
	g.releaseDecode()
	if g.inflight > 0 {
		g.pool.inflight.Release(g.inflight)
		g.inflight = 0
	}
}

// release drops g's decoder and the memory it keeps between files.
func (g *Generator) release() {
	g.dropDecoder()
	g.pool.retained.Add(-int64(cap(g.source) + cap(g.decode) + cap(g.canvas)))
	g.source, g.decode, g.canvas = nil, nil, nil
}
