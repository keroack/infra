package imagetest_test

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// 119. test_an_owed_commit_binds_before_every_newer_commit (Heavy, 3i)
func TestHeavyAnOwedCommitBindsBeforeEveryNewerCommit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id     string
		labels []string
	}{
		{"two labels", []string{"deliver/a", "deliver/b"}},
		{"one label left", []string{"deliver/b"}},
		{"the last label withdrawn", nil},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			for _, label := range tc.labels {
				builds.declare(label, imgDelivC2)
			}
			builds.serve()
			doc := p.fetched(gh)
			bound := doc["sets"].([]any)[0].(map[string]any)
			wantCommit := imgDelivC3
			wantSupersedes := []string{imgDelivC2}
			var wantSaid []imgDelivWordPair
			if len(tc.labels) > 0 {
				wantCommit = imgDelivC2
				wantSupersedes = []string{}
				shown := strings.Join(tc.labels, ", ")
				wantSaid = []imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, shown), imgDelivOwedNotice(imgDelivC2, shown, "")}
			}
			if bound["commit"] != wantCommit {
				t.Fatalf("commit = %v, want %s", bound["commit"], wantCommit)
			}
			imgDelivAssertJSONEqual(t, imgDelivDeliveryOf(t, bound)["supersedes"], wantSupersedes)
			if !slices.Equal(imgDelivSaid(doc), wantSaid) {
				t.Fatalf("said = %v, want %v", imgDelivSaid(doc), wantSaid)
			}
		})
	}
}

// 120. test_owed_commits_are_delivered_in_their_order_one_pass_each (Heavy, 1i)
func TestHeavyOwedCommitsAreDeliveredInTheirOrderOnePassEach(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	for _, pair := range []struct {
		run    int
		commit string
	}{{102, imgDelivC2}, {103, imgDelivC3}, {104, imgDelivC4}, {105, imgDelivC5}} {
		builds.qualify(pair.run, pair.commit)
	}
	builds.declare("deliver/first", imgDelivC2)
	builds.declare("deliver/second", imgDelivC4)
	builds.serve(imgDelivC5, imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
	passes := []struct {
		commit     string
		supersedes []string
		notices    []imgDelivWordPair
	}{
		{imgDelivC2, []string{}, []imgDelivWordPair{imgDelivWaits(imgDelivC5, imgDelivC2, "deliver/first"), imgDelivOwedNotice(imgDelivC2, "deliver/first", "")}},
		{imgDelivC4, []string{imgDelivC3}, []imgDelivWordPair{imgDelivWaits(imgDelivC5, imgDelivC4, "deliver/second"), imgDelivOwedNotice(imgDelivC4, "deliver/second", "")}},
		{imgDelivC5, []string{}, nil},
	}
	var delivered []string
	for _, pass := range passes {
		res, doc := p.fullPass(gh)
		if res.ExitCode != 0 {
			t.Fatalf("pass for %s failed: %s", pass.commit, res.Stderr)
		}
		imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + pass.commit})
		fetch := p.document("fetch")
		bound := fetch["sets"].([]any)[0].(map[string]any)
		imgDelivAssertJSONEqual(t, imgDelivDeliveryOf(t, bound)["supersedes"], pass.supersedes)
		if !slices.Equal(imgDelivSaid(fetch), pass.notices) {
			t.Fatalf("fetch said = %v, want %v", imgDelivSaid(fetch), pass.notices)
		}
		delivered = append(delivered, pass.commit)
		var mirroredCommits []string
		for _, c := range []string{imgDelivC2, imgDelivC3, imgDelivC4, imgDelivC5} {
			if _, ok := p.tag("ghcr.io", c+".delivery"); ok {
				mirroredCommits = append(mirroredCommits, c)
			}
		}
		if !slices.Equal(mirroredCommits, delivered) {
			t.Fatalf("mirrored = %v, want %v", mirroredCommits, delivered)
		}
		p.freshPass()
	}
}

// 121. test_each_builder_reads_one_complete_declaration_before_it_binds (Heavy, 36i)
func TestHeavyEachBuilderReadsOneCompleteDeclarationBeforeItBinds(t *testing.T) {
	t.Parallel()
	type declCase struct {
		name     string
		response func(testing.TB) imgDelivHTTPResponse
		outcome  string
		expected string
	}
	cases := []declCase{
		{"an empty answer", func(testing.TB) imgDelivHTTPResponse { return imgDelivHTTPResponse{status: 200, body: []byte("[]")} }, "binds", imgDelivC3},
		{"a tag", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/a", "commit", imgDelivC2}))}
		}, "binds", imgDelivC2},
		{"a nested label", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/team/a", "commit", imgDelivC2}))}
		}, "binds", imgDelivC2},
		{"an adjacent namespace", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliverable/a", "commit", imgDelivC2}))}
		}, "binds", imgDelivC3},
		{"a 404", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 404, body: []byte(`{"message":"Not Found"}`)}
		}, "stops", "GitHub answered 404 for {path}: nothing changed this pass"},
		{"a 409", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 409, body: []byte(`{"message":"Git Repository is empty."}`)}
		}, "stops", "GitHub answered 409 for {path}: nothing changed this pass"},
		{"an object", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})[0])}
		}, "stops", imgDelivUnreadable},
		{"two JSON values", func(testing.TB) imgDelivHTTPResponse { return imgDelivHTTPResponse{status: 200, body: []byte("[] []")} }, "stops", imgDelivUnreadable},
		{"a ref that is not a string", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, []any{map[string]any{"ref": 7, "object": map[string]any{"type": "commit", "sha": imgDelivC2}}})}
		}, "stops", imgDelivUnreadable},
		{"an object ID that is not forty hex", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/a", "commit", imgDelivC2[:39]}))}
		}, "stops", imgDelivUnreadable},
		{"an object ID with a trailing line break", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/a", "commit", imgDelivC2 + "\n"}))}
		}, "stops", imgDelivUnreadable},
		{"an invalid full ref outside the selected namespace", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliverable/.hidden", "commit", imgDelivC2}))}
		}, "stops", imgDelivUnreadable},
		{"an object of no Git type", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/a", "gift", imgDelivC2}))}
		}, "stops", imgDelivUnreadable},
		{"one ref twice", func(t testing.TB) imgDelivHTTPResponse {
			r := imgDelivRefs(imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, append(r, r...))}
		}, "stops", imgDelivUnreadable},
		{"a repeated field", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: []byte(fmt.Sprintf(`[{"ref":"refs/tags/deliver/a","ref":"refs/tags/deliver/b","object":{"type":"commit","sha":"%s"}}]`, imgDelivC2))}
		}, "stops", imgDelivUnreadable},
		{"one object of two types", func(t testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(
				imgDelivRefSpec{"deliver/a", "commit", imgDelivC2},
				imgDelivRefSpec{"deliver/b", "tag", imgDelivC2},
			))}
		}, "stops", imgDelivTypeConflict("keroack/b", imgDelivC2, "{path}", "commit, tag")},
	}
	for _, suffix := range []string{"", "a..b", "a.lock/b", "a//b", "a.", "a\nforged", "a\x00", "a@{b", "a:b", `a\b`, "a b", "a[b"} {
		suf := suffix
		cases = append(cases, declCase{
			name: fmt.Sprintf("an invalid ref with %q", suf),
			response: func(t testing.TB) imgDelivHTTPResponse {
				return imgDelivHTTPResponse{status: 200, body: imgDelivCompactJSONBytes(t, imgDelivRefs(imgDelivRefSpec{"deliver/" + suf, "commit", imgDelivC2}))}
			},
			outcome:  "stops",
			expected: imgDelivUnreadable,
		})
	}
	cases = append(cases,
		declCase{"a next page", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, headers: map[string]string{"Link": imgDelivLink}, body: []byte("[]")}
		}, "refuses", "200 with a next page"},
		declCase{"over its bound", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 200, body: append(append([]byte("["), bytes.Repeat([]byte(" "), 1048576)...), ']')}
		}, "refuses", "more bytes"},
		declCase{"a rate limit", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 429, body: []byte("<html>limited</html>")}
		}, "refuses", "429 (a rate limit)"},
		declCase{"a rate limit past the bound", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 429, headers: map[string]string{"retry-after": "60"}, body: bytes.Repeat([]byte(" "), 1048577)}
		}, "refuses", "429 (a rate limit)"},
		declCase{"a 403 rate limit", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 403, headers: map[string]string{"x-ratelimit-remaining": "0"}}
		}, "refuses", "403 (a rate limit)"},
		declCase{"a refused token", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 403, body: []byte(`{"message":"Forbidden"}`)}
		}, "stops", "GitHub refused the read token (403): nothing read, nothing changed"},
		declCase{"a refused token past the bound", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 403, body: bytes.Repeat([]byte(" "), 1048577)}
		}, "stops", "GitHub refused the read token (403): nothing read, nothing changed"},
		declCase{"an unexpected status past the bound", func(testing.TB) imgDelivHTTPResponse {
			return imgDelivHTTPResponse{status: 409, body: bytes.Repeat([]byte(" "), 1048577)}
		}, "stops", "GitHub answered 409 for {path}: nothing changed this pass"},
	)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivDeclarationBuilders(t, p, gh)
			resp := tc.response(t)
			path := "/repos/keroack/b" + imgDelivDeclarations
			gh.setRoute(path, resp)
			res := p.fetch(gh.url, nil)
			countReads := func() []int {
				ps := gh.paths()
				out := make([]int, 3)
				for i, b := range []string{"keroack/a", "keroack/b", "keroack/c"} {
					target := fmt.Sprintf("/repos/%s%s", b, imgDelivDeclarations)
					for _, x := range ps {
						if x == target {
							out[i]++
						}
					}
				}
				return out
			}
			reads := countReads()
			if tc.outcome == "stops" {
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				lines := imgDelivSplitLines(res.Stderr)
				want := strings.ReplaceAll(tc.expected, "{path}", path)
				if len(lines) == 0 || lines[len(lines)-1] != want {
					t.Fatalf("last stderr line = %q, want %q", res.Stderr, want)
				}
				if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
					t.Fatalf("expected no fetch.json")
				}
				if !slices.Equal(reads, []int{1, 1, 0}) {
					t.Fatalf("reads = %v, want [1 1 0]", reads)
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("fetch failed: %s", res.Stderr)
			}
			doc := p.document("fetch")
			bound := map[string]string{}
			for _, item := range doc["sets"].([]any) {
				m := item.(map[string]any)
				bound[m["builder"].(string)] = m["commit"].(string)
			}
			wantBound := map[string]string{"keroack/a": imgDelivC3, "keroack/c": imgDelivC3}
			if tc.outcome == "binds" {
				wantBound["keroack/b"] = tc.expected
			}
			imgDelivAssertJSONEqual(t, bound, wantBound)
			if tc.outcome == "refuses" {
				refusals := map[string]string{
					"200 with a next page": imgDelivIncomplete("keroack/b", tc.expected, path),
					"more bytes":           imgDelivIncomplete("keroack/b", "more bytes than its bound", path),
					"429 (a rate limit)":   imgDelivF17("keroack/b", tc.expected, path),
					"403 (a rate limit)":   imgDelivF17("keroack/b", tc.expected, path),
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{
					map[string]any{"kind": "refused", "set": nil, "text": refusals[tc.expected]},
				})
			} else {
				var label string
				if tc.expected == imgDelivC2 {
					arr := imgDelivParseJSON(t, resp.body).([]any)
					label = strings.TrimPrefix(arr[0].(map[string]any)["ref"].(string), "refs/tags/")
				}
				var wantSaid []imgDelivWordPair
				if label != "" {
					wantSaid = []imgDelivWordPair{
						imgDelivWaits(imgDelivC3, imgDelivC2, label, "keroack/b"),
						imgDelivOwedNotice(imgDelivC2, label, "", "keroack/b"),
					}
				}
				if !slices.Equal(imgDelivSaid(doc), wantSaid) {
					t.Fatalf("said = %v, want %v", imgDelivSaid(doc), wantSaid)
				}
			}
			if !slices.Equal(reads, []int{1, 1, 1}) {
				t.Fatalf("reads = %v, want [1 1 1]", reads)
			}
			calls := p.curlCalls()
			var bCalls []map[string]any
			for _, c := range calls {
				args := c["arguments"].([]any)
				u := args[len(args)-1].(string)
				paged := strings.HasSuffix(u, imgDelivDeclarations) || strings.Contains(u, "head_sha=")
				wantNL := 2
				if paged {
					wantNL = 3
				}
				if strings.Count(c["writeout"].(string), "\n") != wantNL {
					t.Fatalf("writeout newline count mismatch for %s: %q", u, c["writeout"])
				}
				if u == gh.url+path {
					bCalls = append(bCalls, c)
				}
			}
			if len(bCalls) != 1 {
				t.Fatalf("expected 1 call for %s, got %d", path, len(bCalls))
			}
			wantWO := fmt.Sprintf("%d\n%s\n%s\n%s", resp.status, resp.headers["x-ratelimit-remaining"], resp.headers["retry-after"], resp.headers["Link"])
			if bCalls[0]["writeout"] != wantWO {
				t.Fatalf("writeout = %q, want %q", bCalls[0]["writeout"], wantWO)
			}
			if tc.name == "a rate limit past the bound" && imgDelivAsInt(bCalls[0]["code"]) != 63 {
				t.Fatalf("expected curl code 63, got %v", bCalls[0]["code"])
			}
		})
	}
}

