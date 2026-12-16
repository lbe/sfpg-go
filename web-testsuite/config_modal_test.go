//go:build e2eweb

package web_testsuite

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"

	"golang.org/x/net/html"
)

// =========================================================================
// Section 8: Config Modal Save
//
// HTTP contract for POST /config. The save flow through the modal, including
// persistence and the restart dialog, is covered by Playwright:
// tests/config.spec.ts.
// =========================================================================

// TestConfigModal_Unauthenticated_SaveFails verifies that POST /config
// without an authenticated session is rejected.
func TestConfigModal_Unauthenticated_SaveFails(t *testing.T) {
	client := newClient()
	resp := doRequest(t, client, http.MethodPost, "/config", url.Values{
		"site_name": {"ShouldNotPersist"},
	}, false)
	defer resp.Body.Close()

	status := "PASS"
	note := "OK"
	if resp.StatusCode != http.StatusUnauthorized {
		status = "FAIL"
		note = fmt.Sprintf("expected 401, got %d", resp.StatusCode)
	}

	reportResult(t, 73, "/config", "POST", "No", http.StatusUnauthorized, resp.StatusCode, status, note)
	if status == "FAIL" {
		t.Fatalf("#73 POST /config unauth: %s", note)
	}
}

// parseConfigForm fetches GET /config, parses the form, and returns all
// current field values. It understands text inputs, checkboxes, single-selects,
// and multi-selects.
func parseConfigForm(t *testing.T, client *http.Client) (url.Values, error) {
	t.Helper()
	return parseConfigFormRaw(client)
}

// parseConfigFormRaw is the TestMain-safe variant of parseConfigForm: same
// logic, but takes no *testing.T so package-level setup helpers can use it.
func parseConfigFormRaw(client *http.Client) (url.Values, error) {
	resp, err := client.Get(serverURL + "/config")
	if err != nil {
		return nil, fmt.Errorf("GET /config: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GET /config expected 200, got %d: %s", resp.StatusCode, string(body))
	}

	doc, err := html.Parse(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("parse HTML: %w", err)
	}

	form := FindElementByID(doc, "config-form")
	if form == nil {
		return nil, fmt.Errorf("#config-form not found")
	}

	values := url.Values{}

	for _, input := range FindAllElements(form, func(n *html.Node) bool {
		return n.Type == html.ElementNode && (n.Data == "input" || n.Data == "select" || n.Data == "textarea")
	}) {
		name := GetAttr(input, "name")
		if name == "" {
			continue
		}

		// Hidden token input removed; COP handles request forgery at the router level

		switch input.Data {
		case "input":
			inputType := GetAttr(input, "type")
			switch inputType {
			case "checkbox":
				if hasAttr(input, "checked") {
					values.Set(name, "on")
				} else {
					values.Set(name, "false")
				}
			case "file", "submit", "button", "image":
				// Not part of the save payload.
			default:
				values.Set(name, GetAttr(input, "value"))
			}
		case "select":
			if hasAttr(input, "multiple") {
				for _, opt := range FindAllElements(input, func(n *html.Node) bool {
					return n.Type == html.ElementNode && n.Data == "option" && hasAttr(n, "selected")
				}) {
					values.Add(name, GetAttr(opt, "value"))
				}
			} else {
				for c := input.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.ElementNode && c.Data == "option" && hasAttr(c, "selected") {
						values.Set(name, GetAttr(c, "value"))
						break
					}
				}
				if values.Get(name) == "" {
					// Fall back to the first option if none is explicitly selected.
					for c := input.FirstChild; c != nil; c = c.NextSibling {
						if c.Type == html.ElementNode && c.Data == "option" {
							values.Set(name, GetAttr(c, "value"))
							break
						}
					}
				}
			}
		case "textarea":
			values.Set(name, GetTextContent(input))
		}
	}

	return values, nil
}

// cloneValues returns a deep copy of url.Values.
func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vals := range v {
		out[k] = append([]string(nil), vals...)
	}
	return out
}

// hasAttr reports whether the node has the given attribute (regardless of value).
func hasAttr(n *html.Node, key string) bool {
	for _, attr := range n.Attr {
		if attr.Key == key {
			return true
		}
	}
	return false
}
