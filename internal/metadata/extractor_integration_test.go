//go:build integration

package metadata

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	nativeexif "github.com/ncruces/go-exiftool"
)

// fixture is a licensed sample with EXIF, IPTC-IIM and XMP whose caption,
// creator and copyright differ between the blocks. testdata has ExifTool's
// own listing of it.
const fixture = "../../testdata/Metadata_test_file_-_includes_data_in_IIM,_XMP,_and_Exif.jpg"

// forEachBackend runs f as a subtest with the WASM backend and with the native
// backend. The WASM subtest is skipped in a build with onlyExternalExifTool.
// Unless detectNative finds an exiftool of minNativeVersion or later on PATH,
// the native subtest is skipped, or fails in a build with onlyExternalExifTool,
// which would otherwise test no backend.
func forEachBackend(t *testing.T, f func(t *testing.T, b backendChoice)) {
	t.Helper()
	t.Run("wasm", func(t *testing.T) {
		if !embedsWASM {
			t.Skip("built with onlyExternalExifTool")
		}
		f(t, backendChoice{})
	})
	t.Run("native", func(t *testing.T) {
		path, version, ok := detectNative()
		if !ok {
			if !embedsWASM {
				t.Fatalf("no exiftool %.2f or later on PATH", minNativeVersion)
			}
			t.Skipf("no exiftool %.2f or later on PATH", minNativeVersion)
		}
		nativeexif.Exec = path
		f(t, backendChoice{native: true, path: path, version: version})
	})
}

// newJPEG writes a small JPEG into a temporary directory and returns its path.
func newJPEG(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "photo.jpg")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = jpeg.Encode(f, image.NewGray(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeTags sets tags on the file at path with ExifTool of backend b, for
// example "-EXIF:Make=Canon".
func writeTags(t *testing.T, b backendChoice, path string, tags ...string) {
	t.Helper()
	s, err := newServer(b)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	operand, err := s.operand(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Command(append(append([]string{"-overwrite_original"}, tags...), operand)...); err != nil {
		t.Fatalf("exiftool %q: %v", tags, err)
	}
}

// startExtractor returns an Extractor of backend b that is closed at the end
// of the test.
func startExtractor(t *testing.T, b backendChoice) *Extractor {
	t.Helper()
	e := newExtractor(b)
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return e
}

// idleCount returns the number of idle servers.
func (e *Extractor) idleCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.idle)
}

func TestExtractFixture(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		info, err := startExtractor(t, b).Extract(t.Context(), fixture)
		if err != nil {
			t.Fatal(err)
		}

		e := info.Exif
		if e.CameraMake != "samsung" || e.CameraModel != "SM-G930P" || e.ShutterSpeed != "1/1600" ||
			e.Aperture != "1.70" || e.ISO != 40 || e.FocalLength != "4.20mm" {
			t.Errorf("Exif = %+v", e)
		}
		if want := time.Date(2017, 5, 29, 11, 11, 16, 0, time.UTC); !e.CaptureDate.Equal(want) {
			t.Errorf("CaptureDate = %v, want %v", e.CaptureDate, want)
		}
		// 26° 34′ 57.06″ N, 80° 12′ 0.84″ W
		if math.Abs(e.Latitude-26.58251667) > 1e-6 || math.Abs(e.Longitude+80.20023333) > 1e-6 {
			t.Errorf("position = %v, %v", e.Latitude, e.Longitude)
		}

		// XMP wins over IPTC-IIM where both are present.
		i := info.IPTC
		if i.Title != "object name here" || i.Creator != "Carl Seibert (XMP)" ||
			!strings.HasPrefix(i.Description, "(This caption in XMP)") ||
			i.Copyright != "© Copyright 2017 Carl Seibert  metadatamatters.blog (XMP)" ||
			i.Credit != "credit here" || i.Source != "source here" {
			t.Errorf("IPTC = %+v", i)
		}
		if want := time.Date(2017, 5, 29, 17, 19, 21, 0, time.FixedZone("", -4*3600)); !i.Created.Equal(want) {
			t.Errorf("Created = %v, want %v", i.Created, want)
		}
		if len(i.Keywords) == 0 || i.Keywords[0] != "keywords go here" || slices.Contains(i.Keywords, "") {
			t.Errorf("Keywords = %q", i.Keywords)
		}
		if len(info.XMP.Packet) == 0 {
			t.Error("no XMP packet")
		}
	})
}

