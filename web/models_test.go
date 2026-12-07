package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The models are Pictura's choice: no step offers a pick, and there is
// nowhere to post one.
func TestNoModelPickers(t *testing.T) {
	e := newEnv(t)
	e.signup("mara")
	base, _ := e.finished(t)
	for _, path := range []string{"/stories/new", base + "/script", base + "/look", base + "/characters", base + "/world", base + "/pages", base + "/book"} {
		resp, body := e.get(path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
		for _, picker := range []string{"model-pick", `name="model`, "Sheets drawn by", "Concept art drawn by", "Pages drawn by", "Planned by", "Voiced by"} {
			if strings.Contains(body, picker) {
				t.Errorf("%s still offers a model (%q)", path, picker)
			}
		}
	}
	if resp, _ := e.post(base+"/models", url.Values{"role": {"pages"}, "model": {"gemini-3-pro-image"}}, true); resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("posting a pick: %d", resp.StatusCode)
	}
}
