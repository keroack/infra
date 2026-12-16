package outdated

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

// upstream is a test server standing in for every upstream a feed reads.
func upstream(t *testing.T) (*httptest.Server, *Client) {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
	}
	reply("/repos/nektos/act/releases/latest", `{"tag_name": "v0.2.90"}`)
	reply("/repos/rust-lang/rustup/tags", `[{"name": "1.29.0"}, {"name": "1.30.0-beta.1"}, {"name": "1.29.2"}, {"name": "1.4.0"}]`)
	reply("/android-cli/METADATA", "version=1.0.16625370\ntimestamp=1792110398\n")
	reply("/go.json", `[{"version": "go1.27.3", "stable": true}, {"version": "go1.28rc1", "stable": false}, {"version": "go1.26.10", "stable": true}]`)
	reply("/repository2-3.xml", `<?xml version="1.0"?>
<sdk:sdk-repository xmlns:sdk="http://schemas.android.com/sdk/android/repo/repository2/03">
  <channel id="channel-0">stable</channel><channel id="channel-1">beta</channel>
  <remotePackage path="build-tools;36.0.0"><revision><major>36</major><minor>0</minor><micro>0</micro></revision><channelRef ref="channel-0"/></remotePackage>
  <remotePackage path="build-tools;37.0.0"><revision><major>37</major><minor>0</minor><micro>0</micro></revision><channelRef ref="channel-0"/></remotePackage>
  <remotePackage path="build-tools;37.0.0-rc2"><revision><major>37</major><minor>0</minor><micro>0</micro><preview>2</preview></revision><channelRef ref="channel-0"/></remotePackage>
  <remotePackage path="build-tools;38.0.0"><revision><major>38</major><minor>0</minor><micro>0</micro></revision><channelRef ref="channel-1"/></remotePackage>
</sdk:sdk-repository>`)
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") != "repository:team/image:pull" {
			http.Error(w, "scope", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"token": "pull"}`)
	})
	var server *httptest.Server
	mux.HandleFunc("/v2/team/image/manifests/act-24.04", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pull" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry",scope="repository:team/image:pull"`, server.URL))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("1", 64))
		fmt.Fprintf(w, `{"manifests": [{"digest": "sha256:%s", "platform": {"os": "linux", "architecture": "arm64"}},
			{"digest": "sha256:%s", "platform": {"os": "linux", "architecture": "amd64"}}]}`, strings.Repeat("2", 64), strings.Repeat("3", 64))
	})
	mux.HandleFunc("/v2/team/image/tags/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pull" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry",scope="repository:team/image:pull"`, server.URL))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Two pages, the registry's Link naming the second.
		if r.URL.Query().Get("last") == "" {
			w.Header().Set("Link", `</v2/team/image/tags/list?n=2&last=3.0.8-alpine>; rel="next"`)
			fmt.Fprint(w, `{"tags": ["3.0.8-alpine", "3.0.8"]}`)
			return
		}
		fmt.Fprint(w, `{"tags": ["3.0.30-alpine", "3.4.7-alpine-rc1", "latest"]}`)
	})
	server = httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	return server, &Client{HTTP: server.Client(), GitHub: server.URL}
}

func TestEachFeedNamesTheNewestVersion(t *testing.T) {
	server, client := upstream(t)
	registry := strings.TrimPrefix(server.URL, "https://")
	feeds := map[catalog.FeedKind][]struct {
		feed catalog.Feed
		want string
	}{
		catalog.FeedGitHubReleases: {{catalog.Feed{Repository: "nektos/act", Tag: "v{version}"}, "0.2.90"}},
		catalog.FeedGitHubTags:     {{catalog.Feed{Repository: "rust-lang/rustup", Tag: "{version}"}, "1.29.2"}},
		catalog.FeedJSONIndex: {{catalog.Feed{URL: server.URL + "/go.json", Version: "/version",
			Where: map[string]any{"/stable": true}, Prefix: "go"}, "1.27.3"}},
		catalog.FeedOCITag: {
			{catalog.Feed{Repository: registry + "/team/image", Tag: "act-24.04", Platform: "linux/amd64"}, strings.Repeat("3", 64)},
			{catalog.Feed{Repository: registry + "/team/image", Tag: "act-24.04"}, strings.Repeat("1", 64)},
		},
		catalog.FeedOCITags:           {{catalog.Feed{Repository: registry + "/team/image", Tag: "{version}-alpine"}, "3.0.30"}},
		catalog.FeedAndroidRepository: {{catalog.Feed{URL: server.URL + "/repository2-3.xml", Path: "build-tools;"}, "37.0.0"}},
		catalog.FeedProperties:        {{catalog.Feed{URL: server.URL + "/android-cli/METADATA", Version: "version"}, "1.0.16625370"}},
	}
	for _, kind := range catalog.FeedKinds {
		cases, ok := feeds[kind]
		if !ok {
			t.Errorf("no case for feed kind %s", kind)
		}
		for _, test := range cases {
			test.feed.Kind = kind
			got, err := New(test.feed).Newest(client)
			if err != nil || got != test.want {
				t.Errorf("%s %+v: %q, %v", kind, test.feed, got, err)
			}
		}
	}
}

