package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lbe/sfpg-go/internal/gallerydb"
	"github.com/lbe/sfpg-go/internal/tableswap"
	"github.com/lbe/sfpg-go/internal/writebatcher"
	sqlcqueries "github.com/lbe/sfpg-go/sqlc/queries"
)

// ErrFolderIndexRebuild wraps every rebuild failure except cancellation.
// The startup goroutine uses it to choose between shutting down and serving.
var ErrFolderIndexRebuild = errors.New("file_folder_index rebuild failed")

const (
	// rebuildChunkPairs is the least number of (file_id, folder_id) pairs the
	// rebuild reads at a time. A chunk ends at the next folder boundary.
	rebuildChunkPairs = 1 << 18
	// stallLimit is how long the rebuild waits for the batcher to make
	// progress before it gives up. Time in writer maintenance, such as a WAL
	// checkpoint, is not counted.
	stallLimit = 30 * time.Second
	// pollInterval is how often the rebuild checks the batcher's progress.
	pollInterval = 100 * time.Millisecond
)

// folderIndexRow is one row of file_folder_index. Generation ties it to one
// rebuild in this process, so a row queued on disk by an earlier process is
// skipped instead of colliding with today's rows.
type folderIndexRow struct {
	FileID     int64
	FolderID   int64
	ImageIndex int64
	ImageCount int64
	PrevID     sql.NullInt64
	NextID     sql.NullInt64
	FirstID    int64
	LastID     int64
	Generation int64
}

// folderIndexRange is one transaction of an update. It copies the index's
// rows with file ids in (After, Through] whose folder is not in Folders or,
// with Recompute, computes the rows of the folders in Folders from their
// files with id up to Through. Folders is a JSON array of folder ids.
type folderIndexRange struct {
	Recompute      bool
	After, Through int64
	Folders        string
	Generation     int64
}

// folderIndex is the rebuild state the flush shares.
type folderIndex struct {
	active   atomic.Bool // rows may be written to file_folder_index_new
	scanHeld atomic.Bool // the rebuild's read cursor is open; no WAL truncation

	// mu guards generation and inflight, which change together: a commit of
	// an earlier generation's rows must not count against the current one.
	// It also guards rangeTook and idle.
	mu         sync.Mutex
	generation int64         // the current rebuild
	inflight   int64         // writes of the current rebuild submitted and not yet committed
	rangeTook  time.Duration // how long the current rebuild's last range ran
	idle       chan struct{} // signaled when inflight falls to zero; made on first use
}

// bumpGeneration starts a new generation and returns it, with no rows in
// flight: rows of an earlier generation are skipped, not counted. It uses the
// clock, not a counter from 0, so it cannot match rows queued by an earlier
// process.
func (x *folderIndex) bumpGeneration() int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	next := time.Now().UnixNano()
	if next == 0 || next == x.generation {
		next = x.generation + 1
	}
	x.generation, x.inflight = next, 0
	return next
}

func (x *folderIndex) currentGeneration() int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.generation
}

// pending returns the current rebuild's rows in flight.
func (x *folderIndex) pending() int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.inflight
}

// addInflight adds delta to the writes in flight if generation is current.
// The count does not go below zero; when it falls to zero, idle is signaled.
func (x *folderIndex) addInflight(generation, delta int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if generation != x.generation {
		return
	}
	x.inflight = max(x.inflight+delta, 0)
	if delta < 0 && x.inflight == 0 {
		select {
		case x.idleLocked() <- struct{}{}:
		default:
		}
	}
}

// idleSignal returns the channel signaled when the writes in flight fall to
// zero. A signal can be stale, so a receiver checks pending.
func (x *folderIndex) idleSignal() <-chan struct{} {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.idleLocked()
}

func (x *folderIndex) idleLocked() chan struct{} {
	if x.idle == nil {
		x.idle = make(chan struct{}, 1)
	}
	return x.idle
}

// ranRange records how long a range of generation ran.
func (x *folderIndex) ranRange(generation int64, took time.Duration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if generation == x.generation {
		x.rangeTook = took
	}
}

// lastRangeTook returns how long the current rebuild's last range ran.
func (x *folderIndex) lastRangeTook() time.Duration {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.rangeTook
}

// isIndexWrite reports whether bw is a folder-index row or range.
func (bw batchedWrite) isIndexWrite() bool {
	return bw.FolderIndex != nil || bw.FolderIndexRange != nil
}