// 122. test_every_object_type_agrees_before_binding (Heavy, 5i)
func TestHeavyEveryObjectTypeAgreesBeforeBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"direct", "annotations", "side row", "side row reversed", "named second parent"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builders := imgDelivDeclarationBuilders(t, p, gh)
			builder := "keroack/b"
			base := "/repos/" + builder
			b := builders[builder]
			b.qualify(304, imgDelivC4)
			b.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			sha, types := imgDelivX[0], "commit, tree"
			path := base + imgDelivDeclarations
			var tags []string
			entries := []imgDelivRefSpec{{"deliver/a", "tree", sha}}
			switch tc {
			case "direct":
				sha, types = imgDelivC2, "commit, tag"
				entries = []imgDelivRefSpec{{"deliver/a", "commit", sha}, {"deliver/b", "tag", imgDelivT1}}
				path = fmt.Sprintf("%s/git/tags/%s", base, imgDelivT1)
				tags = []string{path}
				imgDelivAnswer(gh, path, map[string]any{"sha": imgDelivT1, "object": map[string]any{"type": "tag", "sha": sha}})
				imgDelivAnswer(gh, fmt.Sprintf("%s/git/tags/%s", base, sha), map[string]any{"sha": sha, "object": map[string]any{"type": "tree", "sha": imgDelivX[0]}})
			case "annotations":
				types = "blob, tree"
				entries = []imgDelivRefSpec{{"deliver/a", "tag", imgDelivT1}, {"deliver/b", "tag", imgDelivT2}}
				tags = []string{fmt.Sprintf("%s/git/tags/%s", base, imgDelivT1), fmt.Sprintf("%s/git/tags/%s", base, imgDelivT2)}
				path = tags[1]
				imgDelivAnswer(gh, tags[0], map[string]any{"sha": imgDelivT1, "object": map[string]any{"type": "tree", "sha": sha}})
				imgDelivAnswer(gh, tags[1], map[string]any{"sha": imgDelivT2, "object": map[string]any{"type": "blob", "sha": sha}})
			case "side row", "side row reversed":
				entries = append(entries, imgDelivRefSpec{"deliver/b", "commit", imgDelivC2})
				if tc == "side row reversed" {
					slices.Reverse(entries)
				}
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{mirror: map[string]map[string]any{"b-service": {sha + ".delivery": imgDelivAnother}}})
				page := base + "/commits"
				imgDelivAnswer(gh, page, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}))
				path = fmt.Sprintf("%s?sha=%s&per_page=100", page, imgDelivC2)
				imgDelivAnswer(gh, path, imgDelivHistory([]string{imgDelivC2, imgDelivC1}, []string{imgDelivC1}, []string{sha}))
			default:
				imgDelivAnswer(gh, base+"/commits", imgDelivHistory([]string{imgDelivC4, imgDelivC3, sha}, []string{imgDelivC3, imgDelivC2}, []string{imgDelivC2, imgDelivC1}, []string{imgDelivC1}))
			}
			imgDelivAnswer(gh, base+imgDelivDeclarations, imgDelivRefs(entries...))

			res := p.fetch(gh.url, nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			wantStderr := []string{imgDelivTypeConflict(builder, sha, path, types)}
			if !slices.Equal(imgDelivSplitLines(res.Stderr), wantStderr) {
				t.Fatalf("stderr = %v, want %v", imgDelivSplitLines(res.Stderr), wantStderr)
			}
			if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
				t.Fatalf("expected no fetch.json")
			}
			paths := gh.paths()
			reads := make([]int, 3)
			for i, bName := range []string{"keroack/a", "keroack/b", "keroack/c"} {
				target := fmt.Sprintf("/repos/%s%s", bName, imgDelivDeclarations)
				for _, pt := range paths {
					if pt == target {
						reads[i]++
					}
				}
			}
			if !slices.Equal(reads, []int{1, 1, 0}) {
				t.Fatalf("reads = %v, want [1 1 0]", reads)
			}
			for _, pt := range paths {
				if strings.HasPrefix(pt, "/repos/keroack/c/") {
					t.Fatalf("unexpected request to keroack/c: %s", pt)
				}
			}
			for _, r := range gh.snapshotRequests() {
				if strings.HasPrefix(r.path, base) && (strings.HasPrefix(r.path, base+"/contents/") || strings.Contains(r.query, "head_sha=")) {
					t.Fatalf("unexpected post-placement request: %v", r)
				}
			}
			var gotTags []string
			for _, pt := range paths {
				if strings.HasPrefix(pt, base+"/git/tags/") {
					gotTags = append(gotTags, pt)
				}
			}
			if !slices.Equal(gotTags, tags) {
				t.Fatalf("tag reads = %v, want %v", gotTags, tags)
			}
		})
	}
}