func TestAJSONIndexKeepsItemsMatchingItsWhereAndReadsAnObjectAsOne(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/node.json", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"version": "v26.12.1", "lts": false}, {"version": "v24.22.1", "lts": "Krypton"}, {"version": "v24.9.0", "lts": "Krypton"}]`)
	})
	mux.HandleFunc("/chrome.json", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"channels": {"Stable": {"version": "156.0.8078.47"}, "Beta": {"version": "157.0.1.2"}}}`)
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	client := &Client{HTTP: server.Client(), GitHub: server.URL}
	for feed, want := range map[*catalog.Feed]string{
		{Kind: catalog.FeedJSONIndex, URL: server.URL + "/node.json", Version: "/version", Where: map[string]any{"/lts": "*"}, Prefix: "v"}: "24.22.1",
		{Kind: catalog.FeedJSONIndex, URL: server.URL + "/chrome.json", Version: "/channels/Stable/version"}:                                "156.0.8078.47",
	} {
		if got, err := New(*feed).Newest(client); err != nil || got != want {
			t.Errorf("%s: %q, %v", feed.URL, got, err)
		}
	}
}

func TestHeavyDartFeedTracksTheStableArchive(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	feed := cat.Packages["dart"].Upstream[0].Feed
	if feed.Kind != catalog.FeedJSONIndex || feed.URL != "https://storage.googleapis.com/dart-archive/channels/stable/release/latest/VERSION" {
		t.Fatalf("Dart must track the stable SDK archive, got %+v", feed)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"date":"2026-12-15","version":"3.14.4"}`)
	}))
	defer server.Close()
	feed.URL = server.URL
	if got, err := New(feed).Newest(&Client{HTTP: server.Client()}); err != nil || got != "3.14.4" {
		t.Fatalf("Dart stable release %q, %v", got, err)
	}
}

