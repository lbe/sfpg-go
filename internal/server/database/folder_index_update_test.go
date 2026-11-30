package database

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lbe/sfpg-go/internal/tableswap"
)

// addFixtureFiles adds file 300 to folder 101, between files 100 and 50 by
// filename, and file 301 in a new folder 103.
func addFixtureFiles(t *testing.T, tw *testWriter) {
	t.Helper()
	tw.exec(t, `INSERT INTO folder_paths (id, path) VALUES (103, 'folder-c')`)
	tw.exec(t, `INSERT INTO folders (id, parent_id, path_id, name) VALUES (103, NULL, 103, 'folder-c')`)
	tw.exec(t, `INSERT INTO file_paths (id, path) VALUES (1300, 'f1b'), (1301, 'f3a')`)
	tw.exec(t, `INSERT INTO files (id, folder_id, path_id, filename, size_bytes, mtime, mime_type, created_at, updated_at)
		VALUES (300, 101, 1300, 'b.jpg', 1, 1, 'image/jpeg', 1, 1),
		       (301, 103, 1301, 'a.jpg', 1, 1, 'image/jpeg', 1, 1)`)
}

// wantAfterAdd is file_folder_index after addFixtureFiles, ordered by file id.
// Folder 102's rows are as the first rebuild wrote them.
func wantAfterAdd(folder102 []folderIndexDBRow) []folderIndexDBRow {
	f101 := func(fileID, index int64, prev, next int64) folderIndexDBRow {
		r := folderIndexDBRow{fileID: fileID, folderID: 101, imageIndex: index, imageCount: 4,
			firstID: validID(100), lastID: validID(1)}
		if prev != 0 {
			r.prevID = validID(prev)
		}
		if next != 0 {
			r.nextID = validID(next)
		}
		return r
	}
	want := []folderIndexDBRow{
		f101(1, 4, 50, 0),
		f101(50, 3, 300, 1),
		f101(100, 1, 0, 300),
		f101(300, 2, 100, 50),
		{fileID: 301, folderID: 103, imageIndex: 1, imageCount: 1, firstID: validID(301), lastID: validID(301)},
	}
	want = append(want, folder102...)
	slices.SortFunc(want, func(a, b folderIndexDBRow) int { return int(a.fileID - b.fileID) })
	return want
}

// rowsOfFolder returns the rows of folderID.
func rowsOfFolder(rows []folderIndexDBRow, folderID int64) []folderIndexDBRow {
	var out []folderIndexDBRow
	for _, r := range rows {
		if r.folderID == folderID {
			out = append(out, r)
		}
	}
	return out
}

// After new files, the rebuild recomputes only the folders that got them and
// copies the other folders' rows unchanged, at any batch size.
func TestRebuildFolderIndexUpdatesOnlyNewFilesFolders(t *testing.T) {
	one := rangeSizer{size: 1, least: 1, most: 1}
	for name, sizes := range map[string]updateSizes{
		"starting sizes": startUpdateSizes(),
		"one id or file": {copyIDs: one, recomputeFiles: one},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tw := newTestWriter(t)
				seedFolderIndexFixture(t, tw)
				ctx := context.Background()
				if err := tw.RebuildFolderIndex(ctx); err != nil {
					t.Fatalf("first RebuildFolderIndex: %v", err)
				}
				// A row the update must copy, not recompute.
				tw.exec(t, `UPDATE file_folder_index SET image_count = 99 WHERE folder_id = 102`)
				folder102 := rowsOfFolder(readFolderIndex(t, tw), 102)

				addFixtureFiles(t, tw)
				if err := tw.updateFolderIndex(ctx, sizes); err != nil {
					t.Fatalf("updateFolderIndex: %v", err)
				}
				if got, want := readFolderIndex(t, tw), wantAfterAdd(folder102); !slices.Equal(got, want) {
					t.Errorf("file_folder_index rows:\n got %+v\nwant %+v", got, want)
				}
				if n := tw.count(t, "SELECT COUNT(*) FROM sqlite_master WHERE name = 'file_folder_index_new'"); n != 0 {
					t.Errorf("file_folder_index_new tables = %d after the update, want 0", n)
				}
			})
		})
	}
}

// The updated table has the same rows as a full rebuild.
func TestRebuildFolderIndexUpdateMatchesFullRebuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tw := newTestWriter(t)
		seedFolderIndexFixture(t, tw)
		ctx := context.Background()
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("first RebuildFolderIndex: %v", err)
		}
		addFixtureFiles(t, tw)
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("updating RebuildFolderIndex: %v", err)
		}
		updated := readFolderIndex(t, tw)

		if err := tw.rebuildFolderIndex(ctx, rebuildChunkPairs); err != nil {
			t.Fatalf("full rebuild: %v", err)
		}
		if full := readFolderIndex(t, tw); !slices.Equal(updated, full) {
			t.Errorf("updated rows\n%+v\nwant the full rebuild's\n%+v", updated, full)
		}
	})
}