// 123. test_fetch_places_each_declaration_by_first_parents_from_the_head (Heavy, 24i)
func TestHeavyFetchPlacesEachDeclarationByFirstParentsFromTheHead(t *testing.T) {
	t.Parallel()
	merged := imgDelivHistory([]string{imgDelivC4, imgDelivC3, imgDelivC9}, []string{imgDelivC9, imgDelivC8}, []string{imgDelivC8}, []string{imgDelivC3, imgDelivC2})
	rooted := imgDelivHistory([]string{imgDelivC2, imgDelivC1}, []string{imgDelivC1, imgDelivC0}, []string{imgDelivC0})
	continuedHistory := func(t testing.TB, gh *imgDelivGitHub) {
		path := imgDelivAnchored(imgDelivC2)
		gh.setRoute(path, imgDelivHTTPResponse{
			status:  200,
			headers: map[string]string{"Link": fmt.Sprintf(`<%s%s&page=2>; rel="next"`, gh.url, path)},
			body:    imgDelivCompactJSONBytes(t, rooted),
		})
	}
	mirroredThree := func(t testing.TB, p *imgDelivPublisher) {
		m := imgDelivMapMerge(imgDelivDelivered(), imgDelivThree())
		imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
			harbor: map[string]map[string]any{imgDelivName: m},
			mirror: map[string]map[string]any{imgDelivName: m},
		})
	}
	onlyCommit := func(t testing.TB, gh *imgDelivGitHub, commit string) {
		resp, _ := gh.getRoute(imgDelivRuns)
		runs := imgDelivParseJSONMap(t, resp.body)["workflow_runs"].([]any)
		var kept []any
		for _, item := range runs {
			if item.(map[string]any)["head_sha"] == commit {
				kept = append(kept, item)
			}
		}
		imgDelivAnswer(gh, imgDelivRuns, map[string]any{"total_count": len(kept), "workflow_runs": kept})
	}
	missingAt := func(gh *imgDelivGitHub, path string) {
		gh.setRoute(path, imgDelivHTTPResponse{status: 404, body: []byte(`{"message":"Not Found"}`)})
	}
	answeredAt := func(gh *imgDelivGitHub, path string, status int) {
		gh.setRoute(path, imgDelivHTTPResponse{status: status, body: []byte(`{"message":"No commit found"}`)})
	}

	type placementCase struct {
		name    string
		setup   func(testing.TB, *imgDelivGitHub, *imgDelivPublisher)
		outcome string
		stop    string
		commits []string
		words   []imgDelivWordPair
		anchors []string
		tagIDs  []string
	}
	cases := []placementCase{
		{
			name: "an owed commit past a page a merge filled",
			setup: func(t testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})
				imgDelivAnswer(g, imgDelivPage, merged)
				continuedHistory(t, g)
			},
			outcome: "binds", commits: []string{imgDelivC2},
			words:   []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")},
			anchors: []string{imgDelivC4, imgDelivC2},
		},
		{
			name: "a side commit the first page lists",
			setup: func(t testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC9})
				imgDelivAnswer(g, imgDelivPage, merged)
				continuedHistory(t, g)
			},
			outcome: "binds", commits: []string{imgDelivC4},
			words:   []imgDelivWordPair{imgDelivOutside("commit", imgDelivC9, "deliver/a", imgDelivC4)},
			anchors: []string{imgDelivC4, imgDelivC2},
		},
		{
			name: "an older candidate only the further page reaches",
			setup: func(t testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC9})
				imgDelivAnswer(g, imgDelivPage, merged)
				imgDelivAnswer(g, imgDelivAnchored(imgDelivC2), rooted)
				onlyCommit(t, g, imgDelivC2)
			},
			outcome: "binds", commits: nil,
			words:   []imgDelivWordPair{imgDelivOutside("commit", imgDelivC9, "deliver/a", imgDelivC4)},
			anchors: []string{imgDelivC4, imgDelivC2},
		},
		{
			name: "a commit behind a mirrored one",
			setup: func(t testing.TB, g *imgDelivGitHub, p *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})
				mirroredThree(t, p)
			},
			outcome: "binds", commits: []string{imgDelivC4},
			words:   []imgDelivWordPair{imgDelivLate(imgDelivC2, "deliver/a", imgDelivC3)},
			anchors: []string{imgDelivC4},
		},
		{
			name: "a commit behind a mirrored one on a continued page",
			setup: func(t testing.TB, g *imgDelivGitHub, p *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})
				mirroredThree(t, p)
				imgDelivAnswer(g, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}))
				continuedHistory(t, g)
			},
			outcome: "binds", commits: []string{imgDelivC4},
			words:   []imgDelivWordPair{imgDelivLate(imgDelivC2, "deliver/a", imgDelivC3)},
			anchors: []string{imgDelivC4, imgDelivC2},
		},
		{
			name: "an anchor its page lacks",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC9})
				imgDelivAnswer(g, imgDelivPage, merged)
				imgDelivAnswer(g, imgDelivAnchored(imgDelivC2), imgDelivHistory([]string{imgDelivC1, imgDelivC0}, []string{imgDelivC0}))
			},
			outcome: "stops", stop: strings.ReplaceAll(imgDelivUnreadable, "{path}", imgDelivAnchored(imgDelivC2)),
		},
		{
			name: "a parent another page contradicts",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC9})
				imgDelivAnswer(g, imgDelivPage, merged)
				imgDelivAnswer(g, imgDelivAnchored(imgDelivC2), imgDelivHistory([]string{imgDelivC2, imgDelivC1}, []string{imgDelivC1}, []string{imgDelivC3, imgDelivC1}))
			},
			outcome: "stops", stop: strings.ReplaceAll(imgDelivUnreadable, "{path}", imgDelivAnchored(imgDelivC2)),
		},
		{
			name: "two rows for one commit",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})
				imgDelivAnswer(g, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}, []string{imgDelivC2, imgDelivC1}, []string{imgDelivC1}, []string{imgDelivC3, imgDelivC1}))
			},
			outcome: "stops", stop: strings.ReplaceAll(imgDelivUnreadable, "{path}", imgDelivAnchored(imgDelivC4)),
		},
		{
			name: "a repeated parents field",
			setup: func(t testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				raw := string(imgDelivCompactJSONBytes(t, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}, []string{imgDelivC2, imgDelivC1}, []string{imgDelivC1})))
				imgDelivAnswer(g, imgDelivPage, []byte(strings.Replace(raw, `"parents"`, `"parents": [], "parents"`, 1)))
			},
			outcome: "stops", stop: strings.ReplaceAll(imgDelivUnreadable, "{path}", imgDelivAnchored(imgDelivC4)),
		},
		{
			name: "a cycle of first parents",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivAnswer(g, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}, []string{imgDelivC2, imgDelivC3}))
			},
			outcome: "stops", stop: fmt.Sprintf("GitHub answered first parents of %s from %s that form a cycle: nothing changed this pass", imgDelivBuilder, imgDelivC4),
		},
		{
			name: "the allowance spent",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC9})
				imgDelivAnswer(g, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivX[0]}))
				for n := range 9 {
					imgDelivAnswer(g, imgDelivAnchored(imgDelivX[n]), imgDelivHistory([]string{imgDelivX[n], imgDelivX[n+1]}))
				}
			},
			outcome: "binds", commits: nil,
			words:   []imgDelivWordPair{imgDelivUnresolved("deliver/a", "the bound of 8 further reads", imgDelivC4, imgDelivX[7])},
			anchors: append([]string{imgDelivC4}, imgDelivX[:8]...),
		},
		{
			name: "seven tags past a page GitHub does not hold",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				var specs []imgDelivRefSpec
				for n := 1; n <= 7; n++ {
					specs = append(specs, imgDelivRefSpec{fmt.Sprintf("deliver/t%d", n), "commit", imgDelivX[n]})
				}
				imgDelivDeclared(g, specs...)
				imgDelivAnswer(g, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivX[0]}))
				missingAt(g, imgDelivAnchored(imgDelivX[0]))
			},
			outcome: "binds", commits: nil,
			words:   []imgDelivWordPair{imgDelivUnresolved("deliver/t1, deliver/t2, deliver/t3, deliver/t4, deliver/t5, 2 more", "GitHub's 404 for "+imgDelivAnchored(imgDelivX[0]), imgDelivC4, imgDelivC3)},
			anchors: []string{imgDelivC4, imgDelivX[0]},
		},
		{
			name: "a further page answered 422",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "commit", imgDelivC9})
				imgDelivAnswer(g, imgDelivPage, merged)
				answeredAt(g, imgDelivAnchored(imgDelivC2), 422)
			},
			outcome: "stops", stop: fmt.Sprintf("GitHub answered 422 for %s: nothing changed this pass", imgDelivAnchored(imgDelivC2)),
		},
		{
			name: "an annotated tag",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT1, "commit", imgDelivC2)
			},
			outcome: "binds", commits: []string{imgDelivC2},
			words:   []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1},
		},
		{
			name: "a nested annotation",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT1, "tag", imgDelivT2)
				imgDelivTagObject(g, imgDelivT2, "commit", imgDelivC2)
			},
			outcome: "binds", commits: []string{imgDelivC2},
			words:   []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1, imgDelivT2},
		},
		{
			name: "an annotated tag of the mirrored commit",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT1, "commit", imgDelivC1)
			},
			outcome: "binds", commits: []string{imgDelivC4},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1},
		},
		{
			name: "an annotated tree",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT1, "tree", imgDelivTree)
			},
			outcome: "binds", commits: []string{imgDelivC4},
			words:   []imgDelivWordPair{imgDelivOutside("tree", imgDelivTree, "deliver/a", imgDelivC4)},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1},
		},
		{
			name: "an annotated tree beside a first page a merge filled",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT1, "tree", imgDelivTree)
				imgDelivAnswer(g, imgDelivPage, merged)
				imgDelivAnswer(g, imgDelivAnchored(imgDelivC2), rooted)
			},
			outcome: "binds", commits: []string{imgDelivC4},
			words:   []imgDelivWordPair{imgDelivOutside("tree", imgDelivTree, "deliver/a", imgDelivC4)},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1},
		},
		{
			name: "a tag on a blob beside more history than the bound reads",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "blob", imgDelivBlob})
				imgDelivAnswer(g, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivX[0]}))
				for n := range 9 {
					imgDelivAnswer(g, imgDelivAnchored(imgDelivX[n]), imgDelivHistory([]string{imgDelivX[n], imgDelivX[n+1]}))
				}
			},
			outcome: "binds", commits: []string{imgDelivC4},
			words:   []imgDelivWordPair{imgDelivOutside("blob", imgDelivBlob, "deliver/a", imgDelivC4)},
			anchors: []string{imgDelivC4},
		},
		{
			name: "a tag object GitHub does not hold",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
			},
			outcome: "binds", commits: nil,
			words:   []imgDelivWordPair{imgDelivUnresolved("deliver/a", fmt.Sprintf("GitHub's 404 for /repos/%s/git/tags/%s", imgDelivBuilder, imgDelivT1), imgDelivC4, imgDelivC1)},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1},
		},
		{
			name: "a cycle of tag objects",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT1, "tag", imgDelivT2)
				imgDelivTagObject(g, imgDelivT2, "tag", imgDelivT1)
			},
			outcome: "binds", commits: nil,
			words:   []imgDelivWordPair{imgDelivUnresolved("deliver/a", "a cycle of tag objects at "+imgDelivT1, imgDelivC4, imgDelivC1)},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1, imgDelivT2},
		},
		{
			name: "a tag object two declarations reach, the direct one first",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1}, imgDelivRefSpec{"deliver/b", "tag", imgDelivT3})
				imgDelivTagObject(g, imgDelivT1, "commit", imgDelivC2)
				imgDelivTagObject(g, imgDelivT3, "tag", imgDelivT1)
			},
			outcome: "binds", commits: []string{imgDelivC2},
			words:   []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a, deliver/b"), imgDelivOwedNotice(imgDelivC2, "deliver/a, deliver/b", "")},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT1, imgDelivT3},
		},
		{
			name: "a tag object two declarations reach, the nested one first",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT3}, imgDelivRefSpec{"deliver/b", "tag", imgDelivT1})
				imgDelivTagObject(g, imgDelivT3, "tag", imgDelivT1)
				imgDelivTagObject(g, imgDelivT1, "commit", imgDelivC2)
			},
			outcome: "binds", commits: []string{imgDelivC2},
			words:   []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a, deliver/b"), imgDelivOwedNotice(imgDelivC2, "deliver/a, deliver/b", "")},
			anchors: []string{imgDelivC4}, tagIDs: []string{imgDelivT3, imgDelivT1},
		},
		{
			name: "a tag object of another ID",
			setup: func(_ testing.TB, g *imgDelivGitHub, _ *imgDelivPublisher) {
				imgDelivDeclared(g, imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
				imgDelivAnswer(g, fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, imgDelivT1), map[string]any{
					"sha": imgDelivT2, "object": map[string]any{"type": "commit", "sha": imgDelivC2, "url": "u"},
				})
			},
			outcome: "stops", stop: strings.ReplaceAll(imgDelivUnreadable, "{path}", fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, imgDelivT1)),
			tagIDs: []string{imgDelivT1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			for _, pair := range []struct {
				run    int
				commit string
			}{{102, imgDelivC2}, {103, imgDelivC3}, {104, imgDelivC4}} {
				builds.qualify(pair.run, pair.commit)
			}
			builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			tc.setup(t, gh, p)
			res := p.fetch(gh.url, nil)
			var gotTagPaths []string
			for _, pt := range gh.paths() {
				if strings.Contains(pt, "/git/tags/") {
					gotTagPaths = append(gotTagPaths, pt)
				}
			}
			var wantTagPaths []string
			for _, sha := range tc.tagIDs {
				wantTagPaths = append(wantTagPaths, fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, sha))
			}
			if !slices.Equal(gotTagPaths, wantTagPaths) {
				t.Fatalf("tag paths = %v, want %v", gotTagPaths, wantTagPaths)
			}
			if tc.outcome == "stops" {
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				lines := imgDelivSplitLines(res.Stderr)
				if len(lines) == 0 || lines[len(lines)-1] != tc.stop {
					t.Fatalf("last stderr line = %q, want %q", res.Stderr, tc.stop)
				}
				if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
					t.Fatalf("expected no fetch.json")
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("fetch failed: %s", res.Stderr)
			}
			doc := p.document("fetch")
			var gotCommits []string
			for _, item := range doc["sets"].([]any) {
				gotCommits = append(gotCommits, item.(map[string]any)["commit"].(string))
			}
			if !slices.Equal(gotCommits, tc.commits) {
				t.Fatalf("commits = %v, want %v", gotCommits, tc.commits)
			}
			if !slices.Equal(imgDelivSaid(doc), tc.words) {
				t.Fatalf("said:\ngot:  %v\nwant: %v", imgDelivSaid(doc), tc.words)
			}
			var gotAnchors []string
			for _, r := range gh.snapshotRequests() {
				if r.path == imgDelivPage {
					gotAnchors = append(gotAnchors, r.query)
				}
			}
			wantAnchors := make([]string, len(tc.anchors))
			for i, a := range tc.anchors {
				wantAnchors[i] = fmt.Sprintf("sha=%s&per_page=100", a)
			}
			if !slices.Equal(gotAnchors, wantAnchors) {
				t.Fatalf("anchors = %v, want %v", gotAnchors, wantAnchors)
			}
		})
	}
}

// 124. test_tag_placement_uses_only_the_ref_and_typed_object_ids (Heavy, 3i)
func TestHeavyTagPlacementUsesOnlyTheRefAndTypedObjectIds(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"ref via", "ref label", "tag label"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(104, imgDelivC4)
			builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			namespace := fmt.Sprintf("/repos/%s%s", imgDelivBuilder, imgDelivDeclarations)
			tag := fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, imgDelivT1)
			decls := imgDelivRefs(imgDelivRefSpec{"deliver/a", "tag", imgDelivT1})
			switch field {
			case "ref via":
				obj := decls[0]["object"].(map[string]any)
				obj["via"] = []string{imgDelivT1}
				obj["label"] = "forged"
			case "ref label":
				decls[0]["object"].(map[string]any)["label"] = "forged"
			}
			imgDelivAnswer(gh, namespace, decls)
			imgDelivTagObject(gh, imgDelivT1, "commit", imgDelivC2)
			if field == "tag label" {
				resp, _ := gh.getRoute(tag)
				reply := imgDelivParseJSONMap(t, resp.body)
				reply["object"].(map[string]any)["label"] = "forged"
				imgDelivAnswer(gh, tag, reply)
			}
			doc := p.fetched(gh)
			var tagPaths []string
			for _, pt := range gh.paths() {
				if strings.Contains(pt, "/git/tags/") {
					tagPaths = append(tagPaths, pt)
				}
			}
			if !slices.Equal(tagPaths, []string{tag}) {
				t.Fatalf("tag paths = %v, want [%s]", tagPaths, tag)
			}
			sets := doc["sets"].([]any)
			if len(sets) != 1 || sets[0].(map[string]any)["commit"] != imgDelivC2 {
				t.Fatalf("expected C2 bound, got %v", sets)
			}
			want := []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")}
			if !slices.Equal(imgDelivSaid(doc), want) {
				t.Fatalf("said = %v, want %v", imgDelivSaid(doc), want)
			}
		})
	}
}

// 125. test_only_a_resolved_commit_can_use_exact_mirror_membership (Heavy, 5i)
func TestHeavyOnlyAResolvedCommitCanUseExactMirrorMembership(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"tree", "404", "cycle", "independent cycle", "inexact record tag"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(104, imgDelivC4)
			builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			tag := fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, imgDelivT1)
			last := imgDelivC1
			var tags []string
			var witness string
			var commits []string
			var wantWords []imgDelivWordPair
			switch tc {
			case "tree":
				imgDelivDeclared(gh, imgDelivRefSpec{"deliver/a", "tree", imgDelivTree})
				witness = imgDelivTree + ".delivery"
				commits = []string{imgDelivC4}
				wantWords = []imgDelivWordPair{imgDelivOutside("tree", imgDelivTree, "deliver/a", imgDelivC4)}
			case "inexact record tag":
				imgDelivDeclared(gh, imgDelivRefSpec{"deliver/a", "commit", imgDelivC2})
				witness = imgDelivC2 + ".delivery\n"
				commits = []string{imgDelivC2}
				wantWords = []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")}
			default:
				witness = imgDelivT1 + ".delivery"
				entries := []imgDelivRefSpec{{"deliver/a", "tag", imgDelivT1}}
				tags = []string{tag}
				var gap string
				if tc == "404" {
					gh.setRoute(tag, imgDelivHTTPResponse{status: 404, body: []byte(`{"message":"Not Found"}`)})
					gap = "GitHub's 404 for " + tag
				} else {
					imgDelivTagObject(gh, imgDelivT1, "tag", imgDelivT2)
					imgDelivTagObject(gh, imgDelivT2, "tag", imgDelivT1)
					tags = append(tags, fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, imgDelivT2))
					gap = "a cycle of tag objects at " + imgDelivT1
				}
				if tc == "independent cycle" {
					imgDelivAnswer(gh, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}))
					entries = append(entries, imgDelivRefSpec{"deliver/b", "commit", imgDelivC2})
					last = imgDelivC3
				}
				imgDelivDeclared(gh, entries...)
				wantWords = []imgDelivWordPair{imgDelivUnresolved("deliver/a", gap, imgDelivC4, last)}
			}
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				mirror: map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{witness: imgDelivAnother})},
			})
			doc := p.fetched(gh)
			var gotTags []string
			for _, pt := range gh.paths() {
				if strings.Contains(pt, "/git/tags/") {
					gotTags = append(gotTags, pt)
				}
			}
			if !slices.Equal(gotTags, tags) {
				t.Fatalf("tags = %v, want %v", gotTags, tags)
			}
			var pageQueries []string
			for _, r := range gh.snapshotRequests() {
				if r.path == imgDelivPage {
					pageQueries = append(pageQueries, r.query)
				}
			}
			if !slices.Equal(pageQueries, []string{fmt.Sprintf("sha=%s&per_page=100", imgDelivC4)}) {
				t.Fatalf("page queries = %v", pageQueries)
			}
			if !slices.Equal(imgDelivSaid(doc), wantWords) {
				t.Fatalf("said = %v, want %v", imgDelivSaid(doc), wantWords)
			}
			var gotCommits []string
			for _, item := range doc["sets"].([]any) {
				gotCommits = append(gotCommits, item.(map[string]any)["commit"].(string))
			}
			if !slices.Equal(gotCommits, commits) {
				t.Fatalf("commits = %v, want %v", gotCommits, commits)
			}
		})
	}
}