// generation returns the rebuild generation of a folder-index write.
func (bw batchedWrite) generation() int64 {
	if bw.FolderIndexRange != nil {
		return bw.FolderIndexRange.Generation
	}
	return bw.FolderIndex.Generation
}

// indexOnlyAndInactive reports whether batch holds only folder-index writes
// while no rebuild runs.
func (x *folderIndex) indexOnlyAndInactive(batch []batchedWrite) bool {
	if x.active.Load() {
		return false
	}
	for _, bw := range batch {
		if !bw.isIndexWrite() {
			return false
		}
	}
	return true
}

// dropBatch is the batcher's DropWithoutFlush: a batch of only folder-index
// writes while no rebuild runs is dropped before a transaction starts.
func (x *folderIndex) dropBatch(batch []batchedWrite) bool {
	if !x.indexOnlyAndInactive(batch) {
		return false
	}
	slog.Info("writebatcher: dropping folder-index batch before BeginTx",
		"count", len(batch), "reason", "rebuild inactive")
	return true
}

// toWrite returns the batch's folder-index rows to insert and ranges to run:
// none unless a rebuild is active and its table exists, and only those of its
// generation.
func (x *folderIndex) toWrite(ctx context.Context, batch []batchedWrite, q *gallerydb.CustomQueries) ([]gallerydb.InsertFileFolderIndexNewParams, []folderIndexRange, error) {
	var count int
	for _, bw := range batch {
		if bw.isIndexWrite() {
			count++
		}
	}
	if count == 0 || x.indexOnlyAndInactive(batch) {
		return nil, nil, nil
	}
	active := x.active.Load()
	destExists := false
	if active {
		var err error
		if destExists, err = q.FileFolderIndexNewExists(ctx); err != nil {
			return nil, nil, fmt.Errorf("check file_folder_index_new existence: %w", err)
		}
	}
	if !active || !destExists {
		reason := "rebuild inactive"
		if active {
			reason = "dest table missing"
		}
		slog.Error("skipping folder index writes: "+reason,
			"count", count, "rebuild_active", active, "dest_exists", destExists)
		return nil, nil, nil
	}
	generation := x.currentGeneration()
	var rows []gallerydb.InsertFileFolderIndexNewParams
	var ranges []folderIndexRange
	for _, bw := range batch {
		if !bw.isIndexWrite() {
			continue
		}
		if g := bw.generation(); g != generation {
			slog.Error("skipping stale folder index write",
				"write_generation", g, "current_generation", generation)
			continue
		}
		if bw.FolderIndexRange != nil {
			ranges = append(ranges, *bw.FolderIndexRange)
			continue
		}
		r := bw.FolderIndex
		rows = append(rows, gallerydb.InsertFileFolderIndexNewParams{
			FileID:     r.FileID,
			FolderID:   r.FolderID,
			ImageIndex: r.ImageIndex,
			ImageCount: r.ImageCount,
			PrevID:     r.PrevID,
			NextID:     r.NextID,
			FirstID:    r.FirstID,
			LastID:     r.LastID,
		})
	}
	return rows, ranges, nil
}

// committed counts the batch's folder-index writes of the current generation
// as done.
func (x *folderIndex) committed(batch []batchedWrite) {
	for _, bw := range batch {
		if bw.isIndexWrite() {
			x.addInflight(bw.generation(), -1)
		}
	}
}

// writeRange runs r in the batch's transaction and records how long it took.
func (x *folderIndex) writeRange(ctx context.Context, q *gallerydb.CustomQueries, r folderIndexRange) error {
	started := time.Now()
	var err error
	if r.Recompute {
		err = q.InsertFileFolderIndexNewFolders(ctx, r.Folders, r.Through)
	} else {
		err = q.CopyFileFolderIndexNewRange(ctx, r.After, r.Through, r.Folders)
	}
	if err != nil {
		return fmt.Errorf("folder index range (%d, %d], recompute %v: %w", r.After, r.Through, r.Recompute, err)
	}
	x.ranRange(r.Generation, time.Since(started))
	return nil
}

// RebuildFolderIndex brings file_folder_index up to date with the files table
// in a new table and swaps it in. An empty index is rebuilt in full, through
// the batcher. Otherwise only the folders with files newer than the index are
// recomputed, and the other rows are copied; with no newer files the table is
// left as it is. Files are never deleted or moved to another folder, so a
// folder without a new file has not changed.
func (w *Writer) RebuildFolderIndex(ctx context.Context) error {
	return w.updateFolderIndex(ctx, startUpdateSizes())
}