func TestExtractXMPGPS(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		path := newJPEG(t)
		writeTags(t, b, path, "-XMP-exif:GPSLatitude=10.5N", "-XMP-exif:GPSLongitude=20.25W")

		info, err := startExtractor(t, b).Extract(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		// The strings are stored as ExifTool writes them into the packet.
		if info.XMP.GPSLatitude != "10,30.0N" || info.XMP.GPSLongitude != "20,15.0W" {
			t.Errorf("XMP GPS = %q, %q", info.XMP.GPSLatitude, info.XMP.GPSLongitude)
		}
		// With no EXIF position, the XMP one is used.
		if info.Exif.Latitude != 10.5 || info.Exif.Longitude != -20.25 {
			t.Errorf("position = %v, %v, want 10.5, -20.25", info.Exif.Latitude, info.Exif.Longitude)
		}
	})
}

func TestExtractErrors(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		e := startExtractor(t, b)
		for _, path := range []string{"", "a\nb.jpg", filepath.Join(t.TempDir(), "missing.jpg")} {
			if _, err := e.Extract(t.Context(), path); err == nil {
				t.Errorf("Extract(%q) succeeded, want an error", path)
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := e.Extract(ctx, newJPEG(t)); !errors.Is(err, context.Canceled) {
			t.Errorf("Extract with a canceled context = %v, want %v", err, context.Canceled)
		}
	})
}

func TestExtractReusesAndRetiresServers(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		e := startExtractor(t, b)
		if _, err := e.Extract(t.Context(), newJPEG(t)); err != nil {
			t.Fatal(err)
		}
		if n := e.idleCount(); n != 1 {
			t.Fatalf("after a small file, %d idle servers, want 1", n)
		}

		// A file this large retires a WASM server, even though ExifTool cannot
		// read it and it has no metadata. A native server's memory is not tied
		// to the file, so it is kept.
		big := filepath.Join(t.TempDir(), "big.jpg")
		if err := os.WriteFile(big, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(big, retireFileBytes); err != nil {
			t.Fatal(err)
		}
		info, err := e.Extract(t.Context(), big)
		if err != nil {
			t.Fatalf("Extract of a file of zeros: %v", err)
		}
		if info.Exif != (Exif{}) || info.XMP.Packet != nil {
			t.Errorf("Extract of a file of zeros returned metadata %+v, want none", info)
		}
		want := 0
		if b.native {
			want = 1
		}
		if n := e.idleCount(); n != want {
			t.Errorf("after a %d-byte file, %d idle servers, want %d", retireFileBytes, n, want)
		}
	})
}

func TestExtractConcurrent(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		e := startExtractor(t, b)
		path := newJPEG(t)
		var wg sync.WaitGroup
		for range 3 * e.slots {
			wg.Go(func() {
				if _, err := e.Extract(t.Context(), path); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if n := int64(e.idleCount()); n < 1 || n > e.slots {
			t.Errorf("%d idle servers, want 1 to %d", n, e.slots)
		}
	})
}

func TestShutdownIdle(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		e := startExtractor(t, b)
		if _, err := e.Extract(t.Context(), newJPEG(t)); err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		since := e.idle[0].since
		e.mu.Unlock()

		// Times are passed explicitly, so the janitor's real ticker, 30 s away,
		// plays no part.
		e.shutdownIdle(since.Add(idleTimeout - time.Second))
		if n := e.idleCount(); n != 1 {
			t.Fatalf("before idleTimeout, %d idle servers, want 1", n)
		}
		e.shutdownIdle(since.Add(idleTimeout))
		if n := e.idleCount(); n != 0 {
			t.Errorf("at idleTimeout, %d idle servers, want 0", n)
		}
	})
}

