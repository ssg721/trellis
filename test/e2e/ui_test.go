package e2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The web page: trellis-api serves it under /ui/, / leads there,
// and the catalog it fills its form from lists every published version.
func TestUIServedAndCatalog(t *testing.T) {
	e := start(t)

	r := e.do(http.MethodGet, "/v1/intent-definitions", "").want(t, http.StatusOK)
	items, _ := r.body["items"].([]any)
	var got []string
	for _, x := range items {
		m, _ := x.(map[string]any)
		got = append(got, fmt.Sprintf("%v@%v:%v", m["name"], m["version"], m["status"]))
	}
	if strings.Join(got, ",") != "s3-bucket@2:active,s3-bucket@1:deprecated" {
		t.Errorf("catalog: %v", got)
	}

	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(e.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/ui/" {
		t.Errorf("GET /: %d %q, want 302 to /ui/", resp.StatusCode, resp.Header.Get("Location"))
	}

	for path, want := range map[string]string{
		"/ui/":            "text/html",
		"/ui/app.js":      "text/javascript",
		"/ui/lib.js":      "text/javascript",
		"/ui/form.js":     "text/javascript",
		"/ui/requests.js": "text/javascript",
		"/ui/app.css":     "text/css",
		"/ui/icon.svg":    "image/svg+xml",
	} {
		resp, err := http.Get(e.base + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), want) || len(body) == 0 {
			t.Errorf("GET %s: %d %q (%d bytes), want 200 %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), len(body), want)
		}
	}
}