// 126. test_supplementary_reads_share_eight_requests (Heavy, 8i)
func TestHeavySupplementaryReadsShareEightRequests(t *testing.T) {
	t.Parallel()
	cases := []string{
		"cached suffix", "cycle", "fresh ninth", "eighth 404", "404 with independent tag",
		"nine tag objects", "seven tags and history", "eight tags then history",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(104, imgDelivC4)
			builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			tags := append([]string{imgDelivT1, imgDelivT2, imgDelivT3}, imgDelivX[:6]...)
			paths := make([]string, len(tags))
			for i, sha := range tags {
				paths[i] = fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, sha)
			}
			reads := slices.Clone(paths[:8])
			labels, last := "deliver/a", imgDelivC1
			entries := []imgDelivRefSpec{{"deliver/a", "tag", imgDelivT1}}
			gap := "the bound of 8 further reads"
			var notices, owed []imgDelivWordPair
			switch tc {
			case "nine tag objects", "seven tags and history", "eight tags then history":
				count := 9
				if tc == "seven tags and history" {
					count = 7
				} else if tc == "eight tags then history" {
					count = 8
				}
				for i := 0; i < count-1; i++ {
					imgDelivTagObject(gh, tags[i], "tag", tags[i+1])
				}
				imgDelivTagObject(gh, tags[count-1], "commit", imgDelivC2)
				if count < 9 {
					imgDelivAnswer(gh, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}))
					imgDelivAnswer(gh, imgDelivAnchored(imgDelivC2), imgDelivHistory([]string{imgDelivC2, imgDelivC1}))
					last = imgDelivC3
					if count == 7 {
						reads = append(slices.Clone(paths[:7]), imgDelivAnchored(imgDelivC2))
						gap = ""
					}
				}
			default:
				entries = append(entries, imgDelivRefSpec{"deliver/b", "tag", imgDelivT2})
				labels = "deliver/b"
				imgDelivTagObject(gh, imgDelivT1, "commit", imgDelivC2)
				for i := 1; i < 7; i++ {
					imgDelivTagObject(gh, tags[i], "tag", tags[i+1])
				}
				switch tc {
				case "cached suffix":
					imgDelivTagObject(gh, tags[7], "tag", imgDelivT1)
					gap, labels = "", "deliver/a, deliver/b"
				case "cycle":
					imgDelivTagObject(gh, tags[7], "tag", imgDelivT2)
					entries = append(entries, imgDelivRefSpec{"deliver/c", "commit", imgDelivC9})
					imgDelivAnswer(gh, imgDelivPage, imgDelivHistory([]string{imgDelivC4, imgDelivC3}, []string{imgDelivC3, imgDelivC2}))
					gap, last = "a cycle of tag objects at "+imgDelivT2, imgDelivC3
				case "fresh ninth":
					imgDelivTagObject(gh, tags[7], "tag", tags[8])
					owed = []imgDelivWordPair{imgDelivOwedNotice(imgDelivC2, "deliver/a", imgDelivNotBound)}
				default:
					gh.setRoute(paths[7], imgDelivHTTPResponse{status: 404, body: []byte(`{"message":"Not Found"}`)})
					gap = "GitHub's 404 for " + paths[7]
					owed = []imgDelivWordPair{imgDelivOwedNotice(imgDelivC2, "deliver/a", imgDelivNotBound)}
					if tc == "404 with independent tag" {
						entries = append(entries, imgDelivRefSpec{"deliver/c", "tag", tags[8]}, imgDelivRefSpec{"deliver/d", "tree", imgDelivTree})
						notices = []imgDelivWordPair{imgDelivOutside("tree", imgDelivTree, "deliver/d", imgDelivC4)}
					}
				}
			}
			imgDelivDeclared(gh, entries...)
			doc := p.fetched(gh)

			var gotReads []string
			for _, r := range gh.snapshotRequests() {
				if r.path == imgDelivPage || strings.Contains(r.path, "/git/tags/") {
					if r.query != "" {
						gotReads = append(gotReads, r.path+"?"+r.query)
					} else {
						gotReads = append(gotReads, r.path)
					}
				}
				if r.path == imgDelivDescriptorPath && r.query == "ref="+imgDelivC4 {
					t.Fatalf("unexpected C4 descriptor request")
				}
			}
			wantReads := append([]string{imgDelivAnchored(imgDelivC4)}, reads...)
			if !slices.Equal(gotReads, wantReads) {
				t.Fatalf("reads = %v, want %v", gotReads, wantReads)
			}
			var gotCommits []string
			for _, item := range doc["sets"].([]any) {
				gotCommits = append(gotCommits, item.(map[string]any)["commit"].(string))
			}
			var wantCommits []string
			var wantSaid []imgDelivWordPair
			if gap == "" {
				wantCommits = []string{imgDelivC2}
				wantSaid = []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, labels), imgDelivOwedNotice(imgDelivC2, labels, "")}
			} else {
				wantSaid = append(append(slices.Clone(notices), imgDelivUnresolved(labels, gap, imgDelivC4, last)), owed...)
			}
			if !slices.Equal(gotCommits, wantCommits) {
				t.Fatalf("commits = %v, want %v", gotCommits, wantCommits)
			}
			if !slices.Equal(imgDelivSaid(doc), wantSaid) {
				t.Fatalf("said:\ngot:  %v\nwant: %v", imgDelivSaid(doc), wantSaid)
			}
		})
	}
}

// 127. test_supplementary_metadata_status_and_continuation (Heavy, 10i)
func TestHeavySupplementaryMetadataStatusAndContinuation(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"oversized", "continued", "rate limit", "404", "refused token past the bound"} {
		for _, source := range []string{"tag", "history"} {
			t.Run(tc+"/"+source, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				imgDelivDeclarationBuilders(t, p, gh)
				builder := "keroack/b"
				base := "/repos/" + builder
				last := imgDelivC1
				var path string
				var body any
				if source == "tag" {
					imgDelivAnswer(gh, base+imgDelivDeclarations, imgDelivRefs(imgDelivRefSpec{"deliver/a", "tag", imgDelivT1}))
					path = fmt.Sprintf("%s/git/tags/%s", base, imgDelivT1)
					body = map[string]any{"sha": imgDelivT1, "object": map[string]any{"type": "commit", "sha": imgDelivC2}}
				} else {
					imgDelivAnswer(gh, base+imgDelivDeclarations, imgDelivRefs(imgDelivRefSpec{"deliver/a", "commit", imgDelivC2}))
					imgDelivAnswer(gh, base+"/commits", imgDelivHistory([]string{imgDelivC3, imgDelivC2}))
					path = fmt.Sprintf("%s/commits?sha=%s&per_page=100", base, imgDelivC2)
					body = imgDelivHistory([]string{imgDelivC2, imgDelivC1}, []string{imgDelivC1})
					last = imgDelivC3
				}
				encoded := imgDelivCompactJSONBytes(t, body)
				sep := "?"
				if source == "history" {
					sep = "&"
				}
				link := fmt.Sprintf(`<%s%s%spage=2>; rel="next"`, gh.url, path, sep)
				var reply imgDelivHTTPResponse
				var status string
				switch tc {
				case "oversized":
					reply, status = imgDelivHTTPResponse{status: 200, body: append(slices.Clone(encoded), bytes.Repeat([]byte(" "), 1048576)...)}, "more bytes than its bound"
				case "continued":
					reply, status = imgDelivHTTPResponse{status: 200, headers: map[string]string{"Link": link}, body: encoded}, "200 with a next page"
				case "rate limit":
					reply, status = imgDelivHTTPResponse{status: 429, body: bytes.Repeat([]byte(" "), 1048577)}, "429 (a rate limit)"
				case "404":
					reply, status = imgDelivHTTPResponse{status: 404}, "404"
				case "refused token past the bound":
					reply, status = imgDelivHTTPResponse{status: 403, body: bytes.Repeat([]byte(" "), 1048577)}, "403"
				}
				gh.setRoute(path, reply)
				res := p.fetch(gh.url, nil)
				ps := gh.paths()
				reads := make([]int, 3)
				for i, b := range []string{"keroack/a", "keroack/b", "keroack/c"} {
					target := fmt.Sprintf("/repos/%s%s", b, imgDelivDeclarations)
					for _, x := range ps {
						if x == target {
							reads[i]++
						}
					}
				}
				var matched []map[string]any
				for _, c := range p.curlCalls() {
					args := c["arguments"].([]any)
					if args[len(args)-1].(string) == gh.url+path {
						matched = append(matched, c)
					}
				}
				if len(matched) != 1 {
					t.Fatalf("expected 1 curl call for %s, got %d", path, len(matched))
				}
				if (tc == "oversized" || tc == "rate limit" || tc == "refused token past the bound") && imgDelivAsInt(matched[0]["code"]) != 63 {
					t.Fatalf("expected curl code 63, got %v", matched[0]["code"])
				}
				if tc == "refused token past the bound" {
					if res.ExitCode != 1 {
						t.Fatalf("expected exit 1, got %d", res.ExitCode)
					}
					lines := imgDelivSplitLines(res.Stderr)
					if len(lines) == 0 || lines[len(lines)-1] != "GitHub refused the read token (403): nothing read, nothing changed" {
						t.Fatalf("unexpected stderr: %s", res.Stderr)
					}
					if !slices.Equal(reads, []int{1, 1, 0}) {
						t.Fatalf("reads = %v, want [1 1 0]", reads)
					}
					if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
						t.Fatalf("expected no fetch.json")
					}
					return
				}
				if res.ExitCode != 0 {
					t.Fatalf("fetch failed: %s", res.Stderr)
				}
				doc := p.document("fetch")
				wantBound := [][2]string{{"keroack/a", imgDelivC3}, {"keroack/c", imgDelivC3}}
				var wantWords []imgDelivWordPair
				if tc == "continued" && source == "history" {
					wantBound = [][2]string{{"keroack/a", imgDelivC3}, {builder, imgDelivC2}, {"keroack/c", imgDelivC3}}
					wantWords = []imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a", builder), imgDelivOwedNotice(imgDelivC2, "deliver/a", "", builder)}
				} else if tc == "rate limit" {
					wantWords = []imgDelivWordPair{{kind: "refused", text: imgDelivF17(builder, status, path)}}
				} else {
					wantWords = []imgDelivWordPair{imgDelivUnresolved("deliver/a", fmt.Sprintf("GitHub's %s for %s", status, path), imgDelivC3, last, builder)}
				}
				var gotBound [][2]string
				for _, item := range doc["sets"].([]any) {
					m := item.(map[string]any)
					gotBound = append(gotBound, [2]string{m["builder"].(string), m["commit"].(string)})
				}
				if !slices.Equal(gotBound, wantBound) {
					t.Fatalf("bound = %v, want %v", gotBound, wantBound)
				}
				if !slices.Equal(imgDelivSaid(doc), wantWords) {
					t.Fatalf("said = %v, want %v", imgDelivSaid(doc), wantWords)
				}
				if !slices.Equal(reads, []int{1, 1, 1}) {
					t.Fatalf("reads = %v, want [1 1 1]", reads)
				}
			})
		}
	}
}

