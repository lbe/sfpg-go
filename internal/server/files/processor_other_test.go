//go:build !windows

package files

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lbe/sfpg-go/internal/metadata"
	"github.com/lbe/sfpg-go/internal/thumbnail"
)

// TestProcessFileContentsRejectsNonImageFromHeader verifies that a non-image
// is rejected from its first bytes, without reading the rest of the file. The
// file is a FIFO whose writer stays open, so reading to the end never returns.
func TestProcessFileContentsRejectsNonImageFromHeader(t *testing.T) {
	extractor, err := metadata.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = extractor.Close() })
	generators := thumbnail.NewPool()
	t.Cleanup(generators.Close)

	td := t.TempDir()
	fifo := filepath.Join(td, "archive.jpg")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	release := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			t.Errorf("open fifo for writing: %v", err)
			return
		}
		defer w.Close()
		if _, err := w.Write(bytes.Repeat([]byte("not an image\n"), 100)); err != nil {
			t.Errorf("write fifo: %v", err)
			return
		}
		<-release
	}()
	file := &File{ImagesDir: td, Path: "archive.jpg"}
	result := make(chan error, 1)
	processed := make(chan struct{})
	go func() {
		defer close(processed)
		result <- processFileContents(context.Background(), file, extractor, generators)
	}()
	// Closing the writer ends a read that is still waiting for the end of the file.
	t.Cleanup(func() {
		close(release)
		<-writerDone
		<-processed
	})
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "non-image") {
			t.Errorf("processFileContents = %v, want a non-image error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("processFileContents read past the header of a non-image")
	}
}
