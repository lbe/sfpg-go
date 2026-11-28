//go:build !race

package parallelwalkdir

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestParallelWalk_ReportedPathAllocs checks that a no-match basename include does not
// increase per-walk allocations versus an empty directory (baseline walk overhead only).
// Skipped in race builds: -race instrumentation makes AllocsPerRun comparisons flaky.
func TestParallelWalk_ReportedPathAllocs(t *testing.T) {
	noMatch := regexp.MustCompile(`(?i)nomatch$`)
	emptyDir := t.TempDir()
	tree := t.TempDir()
	for i := range 8 {
		if err := os.WriteFile(filepath.Join(tree, fmt.Sprintf("f%d.dat", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	drainWalk := func(root string) {
		walker := newTestWalker(1, WithBasenameInclude(noMatch))
		results, errs := walker.ParallelWalk(root)
		for range results {
		}
		for range errs {
		}
	}

	for range 10 {
		drainWalk(emptyDir)
		drainWalk(tree)
	}

	emptyAllocs := testing.AllocsPerRun(5, func() { drainWalk(emptyDir) })
	filteredAllocs := testing.AllocsPerRun(5, func() { drainWalk(tree) })

	if filteredAllocs > emptyAllocs {
		t.Fatalf("filtered allocs/op %v > empty dir %v", filteredAllocs, emptyAllocs)
	}
}

// TestParallelWalk_ReturnedPathsAreReused checks that a caller returning each
// ReportedFile.Path to PathPool keeps walk allocations flat as the number of
// reported files grows. Both trees hold the same files, so directory reads cost
// the same; only the number of matching names differs. Both match more files
// than the results channel holds, so the same number of paths is in flight.
func TestParallelWalk_ReturnedPathsAreReused(t *testing.T) {
	jpg := regexp.MustCompile(`(?i)jpg$`)
	makeTree := func(matching int) string {
		root := t.TempDir()
		for i := range 1024 {
			ext := "dat"
			if i < matching {
				ext = "jpg"
			}
			name := filepath.Join(root, fmt.Sprintf("f%04d.%s", i, ext))
			if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	few, many := makeTree(128), makeTree(1024)

	drainWalk := func(root string) {
		walker := newTestWalker(1, WithBasenameInclude(jpg))
		results, errs := walker.ParallelWalk(root)
		for rf := range results {
			PathPool.Put(rf.Path)
		}
		for range errs {
		}
	}

	for range 10 {
		drainWalk(few)
		drainWalk(many)
	}

	fewAllocs := testing.AllocsPerRun(5, func() { drainWalk(few) })
	manyAllocs := testing.AllocsPerRun(5, func() { drainWalk(many) })

	if manyAllocs > fewAllocs {
		t.Fatalf("1024 reported files: %v allocs/op > 128 reported files: %v", manyAllocs, fewAllocs)
	}
}