// 128. test_a_late_tag_is_refused_on_every_pass_beside_newer_deliveries (Heavy, 1i)
func TestHeavyALateTagIsRefusedOnEveryPassBesideNewerDeliveries(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.qualify(102, imgDelivC2)
	builds.qualify(103, imgDelivC3)
	builds.serve(imgDelivC3, imgDelivC2, imgDelivC1)
	_, firstDoc := p.fullPass(gh)
	imgDelivAssertJSONEqual(t, firstDoc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
	record, _ := p.tag("ghcr.io", imgDelivC3+".delivery")
	builds.qualify(104, imgDelivC4)
	builds.declare("deliver/a", imgDelivC2)
	builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
	for _, step := range []struct{ delivered, boundary string }{
		{imgDelivC4, imgDelivC3},
		{"", imgDelivC4},
	} {
		p.freshPass()
		res, doc := p.fullPass(gh)
		if res.ExitCode != 1 {
			t.Fatalf("expected exit 1, got %d", res.ExitCode)
		}
		delivCount := 0
		var wantDeliv []string
		if step.delivered != "" {
			delivCount = 1
			wantDeliv = []string{imgDelivBuilder + "@" + step.delivered}
		} else {
			wantDeliv = []string{}
		}
		if !strings.HasPrefix(res.Stdout, fmt.Sprintf("delivery of %s: %d delivered", imgDelivProject, delivCount)) {
			t.Fatalf("unexpected stdout: %q", res.Stdout)
		}
		imgDelivAssertJSONEqual(t, doc["delivered"], wantDeliv)
		fetch := p.document("fetch")
		var wordSets []string
		for _, item := range fetch["words"].([]any) {
			wordSets = append(wordSets, item.(map[string]any)["set"].(string))
		}
		if !slices.Equal(wordSets, []string{imgDelivBuilder + "@" + imgDelivC2}) {
			t.Fatalf("word sets = %v", wordSets)
		}
		if !slices.Equal(imgDelivSaid(fetch), []imgDelivWordPair{imgDelivLate(imgDelivC2, "deliver/a", step.boundary)}) {
			t.Fatalf("said = %v", imgDelivSaid(fetch))
		}
		for _, item := range fetch["sets"].([]any) {
			if item.(map[string]any)["commit"] == imgDelivC2 {
				t.Fatalf("late C2 was bound")
			}
		}
		if _, ok := p.tag("ghcr.io", imgDelivC2+".delivery"); ok {
			t.Fatalf("late C2 reached mirror")
		}
		if got, _ := p.tag("ghcr.io", imgDelivC3+".delivery"); got != record {
			t.Fatalf("C3 record changed")
		}
	}
}

// 129. test_both_binding_loops_end_at_the_oldest_owed_commit (Heavy, 1i)
func TestHeavyBothBindingLoopsEndAtTheOldestOwedCommit(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.qualify(100, imgDelivC0)
	builds.serve(imgDelivC0)
	_, firstDoc := p.fullPass(gh)
	imgDelivAssertJSONEqual(t, firstDoc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC0})
	for _, step := range []struct {
		run   int
		chain []string
	}{
		{101, []string{imgDelivC1, imgDelivC0}},
		{103, []string{imgDelivC3, imgDelivC2, imgDelivC1, imgDelivC0}},
	} {
		builds.qualify(step.run, step.chain[0])
		builds.serve(step.chain...)
		p.freshPass()
		if res := p.survey(nil); res.ExitCode != 0 {
			t.Fatalf("survey failed: %s", res.Stderr)
		}
		p.fetched(gh)
		p.imported()
	}
	builds.qualify(102, imgDelivC2)
	builds.qualify(104, imgDelivC4)
	builds.declare("deliver/a", imgDelivC2)
	builds.serve(imgDelivC5, imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1, imgDelivC0)
	p.freshPass()
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	doc := p.fetched(gh)
	var commits []string
	for _, item := range doc["sets"].([]any) {
		commits = append(commits, item.(map[string]any)["commit"].(string))
	}
	if !slices.Equal(commits, []string{imgDelivC1, imgDelivC2}) {
		t.Fatalf("commits = %v, want [C1 C2]", commits)
	}
	wantSaid := []imgDelivWordPair{imgDelivWaits(imgDelivC5, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")}
	if !slices.Equal(imgDelivSaid(doc), wantSaid) {
		t.Fatalf("said = %v, want %v", imgDelivSaid(doc), wantSaid)
	}
	p.imported()
	res, mirror := p.mirrored()
	if res.ExitCode != 0 {
		t.Fatalf("mirror failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, mirror["delivered"], []string{imgDelivBuilder + "@" + imgDelivC1, imgDelivBuilder + "@" + imgDelivC2})
	wantC3, _ := p.tag(imgDelivHarbor, imgDelivC3)
	if gotC3, _ := p.tag("ghcr.io", imgDelivC3); gotC3 != wantC3 {
		t.Fatalf("C3 generic mirror mismatch")
	}
	for _, c := range []string{imgDelivC3, imgDelivC4} {
		if _, ok := p.tag("ghcr.io", c+".delivery"); ok {
			t.Fatalf("newer record %s reached mirror", c)
		}
	}
}

// 130. test_an_owed_head_follows_its_mirrored_boundarys_sibling_rebind (Heavy, 1i)
func TestHeavyAnOwedHeadFollowsItsMirroredBoundarysSiblingRebind(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{
		targets: []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}},
	})
	builds.qualify(103, imgDelivC3)
	builds.serve()
	layers := imgDelivCandidateRecord(t, p, gh)
	tmp := t.TempDir()
	worker := imgDelivPulled(t, tmp, imgDelivWorker, layers)
	service := imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC3 + ".delivery": imgDelivPulled(t, tmp, imgDelivName, layers)["digest"]})
	harbor := map[string]map[string]any{imgDelivName: service, imgDelivWorker: {imgDelivC3 + ".delivery": worker["digest"]}}
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
		harbor:  harbor,
		mirror:  map[string]map[string]any{imgDelivName: service},
		records: []map[string]any{worker},
	})
	builds.qualify(104, imgDelivC4)
	builds.declare("deliver/a", imgDelivC4)
	builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
	doc := p.fetched(gh)
	sets := doc["sets"].([]any)
	var commits []string
	for _, item := range sets {
		commits = append(commits, item.(map[string]any)["commit"].(string))
	}
	if !slices.Equal(commits, []string{imgDelivC3, imgDelivC4}) {
		t.Fatalf("commits = %v, want [C3 C4]", commits)
	}
	if sets[0].(map[string]any)["record"].(map[string]any)["layout"] != worker["layout"] {
		t.Fatalf("expected worker layout for C3")
	}
	if !slices.Equal(imgDelivSaid(doc), []imgDelivWordPair{imgDelivOwedNotice(imgDelivC4, "deliver/a", "")}) {
		t.Fatalf("said = %v", imgDelivSaid(doc))
	}
}

// 131. test_the_owed_commits_runs_are_read_by_its_sha_for_each_workflow_of_its_row (Heavy, 15i)
func TestHeavyTheOwedCommitsRunsAreReadByItsSHAForEachWorkflowOfItsRow(t *testing.T) {
	t.Parallel()
	listing := func(b *imgDelivBuilds, workflow string, runs []map[string]any, query string, headers map[string]string, fields map[string]any) {
		wfName := workflow[strings.LastIndex(workflow, "/")+1:]
		path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs%s", imgDelivBuilder, wfName, query)
		if runs == nil {
			runs = []map[string]any{}
		}
		body := map[string]any{"total_count": len(runs), "workflow_runs": runs}
		for k, v := range fields {
			body[k] = v
		}
		b.github.setRoute(path, imgDelivHTTPResponse{status: 200, headers: headers, body: imgDelivCompactJSONBytes(b.t, body)})
	}
	exact := func(b *imgDelivBuilds, workflow string, runs []map[string]any, fields map[string]any) {
		listing(b, workflow, runs, imgDelivQuery, nil, fields)
	}
	of := func(b *imgDelivBuilds, workflow, commit string) map[string]any {
		for _, r := range b.runs[workflow] {
			if r["head_sha"] == commit {
				return imgDelivMapMerge(r, nil)
			}
		}
		b.t.Fatalf("no run of %s for %s", workflow, commit)
		return nil
	}
	limitedAt := func(b *imgDelivBuilds, path string) {
		b.github.setRoute(path, imgDelivHTTPResponse{status: 429, body: []byte("<html>a rate limit</html>")})
	}

	type boundTuple struct {
		buildRun   int
		checksRun  int
		hasChecks  bool
		artifactID int
	}
	type lookupCase struct {
		name    string
		form    string
		change  func(*imgDelivBuilds)
		bound   *boundTuple
		refusal string
	}
	cases := []lookupCase{
		{"a build run only the exact query lists", "none", func(b *imgDelivBuilds) {
			listing(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC3)}, "", nil, nil)
		}, &boundTuple{102, 0, false, 1020}, ""},
		{"a checks run only the exact query lists", "checks", func(b *imgDelivBuilds) {
			listing(b, imgDelivChecks, []map[string]any{of(b, imgDelivChecks, imgDelivC3)}, "", nil, nil)
		}, &boundTuple{102, 202, true, 1020}, ""},
		{"the current attempt's archive", "none", func(b *imgDelivBuilds) {
			b.addArtifact(102, 1029, imgDelivC2, imgDelivName+".oci.tar", b.archives[102], map[string]any{"created_at": b.github.stamp(600)})
			b.serve()
			listing(b, imgDelivBuild, []map[string]any{
				of(b, imgDelivBuild, imgDelivC3),
				imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"run_attempt": 1, "run_started_at": b.github.stamp(600)}),
			}, "", nil, nil)
			exact(b, imgDelivBuild, []map[string]any{imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"run_attempt": 2})}, nil)
		}, &boundTuple{102, 0, false, 1020}, ""},
		{"two runs, the earliest bound", "none", func(b *imgDelivBuilds) {
			b.build(112, imgDelivC2, imgDelivBuildOpts{})
			b.serve()
		}, &boundTuple{102, 0, false, 1020}, ""},
		{"a later attempt not yet finished", "none", func(b *imgDelivBuilds) {
			exact(b, imgDelivBuild, []map[string]any{imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"run_attempt": 2, "status": "in_progress", "conclusion": nil})}, nil)
		}, nil, ""},
		{"a run of another workflow path", "none", func(b *imgDelivBuilds) {
			listing(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC3)}, "", nil, nil)
			exact(b, imgDelivBuild, []map[string]any{imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"path": ".github/workflows/other.yaml"})}, nil)
		}, nil, imgDelivUnbound("path", ".github/workflows/other.yaml", imgDelivBuild, 102)},
		{"a count above the runs listed", "none", func(b *imgDelivBuilds) {
			exact(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC2)}, map[string]any{"total_count": 2})
		}, nil, imgDelivLookup(imgDelivBuild)},
		{"a count below the runs listed", "none", func(b *imgDelivBuilds) {
			exact(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC2), imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"id": 112})}, map[string]any{"total_count": 1})
		}, nil, imgDelivLookup(imgDelivBuild)},
		{"another commit's run", "none", func(b *imgDelivBuilds) {
			exact(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC2), imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC3), map[string]any{"id": 199})}, nil)
		}, nil, imgDelivLookup(imgDelivBuild)},
		{"a run the listing shows by another event", "none", func(b *imgDelivBuilds) {
			listing(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC3), imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"event": "pull_request"})}, "", nil, nil)
		}, &boundTuple{102, 0, false, 1020}, ""},
		{"one run twice", "none", func(b *imgDelivBuilds) {
			exact(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC2), of(b, imgDelivBuild, imgDelivC2)}, nil)
		}, nil, imgDelivLookup(imgDelivBuild)},
		{"a run the listing gives another commit", "none", func(b *imgDelivBuilds) {
			exact(b, imgDelivBuild, []map[string]any{imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"id": 103})}, nil)
		}, nil, imgDelivLookup(imgDelivBuild)},
		{"an attempt older than the listing's", "none", func(b *imgDelivBuilds) {
			listing(b, imgDelivBuild, []map[string]any{of(b, imgDelivBuild, imgDelivC3), imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"run_attempt": 3})}, "", nil, nil)
			exact(b, imgDelivBuild, []map[string]any{imgDelivMapMerge(of(b, imgDelivBuild, imgDelivC2), map[string]any{"run_attempt": 2})}, nil)
		}, nil, imgDelivLookup(imgDelivBuild)},
		{"a checks answer with a next page", "checks", func(b *imgDelivBuilds) {
			listing(b, imgDelivChecks, []map[string]any{of(b, imgDelivChecks, imgDelivC2)}, imgDelivQuery, map[string]string{"Link": imgDelivLink}, nil)
		}, nil, imgDelivLookup(imgDelivChecks)},
		{"a rate limit", "none", func(b *imgDelivBuilds) {
			limitedAt(b, imgDelivTargeted(imgDelivBuild))
		}, nil, imgDelivF17(imgDelivBuilder, "429 (a rate limit)", imgDelivTargeted(imgDelivBuild))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: tc.form})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.declare("deliver/a", imgDelivC2)
			builds.serve()
			tc.change(builds)
			doc := p.fetched(gh)
			refused := imgDelivWords(doc, "refused")
			if tc.bound == nil {
				imgDelivAssertJSONEqual(t, doc["sets"], []any{})
				if tc.refusal != "" {
					if !slices.Contains(refused, tc.refusal) {
						t.Fatalf("expected refusal %q in %v", tc.refusal, refused)
					}
				} else if len(refused) != 0 {
					t.Fatalf("expected no refusals, got %v", refused)
				}
			} else {
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["commit"] != imgDelivC2 {
					t.Fatalf("expected C2 bound, got %v", sets)
				}
				deliv := imgDelivDeliveryOf(t, sets[0].(map[string]any))
				qual := deliv["qualification"].(map[string]any)
				gotBuildRun := imgDelivAsInt(qual["build"].(map[string]any)["run"])
				gotChecksRun, hasChecks := 0, false
				if cq, ok := qual["checks"].(map[string]any); ok && cq != nil {
					gotChecksRun = imgDelivAsInt(cq["run"])
					hasChecks = true
				}
				gotArtID := imgDelivAsInt(deliv["images"].([]any)[0].(map[string]any)["artifact"].(map[string]any)["id"])
				if gotBuildRun != tc.bound.buildRun || hasChecks != tc.bound.hasChecks || gotChecksRun != tc.bound.checksRun || gotArtID != tc.bound.artifactID {
					t.Fatalf("got (%d, %v/%d, %d), want %+v", gotBuildRun, hasChecks, gotChecksRun, gotArtID, *tc.bound)
				}
				if len(refused) != 0 {
					t.Fatalf("expected no refusals, got %v", refused)
				}
			}
			var headSHAQueries []string
			for _, r := range gh.snapshotRequests() {
				if strings.HasSuffix(r.path, "/runs") && strings.Contains(r.query, "head_sha") {
					headSHAQueries = append(headSHAQueries, r.query)
				}
			}
			nWf := 1
			if tc.form == "checks" && tc.name != "a rate limit" {
				nWf = 2
			}
			wantQueries := make([]string, nWf)
			for i := range nWf {
				wantQueries[i] = strings.TrimPrefix(imgDelivQuery, "?")
			}
			if !slices.Equal(headSHAQueries, wantQueries) {
				t.Fatalf("head_sha queries = %v, want %v", headSHAQueries, wantQueries)
			}
		})
	}
}