func TestClose(t *testing.T) {
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Extract(t.Context(), newJPEG(t)); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err = e.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err = e.Extract(t.Context(), newJPEG(t)); !errors.Is(err, ErrClosed) {
		t.Errorf("Extract after Close = %v, want %v", err, ErrClosed)
	}
}

// newMPFJPEG writes a JPEG whose MPF (APP2) segment describes a second JPEG
// appended after it, as phones store HDR gain maps and depth maps.
func newMPFJPEG(t *testing.T) string {
	t.Helper()
	encode := func(size int) []byte {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, size, size)), nil); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	primary, second := encode(16), encode(64)

	// The MPF payload is "MPF\0" and a little-endian TIFF structure with one
	// IFD: MPFVersion, NumberOfImages and an MPEntry for each image.
	const entries = 3
	ifdLen := 2 + entries*12 + 4
	tiff := binary.LittleEndian.AppendUint16([]byte("II"), 42)
	tiff = binary.LittleEndian.AppendUint32(tiff, 8)
	tiff = binary.LittleEndian.AppendUint16(tiff, entries)
	entry := func(tag, typ uint16, count, value uint32) {
		tiff = binary.LittleEndian.AppendUint16(tiff, tag)
		tiff = binary.LittleEndian.AppendUint16(tiff, typ)
		tiff = binary.LittleEndian.AppendUint32(tiff, count)
		tiff = binary.LittleEndian.AppendUint32(tiff, value)
	}
	entry(0xB000, 7, 4, binary.LittleEndian.Uint32([]byte("0100")))
	entry(0xB001, 4, 1, 2)
	entry(0xB002, 7, 32, uint32(8+ifdLen))
	tiff = binary.LittleEndian.AppendUint32(tiff, 0) // no next IFD

	// The segment sits after SOI: marker, length, "MPF\0", then the TIFF data
	// with the two 16-byte MPEntry records.
	segLen := 2 + 4 + len(tiff) + 32
	tiffStart := 2 + 2 + 2 + 4
	firstLen := len(primary) + 2 + segLen
	mpEntry := func(attr, size, offset uint32) {
		tiff = binary.LittleEndian.AppendUint32(tiff, attr)
		tiff = binary.LittleEndian.AppendUint32(tiff, size)
		tiff = binary.LittleEndian.AppendUint32(tiff, offset)
		tiff = binary.LittleEndian.AppendUint32(tiff, 0) // no dependent images
	}
	mpEntry(0x20030000, uint32(firstLen), 0)
	mpEntry(0, uint32(len(second)), uint32(firstLen-tiffStart))

	file := append([]byte{}, primary[:2]...) // SOI
	file = append(file, 0xFF, 0xE2, byte(segLen>>8), byte(segLen))
	file = append(file, "MPF\x00"...)
	file = append(file, tiff...)
	file = append(file, primary[2:]...)
	file = append(file, second...)

	path := filepath.Join(t.TempDir(), "mpf.jpg")
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestArgsExcludeMPFImages verifies that ExifTool's output for a JPEG with an
// MPF image has no MPImage tags. With -b the embedded image would otherwise be
// sent base64-encoded: about 1.2 MB of output for a typical phone photo.
func TestArgsExcludeMPFImages(t *testing.T) {
	forEachBackend(t, func(t *testing.T, b backendChoice) {
		e := startExtractor(t, b)
		path := newMPFJPEG(t)
		s, err := e.take()
		if err != nil {
			t.Fatal(err)
		}
		defer e.put(s, false)
		operand, err := s.operand(path)
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.Command(append(args(), operand)...)
		if err != nil {
			t.Fatalf("exiftool: %v", err)
		}
		var objects []map[string]any
		if err := json.Unmarshal(out, &objects); err != nil || len(objects) != 1 {
			t.Fatalf("exiftool output %q: %v", out, err)
		}
		if objects[0]["MPF0:NumberOfImages"] == nil {
			t.Fatalf("the test file has no MPF segment; tags: %v", slices.Sorted(maps.Keys(objects[0])))
		}
		for tag := range objects[0] {
			if strings.Contains(tag, ":MPImage") {
				t.Errorf("output has %s; MPImage tags should be excluded", tag)
			}
		}
	})
}
