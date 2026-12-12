package thumbnail

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"testing"
	"testing/synctest"

	wuffs "github.com/lbe/wuffs-wasm"
)

// largePNG returns a PNG whose decoded pixels are more than the retained
// decode memory.
func largePNG(t *testing.T) (data []byte, w, h int) {
	t.Helper()
	w, h = 2100, 2100
	if w*h*4+galleryCanvasBytes <= decodeRetainBytes {
		t.Fatalf("fixture: %dx%d fits in the retained decode memory", w, h)
	}
	return encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, gradient(w, h)) }), w, h
}

// budgetLeft reports whether exactly want bytes of the decode budget are free.
func budgetLeft(p *Pool, want int64) bool {
	if !p.decodes.TryAcquire(want) {
		return false
	}
	defer p.decodes.Release(want)
	if want == DecodeBudgetBytes {
		return true
	}
	if p.decodes.TryAcquire(want + 1) {
		p.decodes.Release(want + 1)
		return false
	}
	return true
}

func TestChargeDecode(t *testing.T) {
	for name, tt := range map[string]struct {
		need, want int64
	}{
		"fits the retained memory": {decodeRetainBytes, 0},
		"larger":                   {decodeRetainBytes + 1, decodeRetainBytes + 1},
		"larger than the budget":   {2 * DecodeBudgetBytes, DecodeBudgetBytes},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPool(t)
			g := p.Get()
			if err := g.chargeDecode(t.Context(), tt.need); err != nil {
				t.Fatal(err)
			}
			if g.decodeCharge != tt.want {
				t.Errorf("charge = %d, want %d", g.decodeCharge, tt.want)
			}
			if !budgetLeft(p, DecodeBudgetBytes-tt.want) {
				t.Errorf("the budget left is not %d", DecodeBudgetBytes-tt.want)
			}
			p.Put(g)
			if !budgetLeft(p, DecodeBudgetBytes) {
				t.Error("the charge was not given back at Put")
			}
		})
	}
}

// A second decode of the same file charges only what it needs beyond the
// first, and the file's charge never shrinks.
func TestChargeDecodeAgain(t *testing.T) {
	p := newPool(t)
	g := p.Get()
	defer p.Put(g)
	for _, step := range []struct{ need, want int64 }{
		{20 << 20, 20 << 20},
		{40 << 20, 40 << 20},
		{30 << 20, 40 << 20},
	} {
		if err := g.chargeDecode(t.Context(), step.need); err != nil {
			t.Fatal(err)
		}
		if g.decodeCharge != step.want || !budgetLeft(p, DecodeBudgetBytes-step.want) {
			t.Errorf("after charging %d: charge = %d, want %d", step.need, g.decodeCharge, step.want)
		}
	}
}

// A Wuffs decode larger than the retained memory charges its pixels twice
// (in the guest and in Go), the format's work buffer and the guest's copy of
// the source.
func TestDecodeWuffsCharges(t *testing.T) {
	data, w, h := largePNG(t)
	p := newPool(t)
	g := p.Get()
	defer p.Put(g)
	readInto(t, g, data)
	if _, err := g.decodeWuffs(t.Context(), wuffs.FormatPNG); err != nil {
		t.Fatal(err)
	}
	if least := int64(2*w*h*4 + len(data)); g.decodeCharge < least || g.decodeCharge > DecodeBudgetBytes {
		t.Errorf("charge = %d, want from %d to %d", g.decodeCharge, least, DecodeBudgetBytes)
	}
}

// A decode that needs more than the retained memory waits while the budget
// is spent, until it is canceled.
func TestDecodeWaitsOnBudget(t *testing.T) {
	data, w, h := largePNG(t)
	p := newPool(t)
	g := p.Get()
	defer p.Put(g)
	generateOn(t, g) // makes the decoder outside the bubble
	readInto(t, g, data)
	if !p.decodes.TryAcquire(DecodeBudgetBytes) {
		t.Fatal("the budget is not free")
	}
	defer p.decodes.Release(DecodeBudgetBytes)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, _, _, err := g.GenerateThumbnailAndHashes(ctx, w, h)
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("decode returned %v while the budget was spent", err)
		default:
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("decode = %v, want %v", err, context.Canceled)
		}
	})
}