// 132. test_labels_are_shown_as_bounded_single_line_data (Heavy, 1i)
func TestHeavyLabelsAreShownAsBoundedSingleLineData(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
	builds.qualify(102, imgDelivC2)
	builds.qualify(103, imgDelivC3)
	for _, label := range []string{
		"deliver/a/é",
		"deliver/" + strings.Repeat("b", 100),
		"deliver/c/λ",
		"deliver/100%",
		"deliver/d",
		"deliver/e",
		"deliver/f",
	} {
		builds.declare(label, imgDelivC2)
	}
	builds.serve()
	res := p.fetch(gh.url, nil)
	if res.ExitCode != 0 {
		t.Fatalf("fetch failed: %s", res.Stderr)
	}
	doc := p.document("fetch")
	shown := "deliver/100%25, deliver/a/%C3%A9, deliver/" + strings.Repeat("b", 53) + "..., deliver/c/%CE%BB, deliver/d, 2 more"
	wantSaid := []imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, shown), imgDelivOwedNotice(imgDelivC2, shown, "")}
	if !slices.Equal(imgDelivSaid(doc), wantSaid) {
		t.Fatalf("said = %v, want %v", imgDelivSaid(doc), wantSaid)
	}
	if !slices.Equal(imgDelivSplitLines(res.Stderr), imgDelivWords(doc, "")) {
		t.Fatalf("stderr lines != word texts")
	}
}

// 133. test_a_limit_before_the_owed_commit_names_it_and_keeps_every_completed_set (Heavy, 1i)
func TestHeavyALimitBeforeTheOwedCommitNamesItAndKeepsEveryCompletedSet(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	baseLines := p.tableLines(imgDelivTableOpts{})
	lines := append([]string(nil), baseLines[:len(baseLines)-1]...)
	mirrored := map[string]any{
		imgDelivC0:               "sha256:" + strings.Repeat("7", 64),
		imgDelivC0 + ".delivery": "sha256:" + strings.Repeat("8", 64),
	}
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
		harbor:  map[string]map[string]any{imgDelivName: imgDelivMapMerge(mirrored, map[string]any{imgDelivC1 + ".delivery": imgDelivAnother})},
		mirror:  map[string]map[string]any{imgDelivName: mirrored},
		records: []map[string]any{{"name": imgDelivName, "commit": imgDelivC1, "digest": imgDelivAnother, "layout": "/never-read"}},
	})
	tmp := t.TempDir()
	specs := []struct {
		runs    int
		builder string
	}{{300, "keroack/first"}, {100, imgDelivBuilder}, {500, "keroack/following"}}
	for _, sp := range specs {
		name := imgDelivName
		if sp.builder != imgDelivBuilder {
			name = strings.TrimPrefix(sp.builder, "keroack/") + "-service"
		}
		lines = append(lines, fmt.Sprintf("builder %s %s none workflow_dispatch %s", sp.builder, imgDelivBuild, name))
		dir := filepath.Join(tmp, name)
		builds := imgDelivNewBuilds(t, gh, dir, "none", []imgDelivTargetPair{{name, name}}, sp.builder, imgDelivBuild)
		if sp.builder == imgDelivBuilder {
			builds.qualify(101, imgDelivC1)
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.declare("deliver/a", imgDelivC2)
			builds.serve(imgDelivC3, imgDelivC2, imgDelivC1, imgDelivC0)
		} else {
			builds.qualify(sp.runs+3, imgDelivC3)
			builds.serve()
		}
	}
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	path := fmt.Sprintf("/repos/%s/actions/runs/101/artifacts", imgDelivBuilder)
	gh.setRoute(path, imgDelivHTTPResponse{status: 429, body: []byte("<html>a rate limit</html>")})
	doc := p.fetched(gh)
	var gotSets []string
	for _, item := range doc["sets"].([]any) {
		gotSets = append(gotSets, item.(map[string]any)["set"].(string))
	}
	if !slices.Equal(gotSets, []string{"keroack/first@" + imgDelivC3, "keroack/following@" + imgDelivC3}) {
		t.Fatalf("sets = %v", gotSets)
	}
	wantSaid := []imgDelivWordPair{
		imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"),
		{kind: "refused", text: imgDelivF17(imgDelivBuilder, "429 (a rate limit)", path+"?per_page=100")},
		imgDelivOwedNotice(imgDelivC2, "deliver/a", fmt.Sprintf("%s: GitHub's rate limit at %s?per_page=100 for %s@%s ended its builder's pass first", imgDelivNotBound, path, imgDelivBuilder, imgDelivC1)),
	}
	if !slices.Equal(imgDelivSaid(doc), wantSaid) {
		t.Fatalf("said:\ngot:  %v\nwant: %v", imgDelivSaid(doc), wantSaid)
	}
}

// 134. test_an_owed_set_left_behind_an_older_failure_is_named_with_its_labels (Heavy, 2i)
func TestHeavyAnOwedSetLeftBehindAnOlderFailureIsNamedWithItsLabels(t *testing.T) {
	t.Parallel()
	for _, failing := range []string{"import", "mirror"} {
		t.Run(failing, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPendingBeforeCandidate(t, p, gh)
			imgDelivDeclared(gh, imgDelivRefSpec{"deliver/a", "commit", imgDelivC3})
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			fetch := p.fetched(gh)
			var commits []string
			for _, item := range fetch["sets"].([]any) {
				commits = append(commits, item.(map[string]any)["commit"].(string))
			}
			if !slices.Equal(commits, []string{imgDelivC2, imgDelivC3}) {
				t.Fatalf("commits = %v, want [C2 C3]", commits)
			}
			if !slices.Equal(imgDelivSaid(fetch), []imgDelivWordPair{imgDelivOwedNotice(imgDelivC3, "deliver/a", "")}) {
				t.Fatalf("fetch said = %v", imgDelivSaid(fetch))
			}
			if failing == "import" {
				p.skopeoControl(map[string]any{
					"copy_failure_destination": nil,
					"inspect_failure":          fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC2),
				})
			}
			wantImports := []string{imgDelivBuilder + "@" + imgDelivC2, imgDelivBuilder + "@" + imgDelivC3}
			if failing == "import" {
				wantImports = []string{imgDelivBuilder + "@" + imgDelivC3}
			}
			imgDelivAssertJSONEqual(t, p.imported()["imported"], wantImports)
			res, doc := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			wantNotice := []string{fmt.Sprintf("%s@%s: left for the next pass behind %s@%s, which was not delivered", imgDelivBuilder, imgDelivC3, imgDelivBuilder, imgDelivC2)}
			if !slices.Equal(imgDelivWords(doc, "notice"), wantNotice) {
				t.Fatalf("notice = %v, want %v", imgDelivWords(doc, "notice"), wantNotice)
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no C3.delivery on mirror")
			}
		})
	}
}

