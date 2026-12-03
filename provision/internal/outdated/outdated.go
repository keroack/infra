// Package outdated reads each pin's upstream, as the catalog declares it, and reports which pins
// lag the newest version their upstream has.
package outdated

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
)

// Client reaches upstreams: over HTTP, GitHub's through its API root.
type Client struct {
	HTTP   *http.Client
	GitHub string
}

// Default is the client upstreams answer the engine through.
func Default() *Client {
	return &Client{HTTP: &http.Client{Timeout: time.Minute}, GitHub: "https://api.github.com"}
}

// Source names the newest version an upstream has.
type Source interface {
	Newest(client *Client) (string, error)
}

// New is the source a feed names.
func New(feed catalog.Feed) Source {
	switch feed.Kind {
	case catalog.FeedGitHubReleases:
		return githubReleases{feed}
	case catalog.FeedGitHubTags:
		return githubTags{feed}
	case catalog.FeedJSONIndex:
		return jsonIndex{feed}
	case catalog.FeedOCITag:
		return ociTag{feed}
	case catalog.FeedOCITags:
		return ociTags{feed}
	case catalog.FeedAndroidRepository:
		return androidRepository{feed}
	case catalog.FeedProperties:
		return properties{feed}
	}
	panic(fmt.Sprintf("feed kind %q has no source", feed.Kind))
}

// Entry reports a pin's upstream comparison or declared checkpoint hold.
type Entry struct {
	ID     string       `json:"id"`
	Kind   string       `json:"kind"`
	Pin    string       `json:"pin"`
	Newest string       `json:"newest,omitempty"`
	Status string       `json:"status"`
	Lag    *catalog.Lag `json:"lag,omitempty"`
	Error  string       `json:"error,omitempty"`
}

// Report is every entry, packages first, then images, actions and the apt snapshot.
type Report struct {
	Schema  int     `json:"schema"`
	Entries []Entry `json:"entries"`
}

// Check reports upstream versions and the catalog's declared snapshot hold.
func Check(cat *catalog.Catalog, client *Client) Report {
	report := Report{Schema: 1, Entries: []Entry{}}
	// lags says whether the newest version is past the pin: by version order, or for a digest,
	// by being another.
	check := func(id, kind, pin string, upstream catalog.Upstream, lags func(newest, pin string) bool) {
		entry := Entry{ID: id, Kind: kind, Pin: pin, Status: "current"}
		newest, err := New(upstream.Feed).Newest(client)
		switch {
		case err != nil:
			entry.Status, entry.Error = "unknown", err.Error()
		case lags(newest, pin):
			entry.Newest, entry.Status = newest, "lagging"
			if upstream.Lag != nil {
				entry.Status, entry.Lag = "held", upstream.Lag
			}
		default:
			entry.Newest = newest
		}
		report.Entries = append(report.Entries, entry)
	}
	ids := make([]string, 0, len(cat.Packages))
	for id := range cat.Packages {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		pkg := cat.Packages[id]
		for _, upstream := range pkg.Upstream {
			name, pin := id, ""
			switch tracks := upstream.Tracks; {
			case tracks == "" || tracks == "pin":
				pin = *pkg.Pin
			case tracks == "artifacts":
				name, pin = id+" artifacts", cat.Artifacts[pkg.Artifacts[0]].Version
			default:
				expected := strings.TrimPrefix(tracks, "expected:")
				name = id + " " + tracks
				for _, value := range pkg.Probe.Expected {
					if value.Name == expected {
						pin = value.Value
					}
				}
			}
			check(name, "package", pin, upstream, newer)
		}
	}
	artifacts := make([]string, 0, len(cat.Artifacts))
	for id := range cat.Artifacts {
		artifacts = append(artifacts, id)
	}
	sort.Strings(artifacts)
	for _, id := range artifacts {
		artifact := cat.Artifacts[id]
		for _, upstream := range artifact.Upstream {
			if upstream.Tracks == "version" {
				check(id+" version", "image", artifact.Version, upstream, newer)
			} else {
				check(id, "image", artifact.SHA256, upstream, func(newest, pin string) bool { return newest != pin })
			}
		}
	}
	for _, action := range cat.Actions {
		for _, upstream := range action.Upstream {
			check(action.Repository, "action", action.Version, upstream, newer)
		}
	}
	if cat.AptSnapshot != "" {
		entry := Entry{ID: "apt_snapshot", Kind: "snapshot", Pin: cat.AptSnapshot, Status: "held", Lag: cat.AptSnapshotLag}
		if entry.Lag == nil {
			entry.Status, entry.Error = "unknown", "apt snapshot has no hold rationale"
		}
		report.Entries = append(report.Entries, entry)
	}
	return report
}

var plainVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// newer reports whether version a comes after b, comparing their numbers in order.
func newer(a, b string) bool {
	numbers := func(version string) []int {
		var parts []int
		for _, part := range regexp.MustCompile(`[0-9]+`).FindAllString(version, -1) {
			number, _ := strconv.Atoi(part)
			parts = append(parts, number)
		}
		return parts
	}
	return slices.Compare(numbers(a), numbers(b)) > 0
}

// newest is the newest plain version among versions, an error naming where when there is none.
func newest(versions []string, where string) (string, error) {
	found := ""
	for _, version := range versions {
		if plainVersion.MatchString(version) && (found == "" || newer(version, found)) {
			found = version
		}
	}
	if found == "" {
		return "", fmt.Errorf("%s names no version", where)
	}
	return found, nil
}