// With no new files, the rebuild leaves the table as it is.
func TestRebuildFolderIndexNoNewFilesKeepsTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tw := newTestWriter(t)
		seedFolderIndexFixture(t, tw)
		ctx := context.Background()
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("first RebuildFolderIndex: %v", err)
		}
		tw.exec(t, `UPDATE file_folder_index SET image_count = 99 WHERE file_id = 1`)
		before := readFolderIndex(t, tw)
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("second RebuildFolderIndex: %v", err)
		}
		if after := readFolderIndex(t, tw); !slices.Equal(after, before) {
			t.Errorf("rows = %+v, want them unchanged: %+v", after, before)
		}
	})
}

// A file with no folder is not a new file for the index.
func TestRebuildFolderIndexIgnoresNewOrphan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tw := newTestWriter(t)
		seedFolderIndexFixture(t, tw)
		ctx := context.Background()
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("first RebuildFolderIndex: %v", err)
		}
		tw.exec(t, `UPDATE file_folder_index SET image_count = 99 WHERE file_id = 1`)
		before := readFolderIndex(t, tw)
		tw.exec(t, `INSERT INTO file_paths (id, path) VALUES (1998, 'orphan2')`)
		tw.exec(t, `INSERT INTO files (id, folder_id, path_id, filename, size_bytes, mtime, mime_type, created_at, updated_at)
			VALUES (998, NULL, 1998, 'orphan2.jpg', 1, 1, 'image/jpeg', 1, 1)`)
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("second RebuildFolderIndex: %v", err)
		}
		if after := readFolderIndex(t, tw); !slices.Equal(after, before) {
			t.Errorf("rows = %+v, want them unchanged: %+v", after, before)
		}
	})
}

// The next range is scaled toward rangeTarget, at most halved or doubled,
// within the sizer's bounds.
func TestRangeSizerObserve(t *testing.T) {
	for name, tt := range map[string]struct {
		size, units int64
		took        time.Duration
		want        int64
	}{
		"on target":            {size: 1000, units: 1000, took: rangeTarget, want: 1000},
		"a little fast":        {size: 1000, units: 1000, took: rangeTarget * 4 / 5, want: 1250},
		"much too fast":        {size: 1000, units: 1000, took: rangeTarget / 10, want: 2000},
		"much too slow":        {size: 1000, units: 1000, took: rangeTarget * 10, want: 500},
		"no time":              {size: 1000, units: 1000, want: 2000},
		"a short last range":   {size: 1000, units: 10, took: rangeTarget, want: 500},
		"more units than size": {size: 1000, units: 1500, took: rangeTarget, want: 1500},
		"below the least":      {size: 500, units: 100, took: rangeTarget * 10, want: 300},
		"above the most":       {size: 2000, units: 2000, took: rangeTarget / 2, want: 3000},
	} {
		t.Run(name, func(t *testing.T) {
			s := rangeSizer{size: tt.size, least: 300, most: 3000}
			s.observe(tt.units, tt.took)
			if s.size != tt.want {
				t.Errorf("size = %d, want %d", s.size, tt.want)
			}
		})
	}
}

// The update sends its ranges through the batcher: each commits in a batch
// of its own and records how long it ran.
func TestRunFolderIndexRangeGoesThroughBatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tw := newTestWriter(t)
		seedFolderIndexFixture(t, tw)
		ctx := context.Background()
		if err := tw.RebuildFolderIndex(ctx); err != nil {
			t.Fatalf("RebuildFolderIndex: %v", err)
		}
		cpc, err := tw.rw.Get()
		if err != nil {
			t.Fatal(err)
		}
		err = tableswap.CloneEmpty(ctx, cpc.Conn, "file_folder_index")
		tw.rw.Put(cpc)
		if err != nil {
			t.Fatal(err)
		}
		tw.index.active.Store(true)
		defer tw.index.active.Store(false)
		gen := tw.index.bumpGeneration()

		if _, err := tw.runFolderIndexRange(ctx, folderIndexRange{After: 0, Through: 1 << 20, Folders: "[]", Generation: gen}); err != nil {
			t.Fatalf("runFolderIndexRange: %v", err)
		}
		want := tw.count(t, "SELECT COUNT(*) FROM file_folder_index")
		if got := tw.count(t, "SELECT COUNT(*) FROM file_folder_index_new"); got != want || got == 0 {
			t.Errorf("file_folder_index_new rows = %d, want the index's %d", got, want)
		}
		if tw.index.pending() != 0 {
			t.Errorf("writes in flight = %d, want 0", tw.index.pending())
		}
	})
}