// rangeTarget is how long an update range should run. A range holds the
// batcher's transaction, so other writes wait for it.
const rangeTarget = 400 * time.Millisecond

// rangeSizer sizes an update's ranges, in file ids for a copy and in files
// for a recompute, so each runs for about rangeTarget. After each range the
// size is scaled by rangeTarget over the time it took, at most halved or
// doubled, and kept within [least, most].
type rangeSizer struct {
	size, least, most int64
}

// observe sizes the next range from a range of units that ran for took.
func (s *rangeSizer) observe(units int64, took time.Duration) {
	next := 2 * s.size
	if took > 0 {
		next = int64(float64(units) * float64(rangeTarget) / float64(took))
	}
	next = min(max(next, s.size/2), 2*s.size)
	s.size = min(max(next, s.least), s.most)
}

// updateSizes are an update's range sizers.
type updateSizes struct {
	copyIDs, recomputeFiles rangeSizer
}

// startUpdateSizes returns the first range sizes: about rangeTarget on a
// fast machine, where a copy takes about 6 µs per row and a recompute about
// 25 µs per file.
func startUpdateSizes() updateSizes {
	return updateSizes{
		copyIDs:        rangeSizer{size: 1 << 16, least: 1 << 12, most: 1 << 20},
		recomputeFiles: rangeSizer{size: 1 << 14, least: 1 << 10, most: 1 << 18},
	}
}

// folderFiles is a folder with new files and how many files it holds.
type folderFiles struct {
	folderID, files int64
}

// updateFolderIndex updates the index, starting with sizes. A canceled update
// returns the bare context error, as rebuildFolderIndex does.
func (w *Writer) updateFolderIndex(ctx context.Context, sizes updateSizes) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	started := time.Now()
	lowest, highest, top, err := w.folderIndexBounds(ctx)
	if err != nil {
		return err
	}
	if !highest.Valid {
		return w.rebuildFolderIndex(ctx, rebuildChunkPairs)
	}
	folders, err := w.foldersWithNewFiles(ctx, highest.Int64, top)
	if err != nil {
		return err
	}
	if len(folders) == 0 {
		slog.Info("file_folder_index is up to date", "indexed_through", highest.Int64, "elapsed", time.Since(started))
		return nil
	}
	slog.Info("file_folder_index update starting", "folders", len(folders),
		"indexed_through", highest.Int64, "files_through", top, "elapsed", time.Since(started))
	err = w.buildUpdatedFolderIndex(ctx, lowest.Int64, highest.Int64, top, folders, sizes)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// folderIndexBounds returns the smallest and largest file id in the index,
// not valid when it is empty, and the largest file id.
func (w *Writer) folderIndexBounds(ctx context.Context) (lowest, highest sql.NullInt64, top int64, err error) {
	cpc, err := w.ro.Get()
	if err != nil {
		return lowest, highest, 0, fmt.Errorf("%w: get RO connection: %w", ErrFolderIndexRebuild, err)
	}
	defer w.ro.Put(cpc)
	var maxFile sql.NullInt64
	if err = cpc.Conn.QueryRowContext(ctx, sqlcqueries.FolderIndexUpdateBoundsSQL()).Scan(&lowest, &highest, &maxFile); err != nil {
		return lowest, highest, 0, fmt.Errorf("%w: read folder-index bounds: %w", ErrFolderIndexRebuild, err)
	}
	return lowest, highest, maxFile.Int64, nil
}