// 135. test_an_owed_commit_not_bound_says_why_and_what_can_still_bind_it (Heavy, 13i)
func TestHeavyAnOwedCommitNotBoundSaysWhyAndWhatCanStillBindIt(t *testing.T) {
	t.Parallel()
	pendingC2 := func(t testing.TB, p *imgDelivPublisher) {
		imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
			harbor:  map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC2 + ".delivery": imgDelivAnother})},
			records: []map[string]any{{"name": imgDelivName, "commit": imgDelivC2, "digest": imgDelivAnother, "layout": "/never-read"}},
		})
	}
	setRow := func(t testing.TB, p *imgDelivPublisher, line string) {
		base := p.tableLines(imgDelivTableOpts{})
		lines := append(slices.Clone(base[:len(base)-1]), line)
		infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	}
	unrun := func(b *imgDelivBuilds) {
		for k := range b.runs {
			b.runs[k] = []map[string]any{}
		}
	}

	type remedyCase struct {
		name      string
		form      string
		change    func(testing.TB, *imgDelivBuilds, *imgDelivPublisher)
		chain     []string
		saidFirst []imgDelivWordPair
	}
	cases := []remedyCase{
		{
			"no run off the head", "none", func(testing.TB, *imgDelivBuilds, *imgDelivPublisher) {},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("GitHub lists no admitted run of %s for it: %s", imgDelivBuild, imgDelivAnotherCommit))},
		},
		{
			"no run at the head", "none", func(testing.TB, *imgDelivBuilds, *imgDelivPublisher) {},
			[]string{imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivObstructed(fmt.Sprintf("GitHub lists no admitted run of %s for it: a dispatch of %s on main, while it is the head and if the workflow takes one, can run it", imgDelivBuild, imgDelivBuild))},
		},
		{
			"no run at the head of a row that admits push alone", "none",
			func(t testing.TB, b *imgDelivBuilds, p *imgDelivPublisher) {
				unrun(b)
				setRow(t, p, fmt.Sprintf("builder %s %s none push %s", imgDelivBuilder, imgDelivBuild, imgDelivName))
			},
			[]string{imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivObstructed(fmt.Sprintf("GitHub lists no admitted run of %s for it: %s", imgDelivBuild, imgDelivAnotherCommit))},
		},
		{
			"a young attempt", "none",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{runChanges: map[string]any{"status": "in_progress", "conclusion": nil}})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("run 102 of %s is in_progress since {stamp}: it waits for that run", imgDelivBuild), "notice")},
		},
		{
			"an attempt as old as stale-after", "none",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{age: 1800, hasAge: true, runChanges: map[string]any{"status": "in_progress", "conclusion": nil}})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("run 102 of %s is in_progress since {stamp}: an operator inspects its queue or job", imgDelivBuild))},
		},
		{
			"an old run's fresh attempt", "none",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{runChanges: map[string]any{"status": "queued", "conclusion": nil, "created_at": b.github.stamp(7200)}})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("run 102 of %s is queued since {stamp}: it waits for that run", imgDelivBuild), "notice")},
		},
		{
			"a failed build", "none",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{runChanges: map[string]any{"conclusion": "failure"}})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("run 102 of %s concluded failure: once its cause is resolved, a full re-run of it, where GitHub still allows one, can give it a successful run; otherwise %s", imgDelivBuild, imgDelivAnotherCommit))},
		},
		{
			"a failed required check beside a successful build", "checks",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{})
				b.check(202, imgDelivC2, 5, true, map[string]any{"conclusion": "failure"})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("run 202 of %s concluded failure: once its cause is resolved, a full re-run of it, where GitHub still allows one, can give it a successful run; otherwise %s", imgDelivChecks, imgDelivAnotherCommit))},
		},
		{
			"no checks run off the head", "checks",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivObstructed(fmt.Sprintf("GitHub lists no admitted run of %s for it: %s", imgDelivChecks, imgDelivAnotherCommit))},
		},
		{
			"a young run beside a standing hold", "none",
			func(t testing.TB, b *imgDelivBuilds, p *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{runChanges: map[string]any{"status": "in_progress", "conclusion": nil}})
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{words: []imgDelivSurveyWord{{kind: "held", set: imgDelivBuilder + "@" + imgDelivC2}}})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a")},
		},
		{
			"a pending record and a young re-run", "none",
			func(t testing.TB, b *imgDelivBuilds, p *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{runChanges: map[string]any{"status": "in_progress", "conclusion": nil}})
				pendingC2(t, p)
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{
				imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"),
				imgDelivObstructed(fmt.Sprintf("run 102 of %s is in_progress since {stamp}: it waits for that run", imgDelivBuild), "notice"),
				{kind: "held", text: imgDelivF16(imgDelivC2, "no bound run of "+imgDelivBuild)},
			},
		},
		{
			"an expired archive under a pending record", "none",
			func(t testing.TB, b *imgDelivBuilds, p *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{artifact: map[string]any{"expired": true}})
				pendingC2(t, p)
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), {kind: "held", text: imgDelivF16(imgDelivC2, imgDelivExpired)}},
		},
		{
			"an archive answered 410", "none",
			func(_ testing.TB, b *imgDelivBuilds, _ *imgDelivPublisher) {
				b.build(102, imgDelivC2, imgDelivBuildOpts{artifact: map[string]any{"gone": true}})
			},
			[]string{imgDelivC3, imgDelivC2, imgDelivC1},
			[]imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), {kind: "refused", text: imgDelivExpired}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: tc.form})
			builds.qualify(103, imgDelivC3)
			builds.declare("deliver/a", imgDelivC2)
			tc.change(t, builds, p)
			builds.serve(tc.chain...)
			for _, listed := range builds.artifacts {
				for _, entry := range listed {
					if gone, _ := entry.meta["gone"].(bool); gone {
						gh.setRoute(fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", imgDelivBuilder, imgDelivAsInt(entry.meta["id"])), imgDelivHTTPResponse{status: 410})
					}
				}
			}
			doc := p.fetched(gh)
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			stamp := ""
			for _, r := range builds.runs[imgDelivBuild] {
				if r["head_sha"] == imgDelivC2 {
					stamp = r["run_started_at"].(string)
					break
				}
			}
			want := make([]imgDelivWordPair, 0, len(tc.saidFirst)+1)
			for _, w := range tc.saidFirst {
				want = append(want, imgDelivWordPair{kind: w.kind, text: strings.ReplaceAll(w.text, "{stamp}", stamp)})
			}
			want = append(want, imgDelivOwedNotice(imgDelivC2, "deliver/a", imgDelivNotBound))
			if !slices.Equal(imgDelivSaid(doc), want) {
				t.Fatalf("said:\ngot:  %v\nwant: %v", imgDelivSaid(doc), want)
			}
		})
	}
}

// 136. test_the_newest_success_is_said_only_of_a_walk_that_skipped_nothing (Heavy, 3i)
func TestHeavyTheNewestSuccessIsSaidOnlyOfAWalkThatSkippedNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id  string
		tag string
	}{
		{"untagged", ""},
		{"below an unbuilt head", imgDelivC2},
		{"head", imgDelivC3},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{staleAfter: 1})
			builds.qualify(102, imgDelivC2, imgDelivBuildOpts{age: 120, hasAge: true})
			if tc.tag != "" {
				builds.declare("deliver/a", tc.tag)
			}
			builds.serve()
			doc := p.fetched(gh)
			sets := doc["sets"].([]any)
			if len(sets) != 1 || sets[0].(map[string]any)["commit"] != imgDelivC2 {
				t.Fatalf("expected C2 bound, got %v", sets)
			}
			run := builds.runs[imgDelivBuild][0]
			s3 := imgDelivWordPair{
				kind: "stale",
				text: fmt.Sprintf("%s: %s (run 102) is the newest success of %s on main and is undelivered since %s",
					imgDelivBuilder, imgDelivC2, imgDelivBuild, run["updated_at"]),
			}
			var want []imgDelivWordPair
			switch tc.tag {
			case "":
				want = []imgDelivWordPair{s3}
			case imgDelivC2:
				want = []imgDelivWordPair{imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"), imgDelivOwedNotice(imgDelivC2, "deliver/a", "")}
			case imgDelivC3:
				want = []imgDelivWordPair{
					{kind: "refused", text: fmt.Sprintf("%s@%s: GitHub lists no admitted run of %s for it: a dispatch of %s on main, while it is the head and if the workflow takes one, can run it", imgDelivBuilder, imgDelivC3, imgDelivBuild, imgDelivBuild)},
					s3,
					imgDelivOwedNotice(imgDelivC3, "deliver/a", imgDelivNotBound),
				}
			}
			if !slices.Equal(imgDelivSaid(doc), want) {
				t.Fatalf("said = %v, want %v", imgDelivSaid(doc), want)
			}
		})
	}
}

// 137. test_a_skipped_checks_head_keeps_its_own_outcome_on_every_deferral (Heavy, 2i)
func TestHeavyASkippedChecksHeadKeepsItsOwnOutcomeOnEveryDeferral(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id       string
		vanished bool
	}{{"failed checks", false}, {"a vanished build run", true}} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: "checks", staleAfter: 1})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.build(104, imgDelivC4, imgDelivBuildOpts{age: 120, hasAge: true})
			builds.check(204, imgDelivC4, 120, true, map[string]any{"conclusion": "failure"})
			builds.declare("deliver/a", imgDelivC2)
			builds.declare("deliver/b", imgDelivC3)
			builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			artifacts := fmt.Sprintf("/repos/%s/actions/runs/104/artifacts", imgDelivBuilder)
			if tc.vanished {
				gh.deleteRoute(artifacts)
			}
			head := imgDelivWordPair{kind: "stale", text: fmt.Sprintf("%s: main is at %s and %s did not succeed for it", imgDelivBuilder, imgDelivC4, imgDelivChecks)}
			if tc.vanished {
				head = imgDelivWordPair{kind: "refused", text: fmt.Sprintf("%s@%s run 104: GitHub answered 404 for %s?per_page=100, so this pass has no evidence of its archives: refused", imgDelivBuilder, imgDelivC4, artifacts)}
			}
			two := map[string]any{imgDelivC2: "sha256:" + strings.Repeat("7", 64), imgDelivC2 + ".delivery": "sha256:" + strings.Repeat("8", 64)}
			for _, step := range []struct {
				owed, label string
				delivered   map[string]any
			}{
				{imgDelivC2, "deliver/a", map[string]any{}},
				{imgDelivC3, "deliver/b", two},
			} {
				merged := imgDelivMapMerge(imgDelivDelivered(), step.delivered)
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
					harbor: map[string]map[string]any{imgDelivName: merged},
					mirror: map[string]map[string]any{imgDelivName: merged},
				})
				doc := p.fetched(gh)
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["commit"] != step.owed {
					t.Fatalf("expected %s bound, got %v", step.owed, sets)
				}
				want := []imgDelivWordPair{imgDelivWaits(imgDelivC4, step.owed, step.label), head, imgDelivOwedNotice(step.owed, step.label, "")}
				if !slices.Equal(imgDelivSaid(doc), want) {
					t.Fatalf("said = %v, want %v", imgDelivSaid(doc), want)
				}
				p.freshPass()
			}
		})
	}
}

// 138. test_a_limit_on_the_owed_commit_itself_names_where_its_pass_ended (Heavy, 2i)
func TestHeavyALimitOnTheOwedCommitItselfNamesWhereItsPassEnded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		site string
		path string
	}{
		{"descriptor", imgDelivDescriptorPath + "?ref=" + imgDelivC2},
		{"download", fmt.Sprintf("/repos/%s/actions/artifacts/1020/zip", imgDelivBuilder)},
	}
	for _, tc := range cases {
		t.Run(tc.site, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.declare("deliver/a", imgDelivC2)
			builds.serve()
			basePath, _, _ := strings.Cut(tc.path, "?")
			gh.setRoute(basePath, imgDelivHTTPResponse{status: 429, body: []byte("<html>a rate limit</html>")})
			doc := p.fetched(gh)
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			want := []imgDelivWordPair{
				imgDelivWaits(imgDelivC3, imgDelivC2, "deliver/a"),
				{kind: "refused", text: imgDelivF17(imgDelivBuilder, "429 (a rate limit)", tc.path)},
				imgDelivOwedNotice(imgDelivC2, "deliver/a", fmt.Sprintf("%s: GitHub's rate limit at %s for %s@%s ended its builder's pass first", imgDelivNotBound, tc.path, imgDelivBuilder, imgDelivC2)),
			}
			if !slices.Equal(imgDelivSaid(doc), want) {
				t.Fatalf("said = %v, want %v", imgDelivSaid(doc), want)
			}
		})
	}
}

// 139. test_a_limit_on_the_skipped_heads_evidence_explains_no_owed_set (Heavy, 2i)
func TestHeavyALimitOnTheSkippedHeadsEvidenceExplainsNoOwedSet(t *testing.T) {
	t.Parallel()
	for _, owed := range []string{"refused before", "bound"} {
		t.Run(owed, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: "checks", staleAfter: 1})
			if owed == "bound" {
				builds.qualify(102, imgDelivC2)
			} else {
				builds.build(102, imgDelivC2, imgDelivBuildOpts{runChanges: map[string]any{"conclusion": "failure"}})
				builds.check(202, imgDelivC2, 5, true, nil)
			}
			builds.build(104, imgDelivC4, imgDelivBuildOpts{age: 120, hasAge: true})
			builds.check(204, imgDelivC4, 120, true, map[string]any{"conclusion": "failure"})
			builds.declare("deliver/a", imgDelivC2)
			builds.serve(imgDelivC4, imgDelivC3, imgDelivC2, imgDelivC1)
			path := imgDelivDescriptorPath + "?ref=" + imgDelivC4
			gh.setRoute(path, imgDelivHTTPResponse{status: 429, body: []byte("<html>a rate limit</html>")})
			doc := p.fetched(gh)
			limit := imgDelivWordPair{kind: "refused", text: imgDelivF17(imgDelivBuilder, "429 (a rate limit)", path)}
			if owed == "bound" {
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["commit"] != imgDelivC2 {
					t.Fatalf("expected C2 bound, got %v", sets)
				}
				want := []imgDelivWordPair{imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"), limit, imgDelivOwedNotice(imgDelivC2, "deliver/a", "")}
				if !slices.Equal(imgDelivSaid(doc), want) {
					t.Fatalf("said = %v, want %v", imgDelivSaid(doc), want)
				}
				return
			}
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			want := []imgDelivWordPair{
				imgDelivWaits(imgDelivC4, imgDelivC2, "deliver/a"),
				imgDelivObstructed(fmt.Sprintf("run 102 of %s concluded failure: once its cause is resolved, a full re-run of it, where GitHub still allows one, can give it a successful run; otherwise %s", imgDelivBuild, imgDelivAnotherCommit)),
				limit,
				imgDelivOwedNotice(imgDelivC2, "deliver/a", imgDelivNotBound),
			}
			if !slices.Equal(imgDelivSaid(doc), want) {
				t.Fatalf("said = %v, want %v", imgDelivSaid(doc), want)
			}
		})
	}
}

