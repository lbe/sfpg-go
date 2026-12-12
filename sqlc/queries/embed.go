package sqlcqueries

import (
	_ "embed"
	"strings"
)

//go:embed file_folder_index_rebuild.sql
var fileFolderIndexRebuildSQL string

func QueryFilesForFolderIndexRebuildSQL() string {
	return strings.TrimSpace(strings.Split(fileFolderIndexRebuildSQL, "-- statement-break")[0])
}

func InsertFileFolderIndexNewSQL() string {
	parts := strings.Split(fileFolderIndexRebuildSQL, "-- statement-break")
	return strings.TrimSpace(parts[1])
}

// folderIndexRebuildPart returns statement i of file_folder_index_rebuild.sql.
func folderIndexRebuildPart(i int) string {
	return strings.TrimSpace(strings.Split(fileFolderIndexRebuildSQL, "-- statement-break")[i])
}

// FolderIndexUpdateBoundsSQL returns the smallest and largest file id in
// file_folder_index and the largest in files.
func FolderIndexUpdateBoundsSQL() string { return folderIndexRebuildPart(2) }

// FoldersWithNewFilesSQL returns the folders with new files and their file
// counts.
func FoldersWithNewFilesSQL() string { return folderIndexRebuildPart(3) }

// CopyFileFolderIndexRangeSQL copies unchanged rows into file_folder_index_new.
func CopyFileFolderIndexRangeSQL() string { return folderIndexRebuildPart(4) }

// InsertFileFolderIndexNewFoldersSQL computes folders' rows into
// file_folder_index_new.
func InsertFileFolderIndexNewFoldersSQL() string { return folderIndexRebuildPart(5) }
