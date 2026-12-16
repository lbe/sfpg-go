package parallelwalkdir

import (
	"encoding/binary"
	"hash/fnv"
	"testing"
)

// Representative discovery basename and reported path lengths for bench input.
var (
	benchHashBasename  = []byte("DSC_2847.JPG")
	benchHashPath      = []byte("/gallery/2024/vacation/album/DSC_2847.JPG")
	hashBenchBlackhole PathHash
)

func hashPathBytesStdlibPreRefactor(path []byte) PathHash {
	h := fnv.New128a()
	_, _ = h.Write(path)
	sum := h.Sum(nil)
	return PathHash{
		Hi: binary.BigEndian.Uint64(sum[0:8]),
		Lo: binary.BigEndian.Uint64(sum[8:16]),
	}
}

// TestHashPathBytes_matchesStdlib verifies that HashPathBytes equals FNV-1a
// 128 from hash/fnv, for empty input, a single byte, and real paths.
func TestHashPathBytes_matchesStdlib(t *testing.T) {
	t.Parallel()
	for _, path := range [][]byte{nil, {}, []byte("a"), benchHashBasename, benchHashPath, []byte("/photos/2024/a"), []byte("/photos/2024/b")} {
		if got, want := HashPathBytes(path), hashPathBytesStdlibPreRefactor(path); got != want {
			t.Errorf("HashPathBytes(%q) = %+v, want %+v", path, got, want)
		}
	}
}

// Single-input ns/op only; see fnv128_allocs_test.go for catalog-walk allocs/op vs stdlib.
//
//	go test ./internal/parallelwalkdir -bench=BenchmarkHashPathBytes_single -benchmem -run=^$ -count=5

func BenchmarkHashPathBytes_single_inline(b *testing.B) {
	benchmarkHashPathBytes(b, benchHashBasename, HashPathBytes)
}

func BenchmarkHashPathBytes_single_stdlib(b *testing.B) {
	benchmarkHashPathBytes(b, benchHashBasename, hashPathBytesStdlibPreRefactor)
}

func BenchmarkHashPathBytes_single_inline_longPath(b *testing.B) {
	benchmarkHashPathBytes(b, benchHashPath, HashPathBytes)
}

func BenchmarkHashPathBytes_single_stdlib_longPath(b *testing.B) {
	benchmarkHashPathBytes(b, benchHashPath, hashPathBytesStdlibPreRefactor)
}

func benchmarkHashPathBytes(b *testing.B, path []byte, hash func([]byte) PathHash) {
	b.ReportMetric(float64(len(path)), "bytes/input")
	var sink PathHash
	for b.Loop() {
		sink = hash(path)
	}
	b.SetBytes(int64(len(path)))
	_ = sink
}
