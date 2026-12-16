//go:build e2eweb

package web_testsuite

import (
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// =========================================================================
// Section 9: Lightbox Navigation Tests
//
// The rendered prev/next links point to the correct neighbors in filename
// order. Opening, clicking through and loop-around are covered by Playwright:
// tests/lightbox.spec.ts.
// =========================================================================

// lightboxFile holds a file id and its filename for navigation assertions.
type lightboxFile struct {
	ID       int64
	Filename string
}

// lightboxFixture loads a folder with at least minImages and returns the
// sorted file list plus the first file. It skips the test if no suitable
// folder exists.
func lightboxFixture(t *testing.T, minImages int) ([]lightboxFile, lightboxFile) {
	t.Helper()

	out, err := exec.Command("sqlite3", "-noheader", dbPath,
		fmt.Sprintf(`SELECT f.id, f.filename
					 FROM files f
					 WHERE f.folder_id = (
						 SELECT folder_id FROM files
						 GROUP BY folder_id
						 HAVING COUNT(*) >= %d
						 ORDER BY folder_id
						 LIMIT 1
					 )
					 ORDER BY f.filename`, minImages)).Output()
	if err != nil {
		t.Skipf("SKIP: could not query lightbox fixture: %v", err)
	}

	var files []lightboxFile
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 2)
		if len(parts) != 2 {
			continue
		}
		id, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			continue
		}
		files = append(files, lightboxFile{ID: id, Filename: parts[1]})
	}

	if len(files) < minImages {
		t.Skipf("SKIP: no folder with at least %d images", minImages)
	}

	return files, files[0]
}

// TestLightbox_NextAndPrevLinks verifies the rendered lightbox contains
// hx-get links pointing to the correct next/prev file IDs (filename order,
// with wrap-around).
func TestLightbox_NextAndPrevLinks(t *testing.T) {
	files, first := lightboxFixture(t, 2)
	last := files[len(files)-1]
	second := files[1]

	client := newClient()
	path := fmt.Sprintf("/lightbox/%d", first.ID)
	resp := doRequest(t, client, http.MethodGet, path, nil, true)
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s expected 200, got %d: %s", path, resp.StatusCode, string(body))
	}

	doc, err := html.Parse(resp.Body)
	if err != nil {
		t.Fatalf("failed to parse lightbox HTML: %v", err)
	}

	currentPath, nextPath, prevPath := extractLightboxInitArgs(t, doc)

	status := "PASS"
	note := "OK"

	expectedCurrent := fmt.Sprintf("/raw-image/%d", first.ID)
	expectedNext := fmt.Sprintf("/raw-image/%d", second.ID)
	expectedPrev := fmt.Sprintf("/raw-image/%d", last.ID)

	switch {
	case currentPath != expectedCurrent:
		status = "FAIL"
		note = fmt.Sprintf("current path: expected %q, got %q", expectedCurrent, currentPath)
	case nextPath != expectedNext:
		status = "FAIL"
		note = fmt.Sprintf("next path: expected %q, got %q", expectedNext, nextPath)
	case prevPath != expectedPrev:
		status = "FAIL"
		note = fmt.Sprintf("prev path: expected %q, got %q", expectedPrev, prevPath)
	}

	reportResult(t, 75, path, "GET", "No", http.StatusOK, resp.StatusCode, status, note)
	if status == "FAIL" {
		t.Fatalf("#75 GET /lightbox next/prev links: %s", note)
	}

	// Also verify the navigation buttons have hx-get pointing to the same IDs.
	nextBtn := FindElementByID(doc, "lightbox-next-btn")
	prevBtn := FindElementByID(doc, "lightbox-prev-btn")
	if nextBtn == nil || prevBtn == nil {
		t.Fatal("missing lightbox-next-btn or lightbox-prev-btn")
	}

	nextHref := GetAttr(nextBtn, "hx-get")
	prevHref := GetAttr(prevBtn, "hx-get")
	wantNext := fmt.Sprintf("/lightbox/%d", second.ID)
	wantPrev := fmt.Sprintf("/lightbox/%d", last.ID)
	if !strings.HasPrefix(nextHref, wantNext) {
		t.Fatalf("next button hx-get expected prefix %q, got %q", wantNext, nextHref)
	}
	if !strings.HasPrefix(prevHref, wantPrev) {
		t.Fatalf("prev button hx-get expected prefix %q, got %q", wantPrev, prevHref)
	}
}

// extractLightboxInitArgs parses the #lightbox-ui _="init ..." attribute and
// returns the current, next, and prev raw-image paths in order.
func extractLightboxInitArgs(t *testing.T, doc *html.Node) (current, next, prev string) {
	t.Helper()

	ui := FindElementByID(doc, "lightbox-ui")
	if ui == nil {
		t.Fatal("#lightbox-ui not found")
	}
	script := GetAttr(ui, "_")

	args, err := quotedStringsFromInitLightboxRouter(script)
	if err != nil {
		t.Fatalf("could not parse initLightboxRouter args from: %s: %v", script, err)
	}
	return args[1], args[2], args[3]
}

// quotedStringsFromInitLightboxRouter extracts the four single-quoted args after
// me in initLightboxRouter(me, 'id', 'curr', 'next', 'prev').
func quotedStringsFromInitLightboxRouter(script string) ([]string, error) {
	const marker = "initLightboxRouter"
	idx := strings.Index(script, marker)
	if idx < 0 {
		return nil, fmt.Errorf("initLightboxRouter not found")
	}
	rest := script[idx+len(marker):]
	open := strings.Index(rest, "(")
	if open < 0 {
		return nil, fmt.Errorf("missing (")
	}
	rest = rest[open+1:]

	var out []string
	for {
		rest = strings.TrimSpace(rest)
		if len(rest) == 0 {
			return nil, fmt.Errorf("unexpected end of script")
		}
		if rest[0] == ')' {
			break
		}
		if strings.HasPrefix(rest, "me") {
			rest = strings.TrimSpace(rest[2:])
			if strings.HasPrefix(rest, ",") {
				rest = rest[1:]
			}
			continue
		}
		if rest[0] != '\'' {
			return nil, fmt.Errorf("expected quoted arg, got %.20q", rest)
		}
		close := strings.Index(rest[1:], "'")
		if close < 0 {
			return nil, fmt.Errorf("unterminated quoted arg")
		}
		out = append(out, rest[1:1+close])
		rest = rest[1+close+1:]
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, ",") {
			rest = rest[1:]
		}
	}
	if len(out) != 4 {
		return nil, fmt.Errorf("expected 4 quoted args, got %d", len(out))
	}
	return out, nil
}