func TestHeavyNodeFeedTracksCurrentReleaseLine(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[
			{"version": "v27.0.0-rc.1", "lts": false},
			{"version": "v26.1.0", "lts": false},
			{"version": "v24.9.0", "lts": "Krypton"}
		]`)
	}))
	defer server.Close()
	node := cat.Packages["node"]
	pin := "26.0.0"
	node.Pin = &pin
	node.Upstream[0].Feed.URL = server.URL
	report := Check(&catalog.Catalog{Packages: map[string]catalog.Package{"node": node}}, &Client{HTTP: server.Client()})
	if len(report.Entries) != 1 {
		t.Fatalf("want one Node report entry, got %+v", report.Entries)
	}
	want := Entry{ID: "node", Kind: "package", Pin: pin, Newest: "26.1.0", Status: "lagging"}
	if got := report.Entries[0]; got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestTheReportSaysWhichPinsLagAndWhy(t *testing.T) {
	server, client := upstream(t)
	registry := strings.TrimPrefix(server.URL, "https://")
	pin := func(version string) *string { return &version }
	lag := &catalog.Lag{Reason: "waits for the runner image", Event: "ubuntu-26.04 runners"}
	cat := &catalog.Catalog{
		Packages: map[string]catalog.Package{
			"act":  {ID: "act", Pin: pin("0.2.89"), Upstream: []catalog.Upstream{{Feed: catalog.Feed{Kind: catalog.FeedGitHubReleases, Repository: "nektos/act", Tag: "v{version}"}}}},
			"held": {ID: "held", Pin: pin("0.2.80"), Upstream: []catalog.Upstream{{Feed: catalog.Feed{Kind: catalog.FeedGitHubReleases, Repository: "nektos/act", Tag: "v{version}"}, Lag: lag}}},
			"rust": {ID: "rust", Pin: pin("1.98.1"), Artifacts: []string{"rustup-linux-x64"},
				Upstream: []catalog.Upstream{{Tracks: "artifacts", Feed: catalog.Feed{Kind: catalog.FeedGitHubTags, Repository: "rust-lang/rustup", Tag: "{version}"}}}},
			"gone": {ID: "gone", Pin: pin("1.0.0"), Upstream: []catalog.Upstream{{Feed: catalog.Feed{Kind: catalog.FeedGitHubReleases, Repository: "nobody/gone", Tag: "v{version}"}}}},
		},
		Artifacts: map[string]catalog.Artifact{
			"rustup-linux-x64": {ID: "rustup-linux-x64", Version: "1.29.2"},
			"registry-image": {ID: "registry-image", Kind: "container-image", Version: "3.0.8", SHA256: strings.Repeat("1", 64),
				Upstream: []catalog.Upstream{
					{Feed: catalog.Feed{Kind: catalog.FeedOCITag, Repository: registry + "/team/image", Tag: "act-24.04"}},
					{Tracks: "version", Feed: catalog.Feed{Kind: catalog.FeedOCITags, Repository: registry + "/team/image", Tag: "{version}-alpine"}},
				}},
		},
		Actions: []catalog.Action{{Repository: "nektos/act", SHA: strings.Repeat("a", 40), Version: "0.2.90",
			Upstream: []catalog.Upstream{{Feed: catalog.Feed{Kind: catalog.FeedGitHubReleases, Repository: "nektos/act", Tag: "v{version}"}}}}},
	}
	report := Check(cat, client)
	statuses := map[string]string{}
	for _, entry := range report.Entries {
		statuses[entry.ID] = entry.Status
		if entry.ID == "held" && entry.Lag != lag {
			t.Errorf("a held pin carries its lag: %+v", entry)
		}
		if entry.ID == "gone" && entry.Error == "" {
			t.Errorf("an upstream that cannot answer says why: %+v", entry)
		}
	}
	want := map[string]string{"act": "lagging", "held": "held", "rust artifacts": "current", "gone": "unknown", "nektos/act": "current",
		"registry-image": "current", "registry-image version": "lagging"}
	encoded, _ := json.Marshal(statuses)
	if len(statuses) != len(want) {
		t.Fatalf("%s", encoded)
	}
	for id, status := range want {
		if statuses[id] != status {
			t.Errorf("%s is %q, want %q: %s", id, statuses[id], status, encoded)
		}
	}
	if err := json.Unmarshal([]byte(`{"AptSnapshot":"20261020T000000Z","AptSnapshotLag":{"reason":"qualification","event":"runner passes"}}`), cat); err != nil {
		t.Fatal(err)
	}
	withSnapshot := Check(cat, client)
	if withSnapshot.Schema != report.Schema || len(withSnapshot.Entries) != len(report.Entries)+1 {
		t.Fatalf("snapshot must append one entry in schema 1: %+v", withSnapshot)
	}
	if !reflect.DeepEqual(withSnapshot.Entries[:len(report.Entries)], report.Entries) || withSnapshot.Entries[len(report.Entries)].ID != "apt_snapshot" {
		t.Fatalf("snapshot changed prior entries or ordering: %+v", withSnapshot)
	}
}

type checkpointRequests int

func (requests *checkpointRequests) RoundTrip(*http.Request) (*http.Response, error) {
	*requests++
	return nil, fmt.Errorf("unexpected checkpoint upstream request")
}

func TestSnapshotReportNeedsNoUpstream(t *testing.T) {
	for _, test := range []struct {
		name, snapshot, status string
		lag                    *catalog.Lag
	}{
		{"held", "20261020T000000Z", "held", &catalog.Lag{Reason: "qualification", Event: "runner passes"}},
		{"unknown", "20261020T000000Z", "unknown", nil},
		{"absent", "", "", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"AptSnapshot": test.snapshot, "AptSnapshotLag": test.lag})
			if err != nil {
				t.Fatal(err)
			}
			var cat catalog.Catalog
			if err := json.Unmarshal(body, &cat); err != nil {
				t.Fatal(err)
			}
			var requests checkpointRequests
			report := Check(&cat, &Client{HTTP: &http.Client{Transport: &requests}})
			if report.Schema != 1 || requests != 0 {
				t.Fatalf("schema %d, upstream requests %d", report.Schema, requests)
			}
			if test.snapshot == "" {
				if len(report.Entries) != 0 {
					t.Fatalf("empty snapshot reported: %+v", report)
				}
				return
			}
			if len(report.Entries) != 1 {
				t.Fatalf("want one checkpoint entry, got %+v", report)
			}
			entry := report.Entries[0]
			if entry.ID != "apt_snapshot" || entry.Kind != "snapshot" || entry.Pin != test.snapshot || entry.Status != test.status || !reflect.DeepEqual(entry.Lag, test.lag) {
				t.Fatalf("checkpoint: %+v", entry)
			}
			if (entry.Error != "") != (test.status == "unknown") {
				t.Fatalf("only an unexplained snapshot needs an error: %+v", entry)
			}
			encoded, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), `"newest"`) {
				t.Fatalf("checkpoint has no newest release: %s", encoded)
			}
		})
	}
}
