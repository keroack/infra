package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/outdated"
)

type unanswered struct{}

func (unanswered) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader(""))}, nil
}

// catalog outdated reports every version the catalog records, here against upstreams that all
// fail to answer.
func TestCatalogOutdatedReportsEachRecordedVersion(t *testing.T) {
	options := testOptions(t, nil)
	options.Upstreams = &outdated.Client{HTTP: &http.Client{Transport: unanswered{}}, GitHub: "https://api.github.invalid"}
	var stdout, stderr bytes.Buffer
	if code := RunWith([]string{"catalog", "outdated"}, &stdout, &stderr, options); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var report outdated.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Schema != 1 {
		t.Fatalf("report schema %d", report.Schema)
	}
	kinds := map[string]int{}
	for _, entry := range report.Entries {
		kinds[entry.Kind]++
		if entry.Kind == "snapshot" {
			if entry.ID != "apt_snapshot" || entry.Pin != "20261119T000000Z" || entry.Status != "held" || entry.Lag == nil || entry.Error != "" || entry.Newest != "" {
				t.Errorf("checkpoint hold: %+v", entry)
			}
			continue
		}
		if entry.Status != "unknown" || entry.Error == "" {
			t.Errorf("%+v", entry)
		}
	}
	images := 0
	for _, artifact := range loadCatalog(t).Artifacts {
		images += len(artifact.Upstream)
	}
	if kinds["package"] < 20 || kinds["image"] != images || kinds["action"] == 0 || kinds["snapshot"] != 1 {
		t.Errorf("entries by kind: %v, %d image upstreams", kinds, images)
	}
	if code := RunWith([]string{"catalog", "newest"}, &stdout, &stderr, options); code == 0 {
		t.Error("catalog takes outdated alone")
	}
}
