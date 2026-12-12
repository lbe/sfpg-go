-- name: QueryFilesForFolderIndexRebuild :many
-- STREAMING: consumed via QueryContext/*sql.Rows in chunks. Each chunk resumes after the last complete folder (folder_id > ?). Do not sqlc generate (:many would OOM).
SELECT id, folder_id
  FROM files
 WHERE folder_id IS NOT NULL
   AND folder_id > ?
 ORDER BY folder_id, filename, id
-- statement-break
-- name: InsertFileFolderIndexNew :exec
-- Prepared on the writebatcher transaction, not at pool Prepare (dest table is runtime CloneEmpty).
INSERT INTO file_folder_index_new
  (file_id, folder_id, image_index, image_count, prev_id, next_id, first_id, last_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
-- statement-break
-- name: FolderIndexUpdateBounds :one
-- The smallest and largest file id in file_folder_index (NULL when it is empty), and the largest in files.
SELECT (SELECT min(file_id) FROM file_folder_index)
     , (SELECT max(file_id) FROM file_folder_index)
     , (SELECT max(id) FROM files)
-- statement-break
-- name: FoldersWithNewFiles :many
-- Folders with a file whose id is in (?1, ?2], and how many files with id up to ?2 each holds.
SELECT f.folder_id, COUNT(*)
  FROM files f
 WHERE f.folder_id IN (SELECT n.folder_id
                         FROM files n
                        WHERE n.id > ?1
                          AND n.id <= ?2
                          AND n.folder_id IS NOT NULL)
   AND f.id <= ?2
 GROUP BY f.folder_id
 ORDER BY f.folder_id
-- statement-break
-- name: CopyFileFolderIndexRange :exec
-- Copies the rows with file_id in (?1, ?2] whose folder is not in the JSON array ?3.
INSERT INTO file_folder_index_new
  (file_id, folder_id, image_index, image_count, prev_id, next_id, first_id, last_id)
SELECT file_id, folder_id, image_index, image_count, prev_id, next_id, first_id, last_id
  FROM file_folder_index
 WHERE file_id > ?1
   AND file_id <= ?2
   AND folder_id NOT IN (SELECT value FROM json_each(?3))
-- statement-break
-- name: InsertFileFolderIndexNewFolders :exec
-- Computes the rows of the folders in the JSON array ?1 from their files with id up to ?2.
INSERT INTO file_folder_index_new
  (file_id, folder_id, image_index, image_count, prev_id, next_id, first_id, last_id)
SELECT f.id
     , f.folder_id
     , ROW_NUMBER() OVER w
     , COUNT(*) OVER (PARTITION BY f.folder_id)
     , LAG(f.id) OVER w
     , LEAD(f.id) OVER w
     , FIRST_VALUE(f.id) OVER w
     , LAST_VALUE(f.id) OVER (PARTITION BY f.folder_id ORDER BY f.filename, f.id
                              ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
  FROM files f
 WHERE f.folder_id IN (SELECT value FROM json_each(?1))
   AND f.id <= ?2
WINDOW w AS (PARTITION BY f.folder_id ORDER BY f.filename, f.id)