// foldersWithNewFiles returns, in folder order, the folders holding a file
// with an id in (indexed, top] and their file counts up to top.
func (w *Writer) foldersWithNewFiles(ctx context.Context, indexed, top int64) ([]folderFiles, error) {
	cpc, err := w.ro.Get()
	if err != nil {
		return nil, fmt.Errorf("%w: get RO connection: %w", ErrFolderIndexRebuild, err)
	}
	defer w.ro.Put(cpc)
	rows, err := cpc.Conn.QueryContext(ctx, sqlcqueries.FoldersWithNewFilesSQL(), indexed, top)
	if err != nil {
		return nil, fmt.Errorf("%w: select folders with new files: %w", ErrFolderIndexRebuild, err)
	}
	defer rows.Close()
	var folders []folderFiles
	for rows.Next() {
		var f folderFiles
		if err := rows.Scan(&f.folderID, &f.files); err != nil {
			return nil, fmt.Errorf("%w: scan folder with new files: %w", ErrFolderIndexRebuild, err)
		}
		folders = append(folders, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate folders with new files: %w", ErrFolderIndexRebuild, err)
	}
	return folders, nil
}

// buildUpdatedFolderIndex fills a new table with the index's rows of the
// folders not in folders, file ids lowest through highest, and the rows of
// folders computed from their files up to top, a folder never split. Each
// range is one batcher transaction, sized by sizes so it runs for about
// rangeTarget. It then creates the indexes and swaps the tables.
func (w *Writer) buildUpdatedFolderIndex(ctx context.Context, lowest, highest, top int64, folders []folderFiles, sizes updateSizes) error {
	started := time.Now()
	cpc, err := w.rw.Get()
	if err != nil {
		return fmt.Errorf("%w: get RW connection: %w", ErrFolderIndexRebuild, err)
	}
	err = tableswap.CloneEmpty(ctx, cpc.Conn, "file_folder_index")
	w.rw.Put(cpc)
	if err != nil {
		return fmt.Errorf("%w: clone empty file_folder_index: %w", ErrFolderIndexRebuild, err)
	}
	w.index.active.Store(true)
	generation := w.index.bumpGeneration()
	defer w.index.active.Store(false)

	var stats rangeStats
	changed := folderIDsJSON(folders)
	for after := lowest - 1; after < highest; {
		through := min(after+sizes.copyIDs.size, highest)
		var took time.Duration
		if took, err = w.runFolderIndexRange(ctx, folderIndexRange{After: after, Through: through, Folders: changed, Generation: generation}); err != nil {
			return fmt.Errorf("%w: copy file_folder_index rows %d to %d: %w", ErrFolderIndexRebuild, after+1, through, err)
		}
		stats.add(took)
		sizes.copyIDs.observe(through-after, took)
		after = through
	}
	copies, copied := stats, time.Since(started)
	stats = rangeStats{}
	var files int64
	for start := 0; start < len(folders); {
		end, groupFiles := start, int64(0)
		for end < len(folders) && (end == start || groupFiles < sizes.recomputeFiles.size) {
			groupFiles += folders[end].files
			end++
		}
		var took time.Duration
		if took, err = w.runFolderIndexRange(ctx, folderIndexRange{Recompute: true, Through: top, Folders: folderIDsJSON(folders[start:end]), Generation: generation}); err != nil {
			return fmt.Errorf("%w: compute file_folder_index rows of %d folders: %w", ErrFolderIndexRebuild, end-start, err)
		}
		stats.add(took)
		sizes.recomputeFiles.observe(groupFiles, took)
		files += groupFiles
		start = end
	}
	slog.Info("file_folder_index update populated", "folders", len(folders), "files", files,
		"indexed_through", highest, "files_through", top,
		"copy_ranges", copies.ranges, "copy_slowest", copies.slowest, "copy_ids_last", sizes.copyIDs.size,
		"recompute_ranges", stats.ranges, "recompute_slowest", stats.slowest, "recompute_files_last", sizes.recomputeFiles.size,
		"copy_elapsed", copied, "elapsed", time.Since(started))

	if cpc, err = w.rw.Get(); err != nil {
		return fmt.Errorf("%w: get RW connection for swap: %w", ErrFolderIndexRebuild, err)
	}
	if err = tableswap.CreateIndexes(ctx, cpc.Conn, "file_folder_index"); err != nil {
		w.rw.Put(cpc)
		return fmt.Errorf("%w: create file_folder_index indexes on dest: %w", ErrFolderIndexRebuild, err)
	}
	if err = tableswap.Swap(ctx, cpc, w.rw.Put, "file_folder_index"); err != nil {
		return fmt.Errorf("%w: swap file_folder_index: %w", ErrFolderIndexRebuild, err)
	}
	slog.Info("file_folder_index update completed", "elapsed", time.Since(started))
	return nil
}

// rangeStats counts an update's ranges and the slowest.
type rangeStats struct {
	ranges  int
	slowest time.Duration
}

func (s *rangeStats) add(took time.Duration) {
	s.ranges++
	s.slowest = max(s.slowest, took)
}

// runFolderIndexRange submits r to the batcher, waits until it is committed
// and returns how long it ran.
func (w *Writer) runFolderIndexRange(ctx context.Context, r folderIndexRange) (time.Duration, error) {
	if err := w.submitIndexWrite(ctx, batchedWrite{FolderIndexRange: &r}); err != nil {
		return 0, err
	}
	if err := w.waitFolderIndexCommitted(ctx); err != nil {
		return 0, err
	}
	return w.index.lastRangeTook(), nil
}

// folderIDsJSON returns the folders' ids as a JSON array, for json_each.
func folderIDsJSON(folders []folderFiles) string {
	b := make([]byte, 0, 2+len(folders)*8)
	b = append(b, '[')
	for i, f := range folders {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendInt(b, f.folderID, 10)
	}
	return string(append(b, ']'))
}

// rebuildFolderIndex rebuilds the index, reading the files in chunks of at
// least chunkPairs pairs. A canceled rebuild returns the bare context error,
// not ErrFolderIndexRebuild: shutdown cancels it, and that is not a failure.
func (w *Writer) rebuildFolderIndex(ctx context.Context, chunkPairs int) error {
	err := w.buildFolderIndex(ctx, chunkPairs)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// buildFolderIndex reads the files in chunks of at least chunkPairs pairs
// on the RO pool, each chunk ending at a folder boundary, so no folder is
// split. The read cursor is closed and its connection returned before the
// chunk's rows are submitted. After the last chunk it waits for the batcher
// to commit every row, then creates the indexes and swaps the tables. The RW
// connection is held only to clone and to swap, so the batcher can write.
func (w *Writer) buildFolderIndex(ctx context.Context, chunkPairs int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rw := w.rw
	cpc, err := rw.Get()
	if err != nil {
		return fmt.Errorf("%w: get RW connection: %w", ErrFolderIndexRebuild, err)
	}
	if err = tableswap.CloneEmpty(ctx, cpc.Conn, "file_folder_index"); err != nil {
		rw.Put(cpc)
		return fmt.Errorf("%w: clone empty file_folder_index: %w", ErrFolderIndexRebuild, err)
	}
	w.index.active.Store(true)
	generation := w.index.bumpGeneration()
	defer w.index.active.Store(false)
	rw.Put(cpc)

	started := time.Now()
	slog.Debug("file_folder_index_new population starting")
	if err = w.populateFolderIndex(ctx, chunkPairs, generation); err != nil {
		slog.Debug("file_folder_index_new population failed", "err", err, "elapsed", time.Since(started))
		return err
	}
	slog.Debug("file_folder_index_new population completed successfully", "elapsed", time.Since(started))

	if cpc, err = rw.Get(); err != nil {
		return fmt.Errorf("%w: get RW connection for swap: %w", ErrFolderIndexRebuild, err)
	}
	if err = tableswap.CreateIndexes(ctx, cpc.Conn, "file_folder_index"); err != nil {
		rw.Put(cpc)
		return fmt.Errorf("%w: create file_folder_index indexes on dest: %w", ErrFolderIndexRebuild, err)
	}
	if err := tableswap.Swap(ctx, cpc, rw.Put, "file_folder_index"); err != nil {
		return fmt.Errorf("%w: swap file_folder_index: %w", ErrFolderIndexRebuild, err)
	}
	return nil
}

// populateFolderIndex submits every row for generation and waits until the
// batcher has committed them.
func (w *Writer) populateFolderIndex(ctx context.Context, chunkPairs int, generation int64) error {
	pairs := make([][2]int64, 0, chunkPairs)
	for after := int64(math.MinInt64); ; {
		var more bool
		var err error
		if pairs, more, err = w.scanFolderIndexChunk(ctx, after, chunkPairs, pairs[:0]); err != nil {
			return err
		}
		if err := w.submitFolders(ctx, pairs, generation); err != nil {
			return err
		}
		if !more {
			break
		}
		after = pairs[len(pairs)-1][1]
	}
	if err := w.waitFolderIndexCommitted(ctx); err != nil {
		return fmt.Errorf("%w: wait for folder-index flush: %w", ErrFolderIndexRebuild, err)
	}
	return nil
}

// scanFolderIndexChunk appends to pairs the (file_id, folder_id) pairs with
// folder_id > after, stopping at the first row of a new folder once pairs
// holds chunkPairs, and reports whether rows remain. The cursor is closed and
// the connection returned before it returns.
func (w *Writer) scanFolderIndexChunk(ctx context.Context, after int64, chunkPairs int, pairs [][2]int64) ([][2]int64, bool, error) {
	ro := w.ro
	cpc, err := ro.Get()
	if err != nil {
		return nil, false, fmt.Errorf("%w: get RO connection: %w", ErrFolderIndexRebuild, err)
	}
	defer ro.Put(cpc)
	rows, err := cpc.Queries.QueryFilesForFolderIndexRebuild(ctx, after)
	if err != nil {
		return nil, false, fmt.Errorf("%w: select files for folder-index rebuild: %w", ErrFolderIndexRebuild, err)
	}
	// An open read cursor makes a TRUNCATE checkpoint wait, so maintenance
	// skips it while the cursor is open.
	w.index.scanHeld.Store(true)
	defer w.index.scanHeld.Store(false)
	defer rows.Close()

	for rows.Next() {
		var fileID, folderID int64
		if err := rows.Scan(&fileID, &folderID); err != nil {
			return nil, false, fmt.Errorf("%w: scan file row for folder-index rebuild: %w", ErrFolderIndexRebuild, err)
		}
		if len(pairs) >= chunkPairs && folderID != pairs[len(pairs)-1][1] {
			return pairs, true, nil
		}
		pairs = append(pairs, [2]int64{fileID, folderID})
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("%w: iterate files for folder-index rebuild: %w", ErrFolderIndexRebuild, err)
	}
	return pairs, false, nil
}

// submitFolders submits the rows for pairs, which hold whole folders in
// folder order.
func (w *Writer) submitFolders(ctx context.Context, pairs [][2]int64, generation int64) error {
	for start := 0; start < len(pairs); {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := start + 1
		for end < len(pairs) && pairs[end][1] == pairs[start][1] {
			end++
		}
		if err := w.submitFolder(ctx, pairs[start:end], generation); err != nil {
			return fmt.Errorf("%w: %w", ErrFolderIndexRebuild, err)
		}
		start = end
	}
	return nil
}

// submitFolder submits one row per file of a folder, with its navigation
// columns.
func (w *Writer) submitFolder(ctx context.Context, folder [][2]int64, generation int64) error {
	n := len(folder)
	for i, pair := range folder {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := folderIndexRow{
			FileID:     pair[0],
			FolderID:   pair[1],
			ImageIndex: int64(i + 1),
			ImageCount: int64(n),
			FirstID:    folder[0][0],
			LastID:     folder[n-1][0],
			Generation: generation,
		}
		if i > 0 {
			row.PrevID = sql.NullInt64{Int64: folder[i-1][0], Valid: true}
		}
		if i < n-1 {
			row.NextID = sql.NullInt64{Int64: folder[i+1][0], Valid: true}
		}
		if err := w.submitIndexWrite(ctx, batchedWrite{FolderIndex: &row}); err != nil {
			return err
		}
	}
	return nil
}

// submitIndexWrite submits a folder-index write. While the batcher is full it retries on
// each poll, and gives up when the batcher's pending count has not fallen for
// stallLimit outside writer maintenance.
func (w *Writer) submitIndexWrite(ctx context.Context, bw batchedWrite) error {
	full := func(err error) bool {
		return errors.Is(err, writebatcher.ErrFull) || errors.Is(err, writebatcher.ErrQuotaExceeded)
	}
	err := w.submitCounted(bw)
	if !full(err) {
		return err
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	prev := w.PendingCount()
	lastProgress := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if err = w.submitCounted(bw); !full(err) {
			return err
		}
		cur := w.PendingCount()
		if cur < prev || w.maintaining.Load() {
			lastProgress = time.Now()
		} else if time.Since(lastProgress) >= stallLimit {
			return err
		}
		prev = cur
	}
}

// submitCounted submits a folder-index write and counts it as in flight if it
// was accepted.
func (w *Writer) submitCounted(bw batchedWrite) error {
	w.index.addInflight(bw.generation(), 1)
	if err := w.submit(bw); err != nil {
		w.index.addInflight(bw.generation(), -1)
		return err
	}
	return nil
}

// waitFolderIndexCommitted waits until every submitted write is committed. It
// wakes when the count falls to zero and on each poll, and gives up when the
// count has not changed for stallLimit outside writer maintenance.
func (w *Writer) waitFolderIndexCommitted(ctx context.Context) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	last := w.index.pending()
	lastChange := time.Now()
	idle := w.index.idleSignal()
	for last != 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		case <-ticker.C:
		}
		if cur := w.index.pending(); cur != last || w.maintaining.Load() {
			last, lastChange = cur, time.Now()
		} else if time.Since(lastChange) >= stallLimit {
			return fmt.Errorf("folder-index inflight stuck at %d for %s", cur, stallLimit)
		}
	}
	return nil
}