// 140. test_a_set_mirrored_under_one_name_lets_the_next_commit_advance_past_it (Heavy, 1i)
func TestHeavyASetMirroredUnderOneNameLetsTheNextCommitAdvancePastIt(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
	builds := imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}, "", "")
	builds.qualify(102, imgDelivC2)
	builds.serve(imgDelivC2, imgDelivC1)
	p.skopeoControl(map[string]any{
		"copy_failure_destination": fmt.Sprintf("docker://%s/%s/%s:%s.delivery", imgDelivMirror, imgDelivProject, imgDelivWorker, imgDelivC2),
	})
	_, firstDoc := p.fullPass(gh)
	imgDelivAssertJSONEqual(t, firstDoc["delivered"], []any{})
	if _, ok := p.tag("ghcr.io", imgDelivC2+".delivery"); !ok {
		t.Fatalf("expected C2.delivery mirrored under primary name")
	}
	if _, ok := p.tag("ghcr.io", imgDelivC2+".delivery", imgDelivWorker); ok {
		t.Fatalf("expected C2.delivery absent under worker")
	}
	p.skopeoControl(map[string]any{"copy_failure_destination": nil})
	for _, entry := range builds.artifacts[102] {
		entry.meta["expired"] = true
	}
	builds.qualify(103, imgDelivC3)
	builds.declare("deliver/a", imgDelivC2)
	builds.serve()
	p.freshPass()
	res, doc := p.fullPass(gh)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d", res.ExitCode)
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
	fetch := p.document("fetch")
	sets := fetch["sets"].([]any)
	if len(sets) != 1 || sets[0].(map[string]any)["commit"] != imgDelivC3 {
		t.Fatalf("expected C3 bound, got %v", sets)
	}
	if !slices.Equal(imgDelivSaid(fetch), []imgDelivWordPair{{kind: "held", text: imgDelivF16(imgDelivC2, imgDelivExpired)}}) {
		t.Fatalf("said = %v", imgDelivSaid(fetch))
	}
	if _, ok := p.tag("ghcr.io", imgDelivC2+".delivery", imgDelivWorker); ok {
		t.Fatalf("expected worker C2.delivery still absent")
	}
}

// 141. test_staged_delivery_full_pass_with_workflow_run_and_reused_target (Heavy, 2i)
func TestHeavyStagedDeliveryFullPassWithWorkflowRunAndReusedTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id   string
		dual bool
	}{{"single", false}, {"dual", true}} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			stagePrefix := "core-build-cache/stage"
			base := p.tableLines(imgDelivTableOpts{form: "none", names: []string{imgDelivName, imgDelivWorker}})
			lines := append(slices.Clone(base[:len(base)-1]),
				fmt.Sprintf("builder %s %s %s push,workflow_dispatch,workflow_run %s,%s", imgDelivBuilder, imgDelivBuild, imgDelivChecks, imgDelivName, imgDelivWorker),
				"stage "+stagePrefix,
			)
			if tc.dual {
				lines = append(lines, fmt.Sprintf("profile %s dual", imgDelivName))
			}
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			primaryImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("primary staged payload")})
			if tc.dual {
				primaryImg = imgDelivDualIndex(t, "complete")
			}
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("worker staged payload")})
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", tc.dual},
				{imgDelivWorker, imgDelivWorker, workerImg, "reused", false},
			}
			receiptDoc := imgDelivStagedReceiptDoc(t, imgDelivC2, stagePrefix, entries, "v0.34.2")
			for _, e := range entries {
				recipeSHA := receiptDoc["images"].(map[string]any)[e.target].(map[string]any)["recipe_sha256"].(string)
				imgDelivSeedStagedBlobs(t, p, e.image, fmt.Sprintf("%s/%s/%s", stagePrefix, strings.ToLower(imgDelivBuilder), e.target), "build-v2-"+recipeSHA)
			}
			builds := imgDelivNewBuilds(t, gh, p.root, "checks", []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}, "", "")
			if tc.dual {
				builds.descriptor.(map[string]any)["images"].(map[string]any)[imgDelivName].(map[string]any)["platforms"] = []string{"linux/amd64", "linux/arm64"}
			}
			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "workflow_run"})
			builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
			builds.addArtifact(102, 1029, imgDelivC2, "images-receipt.json", imgDelivCompactJSONBytes(t, receiptDoc), nil)
			builds.serve(imgDelivC2, imgDelivC1)

			res, doc := p.fullPass(gh)
			if res.ExitCode != 0 {
				t.Fatalf("fullPass failed: %s", res.Stderr)
			}
			wantStdout := fmt.Sprintf("delivery of %s: 1 delivered, 0 refused, 0 held, 0 stale\n", imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC2})

			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			stagedMap := receiptDoc["export"].(map[string]any)["staged"].(map[string]any)
			for _, item := range bound["members"].([]any) {
				m := item.(map[string]any)
				if _, hasLayout := m["layout"]; hasLayout {
					t.Fatalf("staged member should not have layout: %v", m)
				}
				tgt := m["target"].(string)
				expDig := stagedMap[tgt].(map[string]any)["digest"].(string)
				if m["digest"] != expDig {
					t.Fatalf("digest mismatch for %s", tgt)
				}
				wantStaged := fmt.Sprintf("%s/%s/%s/%s@%s", imgDelivHarbor, stagePrefix, strings.ToLower(imgDelivBuilder), tgt, expDig)
				if m["staged"] != wantStaged {
					t.Fatalf("staged = %v, want %s", m["staged"], wantStaged)
				}
				if tc.dual && tgt == imgDelivName {
					if m["dual"] != true {
						t.Fatalf("expected dual=true")
					}
					imgDelivAssertJSONEqual(t, m["children"], stagedMap[imgDelivName].(map[string]any)["children"])
				} else {
					if m["dual"] != false {
						t.Fatalf("expected dual=false")
					}
					if _, hasChildren := m["children"]; hasChildren {
						t.Fatalf("expected no children for non-dual member")
					}
				}
			}

			var importCopies [][]string
			for _, c := range p.calls() {
				if c[0] == "copy" &&
					strings.HasPrefix(c[len(c)-2], fmt.Sprintf("docker://%s/%s/", imgDelivHarbor, stagePrefix)) &&
					strings.HasPrefix(c[len(c)-1], fmt.Sprintf("docker://%s/%s/", imgDelivHarbor, imgDelivProject)) {
					importCopies = append(importCopies, c)
				}
			}
			if len(importCopies) != 2 {
				t.Fatalf("expected 2 staged import copies, got %d", len(importCopies))
			}
			for _, c := range importCopies {
				srcIdx := slices.Index(c, "--src-authfile")
				dstIdx := slices.Index(c, "--dest-authfile")
				if srcIdx < 0 || c[srcIdx+1] != p.authfiles[imgDelivHarbor] ||
					dstIdx < 0 || c[dstIdx+1] != p.authfiles[imgDelivHarbor] ||
					!slices.Contains(c, "--all") || !slices.Contains(c, "--preserve-digests") {
					t.Fatalf("unexpected staged import copy flags: %v", c)
				}
			}
			for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
				if got, _ := p.tag(host, imgDelivC2, imgDelivName); got != imgDelivDigest(primaryImg.manifest) {
					t.Fatalf("%s primary tag mismatch", host)
				}
				if got, _ := p.tag(host, imgDelivC2, imgDelivWorker); got != imgDelivDigest(workerImg.manifest) {
					t.Fatalf("%s worker tag mismatch", host)
				}
			}
		})
	}
}

// 142. test_archive_fallback_still_delivers_when_stage_row_is_declared (Heavy, 1i)
func TestHeavyArchiveFallbackStillDeliversWhenStageRowIsDeclared(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	lines := append(p.tableLines(imgDelivTableOpts{}), "stage core-build-cache/stage")
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.qualify(102, imgDelivC2)
	builds.serve(imgDelivC2, imgDelivC1)
	res, doc := p.fullPass(gh)
	if res.ExitCode != 0 {
		t.Fatalf("fullPass failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC2})
	m0 := p.document("fetch")["sets"].([]any)[0].(map[string]any)["members"].([]any)[0].(map[string]any)
	if _, hasLayout := m0["layout"]; !hasLayout {
		t.Fatalf("expected layout in archive fallback member")
	}
	if _, hasStaged := m0["staged"]; hasStaged {
		t.Fatalf("expected no staged in archive fallback member")
	}
}

// 143. test_staged_import_refuses_faults_atomically_without_writing_any_member (Heavy, 8i)
func TestHeavyStagedImportRefusesFaultsAtomicallyWithoutWritingAnyMember(t *testing.T) {
	t.Parallel()
	faults := []string{"digest", "prefix", "bounds", "urls", "platform", "source-link", "dual-children", "both-layout-and-staged"}
	for _, fault := range faults {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			stagePrefix := "core-build-cache/stage"
			dual := fault == "dual-children"
			base := p.tableLines(imgDelivTableOpts{form: "none", names: []string{imgDelivName, imgDelivWorker}, maxArchiveBytes: 4096})
			lines := append(slices.Clone(base[:len(base)-1]),
				fmt.Sprintf("builder %s %s none workflow_run %s,%s", imgDelivBuilder, imgDelivBuild, imgDelivName, imgDelivWorker),
				"stage "+stagePrefix,
			)
			if dual {
				lines = append(lines, fmt.Sprintf("profile %s dual", imgDelivWorker))
			}
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			firstImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("valid first member")})
			var secondImg imgDelivImage
			switch fault {
			case "bounds":
				secondImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: bytes.Repeat([]byte("x"), 5000)})
			case "urls":
				secondImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("layer"), layerExtra: map[string]any{"urls": []string{"https://evil.example.invalid/blob"}}})
			case "platform":
				secondImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("arm64 payload"), os: "linux", arch: "arm64"})
			case "source-link":
				secondImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("linked payload"), sourceLabel: "https://github.com/keroack/private-repo"})
			case "dual-children":
				secondImg = imgDelivDualIndex(t, "complete")
			default:
				secondImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("second member")})
			}

			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, firstImg, "built", false},
				{imgDelivWorker, imgDelivWorker, secondImg, "built", dual},
			}
			receiptDoc := imgDelivStagedReceiptDoc(t, imgDelivC2, stagePrefix, entries, "v0.34.2")
			for _, e := range entries {
				recipeSHA := receiptDoc["images"].(map[string]any)[e.target].(map[string]any)["recipe_sha256"].(string)
				imgDelivSeedStagedBlobs(t, p, e.image, fmt.Sprintf("%s/%s/%s", stagePrefix, strings.ToLower(imgDelivBuilder), e.target), "build-v2-"+recipeSHA)
			}
			builds := imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}, "", "")
			if dual {
				builds.descriptor.(map[string]any)["images"].(map[string]any)[imgDelivWorker].(map[string]any)["platforms"] = []string{"linux/amd64", "linux/arm64"}
			}
			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "workflow_run"})
			builds.addArtifact(102, 1029, imgDelivC2, "images-receipt.json", imgDelivCompactJSONBytes(t, receiptDoc), nil)
			builds.serve(imgDelivC2, imgDelivC1)

			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			p.fetched(gh)

			fetchPath := filepath.Join(p.work, "fetch.json")
			fetchDoc := infratest.ReadJSONMap(t, fetchPath)
			var workerMember map[string]any
			for _, item := range fetchDoc["sets"].([]any)[0].(map[string]any)["members"].([]any) {
				m := item.(map[string]any)
				if m["target"] == imgDelivWorker {
					workerMember = m
					break
				}
			}
			switch fault {
			case "digest":
				blobPath := filepath.Join(p.registries, imgDelivHarbor, "blobs", strings.TrimPrefix(workerMember["digest"].(string), "sha256:"))
				infratest.WriteFile(t, blobPath, []byte(`{"tampered":true}`), 0o644)
			case "prefix":
				workerMember["staged"] = fmt.Sprintf("%s/other-project/repo/%s@%s", imgDelivHarbor, imgDelivWorker, workerMember["digest"])
				infratest.WriteFile(t, fetchPath, imgDelivCompactJSONBytes(t, fetchDoc), 0o644)
			case "dual-children":
				workerMember["children"].(map[string]any)["linux/arm64"] = "sha256:" + strings.Repeat("0", 64)
				infratest.WriteFile(t, fetchPath, imgDelivCompactJSONBytes(t, fetchDoc), 0o644)
			case "both-layout-and-staged":
				workerMember["layout"] = filepath.Join(p.work, "unused")
				infratest.WriteFile(t, fetchPath, imgDelivCompactJSONBytes(t, fetchDoc), 0o644)
			}

			res := p.importCmd(nil)
			if res.ExitCode != 0 {
				t.Fatalf("import failed: %s", res.Stderr)
			}
			importDoc := p.document("import")
			imgDelivAssertJSONEqual(t, importDoc["imported"], []any{})
			if len(imgDelivWords(importDoc, "refused")) == 0 {
				t.Fatalf("expected refused words for fault %s", fault)
			}
			if _, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivName); ok {
				t.Fatalf("first member was written despite fault %s", fault)
			}
			if _, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivWorker); ok {
				t.Fatalf("second member was written despite fault %s", fault)
			}
		})
	}
}
