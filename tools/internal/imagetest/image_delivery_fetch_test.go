package imagetest_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

// 19. test_estate_publisher_binds_the_manual_dual_upload_on_mains_first_parent_walk (Heavy, 6i)
func TestHeavyEstatePublisherBindsTheManualDualUploadOnMainsFirstParentWalk(t *testing.T) {
	t.Parallel()
	cases := []string{"both uploads", "missing receipt", "workflow", "run", "sha", "earlier"}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builder := imgDelivBuilder
			workflow := imgDelivBuild
			other := imgDelivChecks
			authority := "ghcr.io"
			destination := fmt.Sprintf("%s/keroack/%s", authority, imgDelivName)
			lines := p.tableLines(imgDelivTableOpts{names: []string{imgDelivName}})
			lines[0] = fmt.Sprintf("harbor https://%s keroack", authority)
			lines[len(lines)-1] = fmt.Sprintf("builder %s %s none workflow_dispatch %s", builder, workflow, imgDelivName)
			lines = append(lines, fmt.Sprintf("profile %s dual", imgDelivName))
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor: map[string]map[string]any{imgDelivName: {}},
				mirror: map[string]map[string]any{imgDelivName: {}},
			})
			builds := imgDelivNewBuilds(t, gh, t.TempDir(), "none", imgDelivDefaultTargets(), builder, workflow)
			builds.descriptor = imgDelivCompactJSONBytes(t, map[string]any{
				"schema":    1,
				"bake_file": "docker-bake.json",
				"images": map[string]any{
					imgDelivName: map[string]any{
						"repository":  destination,
						"platforms":   []string{"linux/amd64", "linux/arm64"},
						"build_paths": []string{"Dockerfile"},
					},
				},
			})
			builds.runs[other] = []map[string]any{}
			builds.addRun(202, imgDelivC2, other, 90, map[string]any{"event": "push"})
			builds.addRun(203, imgDelivC3, other, 5, map[string]any{"event": "push"})
			builds.addRun(204, imgDelivC3, workflow, 2, map[string]any{"head_branch": "v1.0.0", "event": "push"})
			runPath := workflow
			if tc == "workflow" {
				runPath = other
			}
			builds.addRun(102, imgDelivC2, workflow, 20, map[string]any{"path": runPath})
			image := imgDelivDualIndex(t, "complete")
			archivePath := filepath.Join(t.TempDir(), imgDelivName+".oci.tar")
			root := imgDelivOCIArchive(t, archivePath, imgDelivOCIArchiveOpts{rootedImage: &image})
			archive, err := os.ReadFile(archivePath)
			if err != nil {
				t.Fatalf("read archive: %v", err)
			}
			var archiveChanges map[string]any
			switch tc {
			case "run":
				archiveChanges = map[string]any{"workflow_run": map[string]any{"id": 101, "head_sha": imgDelivC2}}
			case "sha":
				archiveChanges = map[string]any{"workflow_run": map[string]any{"id": 102, "head_sha": imgDelivC1}}
			case "earlier":
				archiveChanges = map[string]any{"created_at": gh.stamp(60)}
			}
			builds.addArtifact(102, 1020, imgDelivC2, imgDelivName+".oci.tar", archive, archiveChanges)
			receiptDoc := imgDelivDualReceipt(t, imgDelivC2, imgDelivName, imgDelivName, image, archive)
			receiptDoc["images"].(map[string]any)[imgDelivName].(map[string]any)["repository"] = destination
			receipt := imgDelivCompactJSONBytes(t, receiptDoc)
			if tc != "missing receipt" {
				builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receipt, nil)
			}
			builds.serve()
			doc := p.fetched(gh)
			paths := gh.paths()
			otherRunsPath := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs", builder, filepath.Base(other))
			if slices.Contains(paths, otherRunsPath) {
				t.Fatalf("unexpected request to %s", otherRunsPath)
			}
			var descQueries []string
			for _, req := range gh.snapshotRequests() {
				if req.path == fmt.Sprintf("/repos/%s/contents/.keroack/images.json", builder) {
					descQueries = append(descQueries, req.query)
				}
			}
			wantDescQueries := []string{"ref=" + imgDelivC2}
			if tc == "workflow" {
				wantDescQueries = nil
			}
			if !slices.Equal(descQueries, wantDescQueries) {
				t.Fatalf("descriptor queries = %v, want %v", descQueries, wantDescQueries)
			}
			archiveReqPath := fmt.Sprintf("/repos/%s/actions/artifacts/1020/zip", builder)
			receiptReqPath := fmt.Sprintf("/repos/%s/actions/artifacts/1021/zip", builder)
			if tc != "both uploads" {
				imgDelivAssertJSONEqual(t, doc["sets"], []any{})
				if slices.Contains(paths, archiveReqPath) || slices.Contains(paths, receiptReqPath) {
					t.Fatalf("expected no artifact downloads for %s, got %v", tc, paths)
				}
				if tc == "missing receipt" {
					want := fmt.Sprintf("%s@%s run 102: a declared dual image requires a same-attempt producer receipt: refused", builder, imgDelivC2)
					if !slices.Contains(imgDelivWords(doc, "refused"), want) {
						t.Fatalf("expected refusal %q in %v", want, imgDelivWords(doc, "refused"))
					}
				}
				return
			}
			sets := doc["sets"].([]any)
			if len(sets) != 1 {
				t.Fatalf("expected 1 set, got %v (refused=%v)", sets, imgDelivWords(doc, "refused"))
			}
			bound := sets[0].(map[string]any)
			if bound["set"] != builder+"@"+imgDelivC2 || imgDelivAsInt(bound["run"]) != 102 {
				t.Fatalf("unexpected bound set/run: %v", bound)
			}
			members := bound["members"].([]any)
			if len(members) != 1 {
				t.Fatalf("expected 1 member, got %v", members)
			}
			member := members[0].(map[string]any)
			if member["target"] != imgDelivName || member["name"] != imgDelivName || member["digest"] != root {
				t.Fatalf("unexpected member: %v", member)
			}
			gotImg := imgDelivLayoutImage(t, member["layout"].(string))
			if !imgDelivImagesEqual(gotImg, image) {
				t.Fatalf("layout image mismatch")
			}
			if !slices.Contains(paths, archiveReqPath) || !slices.Contains(paths, receiptReqPath) {
				t.Fatalf("expected archive and receipt downloads in %v", paths)
			}
			recLayout := bound["record"].(map[string]any)["layout"].(string)
			recIdx := infratest.ReadJSONMap(t, filepath.Join(recLayout, "index.json"))
			entry := recIdx["manifests"].([]any)[0].(map[string]any)
			recLayers := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, entry))["layers"].([]any)
			delivered := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, recLayers[0].(map[string]any)))
			imgDelivAssertJSONEqual(t, delivered["qualification"].(map[string]any)["build"], map[string]any{
				"workflow": workflow,
				"run":      102,
				"event":    "workflow_dispatch",
			})
			img0 := delivered["images"].([]any)[0].(map[string]any)
			if img0["harbor"] != destination+":"+imgDelivC2 {
				t.Fatalf("harbor = %v", img0["harbor"])
			}
			imgDelivAssertJSONEqual(t, img0["artifact"], map[string]any{
				"id":     1020,
				"name":   imgDelivName + ".oci.tar",
				"digest": imgDelivDigest(archive),
				"bytes":  len(archive),
			})
			imgDelivAssertJSONEqual(t, delivered["receipt"], map[string]any{
				"artifact": 1021,
				"digest":   imgDelivDigest(receipt),
			})
			retained := imgDelivBlobOf(t, recLayout, recLayers[1].(map[string]any))
			if !bytes.Equal(retained, receipt) {
				t.Fatalf("retained receipt mismatch")
			}
			children := map[string]any{}
			for _, item := range imgDelivParseJSONMap(t, gotImg.manifest)["manifests"].([]any) {
				child := item.(map[string]any)
				arch := child["platform"].(map[string]any)["architecture"].(string)
				children["linux/"+arch] = imgDelivDigest(gotImg.blobs[child["digest"].(string)])
			}
			if len(children) != 2 || children["linux/amd64"] == nil || children["linux/arm64"] == nil {
				t.Fatalf("unexpected children: %v", children)
			}
			retainedDoc := imgDelivParseJSONMap(t, retained)
			imgDelivAssertJSONEqual(t, retainedDoc["export"].(map[string]any)["archives"].(map[string]any)[imgDelivName], map[string]any{
				"digest":   root,
				"sha256":   strings.TrimPrefix(imgDelivDigest(archive), "sha256:"),
				"children": children,
			})
		})
	}
}

// 20. test_fetch_reads_documents_over_one_arguments_bound (Heavy, 2i)
func TestHeavyFetchReadsDocumentsOverOneArgumentsBound(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		form string
	}{
		{"Harbor's records over 128 KiB", "none"},
		{"a run's commit message over 128 KiB", "checks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: tc.form})
			builds.qualify(102, imgDelivC2)
			if tc.form == "checks" {
				msg := map[string]any{"message": strings.Repeat("m", 140000)}
				builds.build(103, imgDelivC3, imgDelivBuildOpts{runChanges: map[string]any{"head_commit": msg}})
				builds.check(203, imgDelivC3, 5, true, map[string]any{"head_commit": msg})
			} else {
				builds.qualify(103, imgDelivC3)
				merged := imgDelivDelivered()
				for n := range 3300 {
					merged[imgDelivSHA1Hex(fmt.Sprintf("r%d", n))+".delivery"] = imgDelivAnother
				}
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
					harbor: map[string]map[string]any{imgDelivName: merged},
					mirror: map[string]map[string]any{imgDelivName: merged},
				})
			}
			builds.serve()
			doc := p.fetched(gh)
			sets := doc["sets"].([]any)
			if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
				t.Fatalf("%s: unexpected sets: %v", tc.name, sets)
			}
		})
	}
}

// 21. test_fetch_binds_the_newest_qualified_commit_and_builds_its_record (Heavy, 2i)
func TestHeavyFetchBindsTheNewestQualifiedCommitAndBuildsItsRecord(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"checks", "none"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: form})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.serve()
			doc := p.fetched(gh)
			sets := doc["sets"].([]any)
			if len(sets) != 1 {
				t.Fatalf("expected 1 set, got %v", sets)
			}
			bound := sets[0].(map[string]any)
			if bound["set"] != imgDelivBuilder+"@"+imgDelivC3 || imgDelivAsInt(bound["run"]) != 103 {
				t.Fatalf("unexpected bound: %v", bound)
			}
			members := bound["members"].([]any)
			if len(members) != 1 {
				t.Fatalf("expected 1 member, got %v", members)
			}
			member := members[0].(map[string]any)
			layout := member["layout"].(string)
			if member["target"] != imgDelivName || member["name"] != imgDelivName || member["digest"] != builds.roots[103] {
				t.Fatalf("unexpected member: %v", member)
			}
			wantLayout := filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3, "images", imgDelivName)
			if layout != wantLayout {
				t.Fatalf("layout = %q, want %q", layout, wantLayout)
			}
			idx := infratest.ReadJSONMap(t, filepath.Join(layout, "index.json"))
			rootDesc := idx["manifests"].([]any)[0].(map[string]any)
			imgDelivAssertJSONEqual(t, rootDesc, map[string]any{
				"mediaType": imgDelivManifest,
				"digest":    builds.roots[103],
				"size":      rootDesc["size"],
			})
			manifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, layout, rootDesc))
			imgDelivBlobOf(t, layout, manifest["config"].(map[string]any))
			for _, item := range manifest["layers"].([]any) {
				imgDelivBlobOf(t, layout, item.(map[string]any))
			}

			rec := bound["record"].(map[string]any)
			recLayout := rec["layout"].(string)
			recIdx := infratest.ReadJSONMap(t, filepath.Join(recLayout, "index.json"))
			entry := recIdx["manifests"].([]any)[0].(map[string]any)
			if entry["digest"] != rec["digest"] || entry["artifactType"] != imgDelivDelivery {
				t.Fatalf("unexpected record entry: %v", entry)
			}
			recManifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, entry))
			if recManifest["artifactType"] != imgDelivDelivery {
				t.Fatalf("artifactType = %v", recManifest["artifactType"])
			}
			imgDelivAssertJSONEqual(t, recManifest["config"], imgDelivEmpty())
			recLayers := recManifest["layers"].([]any)
			if len(recLayers) != 2 ||
				recLayers[0].(map[string]any)["mediaType"] != imgDelivDelivery ||
				recLayers[1].(map[string]any)["mediaType"] != imgDelivReceipt {
				t.Fatalf("unexpected record layers: %v", recLayers)
			}
			archive := builds.archives[103]
			var checksQual any
			if form == "checks" {
				checksQual = map[string]any{"workflow": imgDelivChecks, "run": 203, "event": "push"}
			}
			tc := imgDelivToolchain(t)
			expected := map[string]any{
				"schema":  1,
				"builder": imgDelivBuilder,
				"commit":  imgDelivC3,
				"qualification": map[string]any{
					"statement": imgDelivStatement,
					"build":     map[string]any{"workflow": imgDelivBuild, "run": 103, "event": imgDelivEvent[form]},
					"checks":    checksQual,
				},
				"images": []any{
					map[string]any{
						"target": imgDelivName,
						"run":    103,
						"artifact": map[string]any{
							"id":     1030,
							"name":   imgDelivName + ".oci.tar",
							"digest": imgDelivDigest(archive),
							"bytes":  len(archive),
						},
						"digest": builds.roots[103],
						"harbor": imgDelivHarborImage + ":" + imgDelivC3,
						"mirror": imgDelivMirrorImage + ":" + imgDelivC3,
					},
				},
				"supersedes": []string{imgDelivC2},
				"publisher": map[string]any{
					"cluster":     imgDelivCluster,
					"fetch_image": imgDelivFetchImage,
					"copy_image":  tc["skopeo"],
				},
				"receipt": map[string]any{"artifact": 1031, "digest": imgDelivDigest(builds.receipts[103])},
			}
			delivery := imgDelivBlobOf(t, recLayout, recLayers[0].(map[string]any))
			imgDelivAssertJSONEqual(t, imgDelivParseJSON(t, delivery), expected)
			if !bytes.Equal(delivery, imgDelivCompactJSONBytes(t, expected)) {
				t.Fatalf("delivery blob is not canonical compact JSON:\ngot:  %s\nwant: %s", string(delivery), imgDelivCompactJSON(t, expected))
			}
			if !bytes.Equal(imgDelivBlobOf(t, recLayout, recLayers[1].(map[string]any)), builds.receipts[103]) {
				t.Fatalf("receipt layer bytes mismatch")
			}
			imgDelivAssertJSONEqual(t, doc["words"], []any{})
			reqs := gh.snapshotRequests()
			for _, r := range reqs {
				if r.headers["Authorization"] != "Bearer "+gh.token {
					t.Fatalf("missing bearer token on %v", r)
				}
			}
			checksBase := filepath.Base(imgDelivChecks)
			sawChecks := false
			for _, path := range gh.paths() {
				if strings.Contains(path, checksBase) {
					sawChecks = true
				}
			}
			if sawChecks != (form == "checks") {
				t.Fatalf("sawChecks=%v for form=%s", sawChecks, form)
			}
			entries, err := os.ReadDir(filepath.Join(p.work, "fetch"))
			if err != nil {
				t.Fatalf("readdir fetch: %v", err)
			}
			if len(entries) != 1 || entries[0].Name() != "keroack" {
				t.Fatalf("unexpected fetch dir entries: %v", entries)
			}
			var descQueries []string
			for _, r := range reqs {
				if r.path == imgDelivDescriptorPath {
					descQueries = append(descQueries, r.query)
				}
			}
			if !slices.Equal(descQueries, []string{"ref=" + imgDelivC3}) {
				t.Fatalf("descriptor queries = %v", descQueries)
			}
		})
	}
}

// 22. test_fetch_binds_nothing_already_delivered (Heavy, 1i)
func TestHeavyFetchBindsNothingAlreadyDelivered(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
	builds.qualify(102, imgDelivC2)
	builds.qualify(103, imgDelivC3)
	builds.serve()
	delivered := map[string]any{
		imgDelivC3:               "sha256:" + strings.Repeat("3", 64),
		imgDelivC3 + ".delivery": "sha256:" + strings.Repeat("4", 64),
	}
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
		harbor: map[string]map[string]any{imgDelivName: delivered},
		mirror: map[string]map[string]any{imgDelivName: delivered},
	})
	doc := p.fetched(gh)
	imgDelivAssertJSONEqual(t, doc["sets"], []any{})
	for _, path := range gh.paths() {
		if strings.Contains(path, "/artifacts") {
			t.Fatalf("unexpected artifacts call: %s", path)
		}
	}
}

// 23. test_fetch_refuses_an_archive_github_does_not_vouch_for (Heavy, 46i)
func TestHeavyFetchRefusesAnArchiveGitHubDoesNotVouchFor(t *testing.T) {
	t.Parallel()
	type archiveRefusalCase struct {
		name            string
		maxArchiveBytes int
		buildOpts       func(testing.TB) imgDelivBuildOpts
		refusal         string
	}
	var cases []archiveRefusalCase
	for _, rc := range imgDelivRepeatedConfigs() {
		tf := rc.transform
		cases = append(cases, archiveRefusalCase{
			name: rc.name,
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{configTransform: tf}}}
			},
			refusal: "(the config is not one JSON object)",
		})
	}
	cases = append(cases,
		archiveRefusalCase{
			name: "a repeated manifest key",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestTransform: func(d []byte) []byte { return append([]byte(`{"layers":[],`), d[1:]...) },
				}}}
			},
			refusal: "(the manifest is not one JSON object)",
		},
		archiveRefusalCase{
			name: "repeated annotation keys",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestTransform: func(d []byte) []byte {
						out := append([]byte(nil), d[:len(d)-1]...)
						return append(out, []byte(`,"annotations":{"repeat":"x","repeat":"x"}}`)...)
					},
				}}}
			},
			refusal: "(the manifest is not one JSON object)",
		},
		archiveRefusalCase{
			name: "a repeated index key",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					indexTransform: func(d []byte) []byte { return append([]byte(`{"manifests":[],`), d[1:]...) },
				}}
			},
			refusal: "(index.json is not one JSON object)",
		},
		archiveRefusalCase{
			name: "nested containers and a rewritten number",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					configTransform: imgDelivComplexConfiguration,
				}}}
			},
			refusal: "",
		},
		archiveRefusalCase{
			name: "bytes not the digest",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{artifact: map[string]any{"digest": imgDelivDigest([]byte("other"))}}
			},
			refusal: fmt.Sprintf("its bytes hash to {archive} and GitHub records %s: refused", imgDelivDigest([]byte("other"))),
		},
		archiveRefusalCase{
			name: "a null digest",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{artifact: map[string]any{"digest": nil}}
			},
			refusal: "its bytes hash to {archive} and GitHub records none: refused",
		},
		archiveRefusalCase{
			name: "over the bound",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{artifact: map[string]any{"size_in_bytes": 1048577}}
			},
			refusal: fmt.Sprintf("%s.oci.tar: 1048577 bytes, over the 1048576 a delivery may carry: refused", imgDelivName),
		},
		archiveRefusalCase{
			name: "a symlink entry",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{link: true}}
			},
			refusal: fmt.Sprintf("(entry blobs/sha256/%s is a link or a device)", strings.Repeat("e", 64)),
		},
		archiveRefusalCase{
			name: "an arm64 config",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{os: "linux", arch: "arm64"}}}
			},
			refusal: "(its platform is linux/arm64)",
		},
		archiveRefusalCase{
			name: "a missing blob",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{dropBlob: true}}
			},
			refusal: " is missing)",
		},
		archiveRefusalCase{
			name: "two manifests",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{twoManifests: true}}
			},
			refusal: "(index.json lists 2 manifests)",
		},
		archiveRefusalCase{
			name: "the organization's source label",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{sourceLabel: "https://github.com/keroack/core"}}}
			},
			refusal: "its configuration links it to https://github.com/keroack/core, a repository of keroack: refused",
		},
		archiveRefusalCase{
			name: "another owner's source label",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{sourceLabel: "https://github.com/other/core"}}}
			},
			refusal: "",
		},
		archiveRefusalCase{
			name: "a tar it cannot list",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{unreadable: true}}
			},
			refusal: "(it is not a readable tar)",
		},
		archiveRefusalCase{
			name: "a gzip named .oci.tar",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{compressed: true}}
			},
			refusal: "(it is not a readable tar)",
		},
		archiveRefusalCase{
			name: "a gzip with ustar at the checked offset",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{craftedCompressed: true}}
			},
			refusal: "(it is not a readable tar)",
		},
		archiveRefusalCase{
			name: "a group name that spoofs the size column",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{stray: &imgDelivStraySpec{
					name: "blobs/sha256/" + strings.Repeat("d", 64), gname: "g 5",
				}}}
			},
			refusal: "(entry  is not part of an OCI layout)",
		},
		archiveRefusalCase{
			name: "a date column out of range",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{stray: &imgDelivStraySpec{
					name: "x blobs/sha256/" + strings.Repeat("d", 64), gname: "",
				}}}
			},
			refusal: fmt.Sprintf("(entry blobs/sha256/%s is not part of an OCI layout)", strings.Repeat("d", 64)),
		},
		archiveRefusalCase{
			name: "a manifest without its media type",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestExtra: map[string]any{"mediaType": nil},
				}}}
			},
			refusal: "(the manifest is not an OCI image manifest)",
		},
		archiveRefusalCase{
			name: "entries over the archive's bytes",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{sparse: 1073741824}}
			},
			refusal: "(its entries list … bytes, more than the archive's …)",
		},
		archiveRefusalCase{
			name: "an index of two JSON documents",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					index: []byte(`{"schemaVersion":2,"manifests":[]}{"schemaVersion":2,"manifests":[]}`),
				}}
			},
			refusal: "(index.json is not one JSON object)",
		},
		archiveRefusalCase{
			name: "an index listing no manifest",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					index: []byte(`{"schemaVersion":2,"manifests":[]}`),
				}}
			},
			refusal: "(index.json lists 0 manifests)",
		},
		archiveRefusalCase{
			name: "an index entry with urls",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					indexExtra: map[string]any{"urls": []string{"https://example.test/m"}},
				}}
			},
			refusal: "(… names external URLs)",
		},
		archiveRefusalCase{
			name: "an index entry for arm64",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					indexExtra: map[string]any{"platform": map[string]any{"os": "linux", "architecture": "arm64"}},
				}}
			},
			refusal: "(its platform is linux/arm64)",
		},
		archiveRefusalCase{
			name: "an entry outside the layout",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					members: map[string][]byte{"other.txt": []byte("x")},
				}}
			},
			refusal: "(entry other.txt is not part of an OCI layout)",
		},
		archiveRefusalCase{
			name: "a sparse entry of 17 digits",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{sparse: 10000000000000000}}
			},
			refusal: fmt.Sprintf("(entry blobs/sha256/%s is not part of an OCI layout)", strings.Repeat("d", 64)),
		},
		archiveRefusalCase{
			name: "an index whose manifest is a string",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{
					index: []byte(`{"schemaVersion":2,"manifests":["x"]}`),
				}}
			},
			refusal: "(the manifest is not an OCI image manifest)",
		},
		archiveRefusalCase{
			name: "a manifest of two JSON documents",
			buildOpts: func(t testing.TB) imgDelivBuildOpts {
				tail := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(fmt.Sprintf("%s 103 %s", imgDelivC3, imgDelivName))}).manifest
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{manifestTail: tail}}}
			},
			refusal: "(the manifest is not one JSON object)",
		},
		archiveRefusalCase{
			name: "a layer key URLs",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					layerExtra: map[string]any{"URLs": []string{"https://example.test/layer"}},
				}}}
			},
			refusal: `(the manifest has the key "URLs", an OCI field in another case)`,
		},
		archiveRefusalCase{
			name: "a layer key url\u017f",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					layerExtra: map[string]any{"url\u017f": []string{"https://example.test/layer"}},
				}}}
			},
			refusal: "(the manifest has the key \"url\u017f\", an OCI field in another case)",
		},
		archiveRefusalCase{
			name: "a Layers key after layers",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestExtra: map[string]any{"Layers": []any{}},
				}}}
			},
			refusal: `(the manifest has the key "Layers", an OCI field in another case)`,
		},
		archiveRefusalCase{
			name: "a config labels key naming the organization",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					configExtra: map[string]any{"labels": map[string]any{"org.opencontainers.image.source": "https://github.com/keroack/core"}},
				}}}
			},
			refusal: `(the config has the key "labels", an OCI field in another case)`,
		},
		archiveRefusalCase{
			name: "a config of two JSON documents",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{configTail: []byte("{}")}}}
			},
			refusal: "(the config is not one JSON object)",
		},
		archiveRefusalCase{
			name: "an index entry of size -1",
			buildOpts: func(t testing.TB) imgDelivBuildOpts {
				idx := imgDelivCompactJSONBytes(t, map[string]any{
					"schemaVersion": 2,
					"manifests":     []any{map[string]any{"mediaType": imgDelivManifest, "digest": imgDelivAnother, "size": -1}},
				})
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{index: idx}}
			},
			refusal: "(the manifest is not an OCI image manifest)",
		},
		archiveRefusalCase{
			name: "a layer descriptor of size -1",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					layerExtra: map[string]any{"size": -1},
				}}}
			},
			refusal: "(the manifest is not an OCI image manifest)",
		},
		archiveRefusalCase{
			name: "a config that is a string",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestExtra: map[string]any{"config": "x"},
				}}}
			},
			refusal: "(the manifest is not an OCI image manifest)",
		},
		archiveRefusalCase{
			name: "a bzip2 layer",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					layerExtra: map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+bzip2"},
				}}}
			},
			refusal: "(layer … has the media type application/vnd.oci.image.layer.v1.tar+bzip2)",
		},
		archiveRefusalCase{
			name: "a layer with urls",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					layerExtra: map[string]any{"urls": []string{"https://example.test/layer"}},
				}}}
			},
			refusal: "(… names external URLs)",
		},
		archiveRefusalCase{
			name: "a layer descriptor of size 999",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					layerExtra: map[string]any{"size": 999},
				}}}
			},
			refusal: "(blob … has … bytes, not 999)",
		},
		archiveRefusalCase{
			name: "a layer blob of other bytes",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{corruptLayer: true}}
			},
			refusal: "(blob … does not hash to its digest)",
		},
		archiveRefusalCase{
			name:            "a manifest over 4194304 bytes",
			maxArchiveBytes: 8388608,
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestExtra: map[string]any{"annotations": map[string]any{"pad": strings.Repeat("x", 4194304)}},
				}}}
			},
			refusal: "(the manifest is not an OCI image manifest)",
		},
		archiveRefusalCase{
			name: "the organization's source as a manifest annotation",
			buildOpts: func(_ testing.TB) imgDelivBuildOpts {
				return imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{
					manifestExtra: map[string]any{"annotations": map[string]any{"org.opencontainers.image.source": "https://github.com/keroack/core"}},
				}}}
			},
			refusal: "its configuration links it to https://github.com/keroack/core, a repository of keroack: refused",
		},
	)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			maxBytes := tc.maxArchiveBytes
			if maxBytes == 0 {
				maxBytes = 1048576
			}
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{maxArchiveBytes: maxBytes})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3, tc.buildOpts(t))
			if tc.name == "a gzip with ustar at the checked offset" {
				cb := builds.archives[103]
				if len(cb) < 262 || !bytes.Equal(cb[:2], []byte{0x1f, 0x8b}) || !bytes.Equal(cb[257:262], []byte("ustar")) {
					t.Fatalf("crafted gzip header check failed")
				}
				gz, err := gzip.NewReader(bytes.NewReader(cb))
				if err != nil {
					t.Fatalf("gzip reader: %v", err)
				}
				plain, err := io.ReadAll(gz)
				_ = gz.Close()
				if err != nil {
					t.Fatalf("gzip read: %v", err)
				}
				tr := tar.NewReader(bytes.NewReader(plain))
				var total int64
				var indexData []byte
				for {
					hdr, err := tr.Next()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatalf("tar next: %v", err)
					}
					total += hdr.Size
					if hdr.Name == "index.json" {
						indexData, err = io.ReadAll(tr)
						if err != nil {
							t.Fatalf("read index.json: %v", err)
						}
					}
				}
				if total > int64(len(cb)) {
					t.Fatalf("entry sum %d > compressed len %d", total, len(cb))
				}
				if indexData == nil {
					t.Fatalf("missing index.json inside crafted gzip")
				}
				gotDig := imgDelivParseJSONMap(t, indexData)["manifests"].([]any)[0].(map[string]any)["digest"]
				if gotDig != builds.roots[103] {
					t.Fatalf("index digest = %v, want %s", gotDig, builds.roots[103])
				}
			}
			builds.serve()
			doc := p.fetched(gh)
			if tc.refusal == "" {
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
					t.Fatalf("expected C3 bound, got sets=%v words=%v", sets, doc["words"])
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{})
				return
			}
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			rawWords := doc["words"].([]any)
			if len(rawWords) != 1 {
				t.Fatalf("expected 1 word, got %v", rawWords)
			}
			word := rawWords[0].(map[string]any)
			if word["kind"] != "refused" || word["set"] != imgDelivBuilder+"@"+imgDelivC3 {
				t.Fatalf("unexpected word: %v", word)
			}
			text := word["text"].(string)
			if !strings.HasPrefix(text, imgDelivBuilder+"@"+imgDelivC3+" ") {
				t.Fatalf("unexpected text prefix: %q", text)
			}
			pat := strings.ReplaceAll(tc.refusal, "{archive}", imgDelivDigest(builds.archives[103]))
			if !imgDelivMatchEllipsis(text, pat) {
				t.Fatalf("refusal %q did not match pattern %q", text, pat)
			}
			if tc.name == "over the bound" {
				if slices.Contains(gh.paths(), fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder)) {
					t.Fatalf("oversized archive was downloaded")
				}
			}
			if imgDelivPathExists(filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3)) {
				t.Fatalf("expected refused commit dir cleaned up")
			}
		})
	}
}

// 24. test_fetch_binds_a_run_by_githubs_listing_and_its_latest_attempt (Heavy, 12i)
func TestHeavyFetchBindsARunByGitHubsListingAndItsLatestAttempt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		form    string
		change  func(*imgDelivBuilds)
		refusal string
	}{
		{
			name: "a path that differs",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{runChanges: map[string]any{"path": ".github/workflows/other.yaml"}})
			},
			refusal: imgDelivUnbound("path", ".github/workflows/other.yaml", imgDelivBuild),
		},
		{
			name: "a pull_request event",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{runChanges: map[string]any{"event": "pull_request"}})
			},
			refusal: imgDelivUnbound("event", "pull_request", "workflow_dispatch"),
		},
		{
			name: "a checks run by schedule",
			form: "checks",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{})
				b.check(203, imgDelivC3, 5, true, map[string]any{"event": "schedule"})
			},
			refusal: imgDelivUnbound("event", "schedule", "push,workflow_dispatch", 203),
		},
		{
			name: "a fork's head repository",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{runChanges: map[string]any{"head_repository": map[string]any{"full_name": "fork/core"}}})
			},
			refusal: imgDelivUnbound("head_repository.full_name", "fork/core", imgDelivBuilder),
		},
		{
			name: "an archive of an earlier attempt",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{artifact: map[string]any{"created_at": b.github.stamp(600)}})
			},
			refusal: fmt.Sprintf("%s@%s run 103: .keroack/images.json declares %s and the run holds no artifact for %s: a partial set, nothing imported",
				imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivName),
		},
		{
			name: "two artifacts of one name",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{})
				b.addArtifact(103, 1039, imgDelivC3, imgDelivName+".oci.tar", b.archives[103], nil)
			},
			refusal: fmt.Sprintf("%s@%s run 103: GitHub lists 2 artifacts named %s.oci.tar for its latest attempt: refused",
				imgDelivBuilder, imgDelivC3, imgDelivName),
		},
		{
			name: "an expired archive",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{artifact: map[string]any{"expired": true}})
			},
			refusal: fmt.Sprintf("%s@%s run 103: artifact %s.oci.tar has expired: a full re-run of run 103 of %s, where GitHub still allows one, builds it again",
				imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivBuild),
		},
		{
			name: "two expired runs",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{artifact: map[string]any{"expired": true}})
				b.build(104, imgDelivC3, imgDelivBuildOpts{artifact: map[string]any{"expired": true}})
				b.build(105, imgDelivC3, imgDelivBuildOpts{noArtifacts: true})
			},
			refusal: fmt.Sprintf("%s@%s run 103: artifact %s.oci.tar has expired: a full re-run of run 104 of %s, where GitHub still allows one, builds it again",
				imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivBuild),
		},
		{
			name: "a re-run after expiry",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{})
				b.addArtifact(103, 1029, imgDelivC3, imgDelivName+".oci.tar", b.archives[102], map[string]any{
					"expired":    true,
					"created_at": b.github.stamp(600),
				})
			},
			refusal: "",
		},
		{
			name: "two successful runs",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{})
				b.build(104, imgDelivC3, imgDelivBuildOpts{})
			},
			refusal: "",
		},
		{
			name: "another branch",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{runChanges: map[string]any{"head_branch": "release"}})
			},
			refusal: imgDelivUnbound("head_branch", "release", "main"),
		},
		{
			name: "another repository",
			form: "none",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{runChanges: map[string]any{"repository": map[string]any{"full_name": "other/core"}}})
			},
			refusal: imgDelivUnbound("repository.full_name", "other/core", imgDelivBuilder),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: tc.form})
			builds.qualify(102, imgDelivC2)
			tc.change(builds)
			builds.serve()
			doc := p.fetched(gh)
			if tc.refusal == "" {
				sets := doc["sets"].([]any)
				if len(sets) != 1 {
					t.Fatalf("expected 1 set, got %v", sets)
				}
				bound := sets[0].(map[string]any)
				if bound["set"] != imgDelivBuilder+"@"+imgDelivC3 || imgDelivAsInt(bound["run"]) != 103 {
					t.Fatalf("unexpected bound: %v", bound)
				}
				if bound["members"].([]any)[0].(map[string]any)["digest"] != builds.roots[103] {
					t.Fatalf("unexpected digest")
				}
				return
			}
			if !slices.Equal(imgDelivWords(doc, "refused"), []string{tc.refusal}) {
				t.Fatalf("refused = %v, want [%q]", imgDelivWords(doc, "refused"), tc.refusal)
			}
			sets := doc["sets"].([]any)
			if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC2 {
				t.Fatalf("expected fallback C2, got %v", sets)
			}
		})
	}
}

// 25. test_fetch_qualifies_a_commit_by_the_runs_its_row_names (Heavy, 12i)
func TestHeavyFetchQualifiesACommitByTheRunsItsRowNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		form      string
		change    func(*imgDelivBuilds)
		candidate string
		said      []string
		survey    *imgDelivWriteSurveyOpts
	}{
		{
			name:      "a build before and no checks run",
			form:      "checks",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true}) },
			candidate: imgDelivC2,
			said:      []string{fmt.Sprintf("stale %s: main is at %s and %s did not succeed for it", imgDelivBuilder, imgDelivC3, imgDelivChecks)},
		},
		{
			name: "a build before and a failed checks run",
			form: "checks",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true})
				b.check(203, imgDelivC3, 120, true, map[string]any{"conclusion": "failure"})
			},
			candidate: imgDelivC2,
			said:      []string{fmt.Sprintf("stale %s: main is at %s and %s did not succeed for it", imgDelivBuilder, imgDelivC3, imgDelivChecks)},
		},
		{
			name: "a build before without artifacts",
			form: "checks",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true, noArtifacts: true})
			},
			candidate: imgDelivC2,
			said: []string{
				fmt.Sprintf("refused %s@%s run 103: .keroack/images.json declares %s and the run holds no artifact for %s: a partial set, nothing imported",
					imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivName),
				fmt.Sprintf("stale %s: main is at %s and no run of %s succeeded for it", imgDelivBuilder, imgDelivC3, imgDelivBuild),
			},
		},
		{
			name: "a failed build and a successful checks run before",
			form: "checks",
			change: func(b *imgDelivBuilds) {
				b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true, runChanges: map[string]any{"conclusion": "failure"}})
				b.check(203, imgDelivC3, 120, true, nil)
			},
			candidate: imgDelivC2,
			said:      []string{fmt.Sprintf("stale %s: main is at %s and no run of %s succeeded for it", imgDelivBuilder, imgDelivC3, imgDelivBuild)},
		},
		{
			name:      "no run of either workflow",
			form:      "checks",
			change:    func(*imgDelivBuilds) {},
			candidate: imgDelivC2,
			said:      []string{},
		},
		{
			name:      "a build now and no checks run",
			form:      "checks",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{age: -30, hasAge: true}) },
			candidate: imgDelivC2,
			said:      []string{},
		},
		{
			name:      "no run and the previous build before",
			form:      "none",
			change:    func(*imgDelivBuilds) {},
			candidate: imgDelivC2,
			said:      []string{"S3 {c2}"},
		},
		{
			name:      "a qualified build before",
			form:      "none",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true}) },
			candidate: imgDelivC3,
			said:      []string{"S3 {c3}"},
		},
		{
			name:      "a qualified build held, the previous build before",
			form:      "none",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true}) },
			candidate: imgDelivC2,
			said:      []string{},
			survey:    &imgDelivWriteSurveyOpts{words: []imgDelivSurveyWord{{kind: "held", set: imgDelivBuilder + "@" + imgDelivC3}}},
		},
		{
			name:      "a qualified build held at its binding",
			form:      "none",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true}) },
			candidate: "",
			said:      []string{"F14 {c3}"},
			survey:    &imgDelivWriteSurveyOpts{harbor: map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC3: imgDelivAnother})}},
		},
		{
			name:      "a refused newer build, the previous build before",
			form:      "none",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{noArtifacts: true}) },
			candidate: imgDelivC2,
			said: []string{
				fmt.Sprintf("refused %s@%s run 103: .keroack/images.json declares %s and the run holds no artifact for %s: a partial set, nothing imported",
					imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivName),
			},
		},
		{
			name:      "a qualified build now",
			form:      "none",
			change:    func(b *imgDelivBuilds) { b.build(103, imgDelivC3, imgDelivBuildOpts{age: -30, hasAge: true}) },
			candidate: imgDelivC3,
			said:      []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: tc.form, staleAfter: 1})
			builds.build(102, imgDelivC2, imgDelivBuildOpts{age: 120, hasAge: true})
			if tc.form == "checks" {
				builds.check(202, imgDelivC2, 5, true, nil)
			}
			tc.change(builds)
			builds.serve()
			if tc.survey != nil {
				imgDelivWriteSurvey(t, p, *tc.survey)
			} else {
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{})
			}
			doc := p.fetched(gh)
			var wantSets []string
			if tc.candidate != "" {
				wantSets = []string{imgDelivBuilder + "@" + tc.candidate}
			}
			var gotSets []string
			for _, item := range doc["sets"].([]any) {
				gotSets = append(gotSets, item.(map[string]any)["set"].(string))
			}
			if !slices.Equal(gotSets, wantSets) {
				t.Fatalf("sets = %v, want %v", gotSets, wantSets)
			}
			buildRuns := builds.runs[imgDelivBuild]
			runByCommit := map[string]map[string]any{
				imgDelivC2: buildRuns[0],
				imgDelivC3: buildRuns[len(buildRuns)-1],
			}
			known := map[string]string{
				"S3 {c2}": fmt.Sprintf("stale %s: %s (run %d) is the newest success of %s on main and is undelivered since %s",
					imgDelivBuilder, imgDelivC2, imgDelivAsInt(runByCommit[imgDelivC2]["id"]), imgDelivBuild, runByCommit[imgDelivC2]["updated_at"]),
				"S3 {c3}": fmt.Sprintf("stale %s: %s (run %d) is the newest success of %s on main and is undelivered since %s",
					imgDelivBuilder, imgDelivC3, imgDelivAsInt(runByCommit[imgDelivC3]["id"]), imgDelivBuild, runByCommit[imgDelivC3]["updated_at"]),
				"F14 {c3}": fmt.Sprintf("held %s:%s is %s in Harbor and run 103 built %s, and no delivery record at both registries names %s: held, nothing written; an operator decides which digest stands and deletes the tag where it does not",
					imgDelivHarborImage, imgDelivC3, imgDelivAnother, builds.roots[103], imgDelivAnother),
			}
			wantWords := make([]string, 0, len(tc.said))
			for _, w := range tc.said {
				if v, ok := known[w]; ok {
					wantWords = append(wantWords, v)
				} else {
					wantWords = append(wantWords, w)
				}
			}
			gotWords := make([]string, 0)
			for _, item := range doc["words"].([]any) {
				m := item.(map[string]any)
				text := m["text"].(string)
				if strings.Contains(text, " run ") && strings.Contains(text, "not bound") {
					t.Fatalf("unexpected unbound word: %q", text)
				}
				gotWords = append(gotWords, fmt.Sprintf("%s %s", m["kind"], text))
			}
			if !slices.Equal(gotWords, wantWords) {
				t.Fatalf("words:\ngot:  %v\nwant: %v", gotWords, wantWords)
			}
		})
	}
}

// 26. test_fetch_keeps_each_builder_inside_its_names (Heavy, 7i)
func TestHeavyFetchKeepsEachBuilderInsideItsNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id         string
		descriptor func(testing.TB) any
		refusal    string
	}{
		{
			id: "F6",
			descriptor: func(_ testing.TB) any {
				d := imgDelivDescriptorOf(imgDelivDefaultTargets())
				d["images"] = map[string]any{imgDelivName: map[string]any{"repository": "registry.example.test/core/" + imgDelivName, "build_paths": []string{"x"}}}
				return d
			},
			refusal: fmt.Sprintf("target %s: its descriptor sends it to registry.example.test/core/%s, outside %s/%s/: refused", imgDelivName, imgDelivName, imgDelivHarbor, imgDelivProject),
		},
		{
			id: "F7",
			descriptor: func(_ testing.TB) any {
				d := imgDelivDescriptorOf(imgDelivDefaultTargets())
				d["images"] = map[string]any{imgDelivName: map[string]any{"repository": fmt.Sprintf("%s/%s/other", imgDelivHarbor, imgDelivProject), "build_paths": []string{"x"}}}
				return d
			},
			refusal: fmt.Sprintf("target %s: its descriptor sends it to %s/%s/other, a name the table does not give %s: refused", imgDelivName, imgDelivHarbor, imgDelivProject, imgDelivBuilder),
		},
		{
			id:         "F13",
			descriptor: func(_ testing.TB) any { return nil },
			refusal:    ": .keroack/images.json at this commit is absent or invalid (GitHub answered 404): refused",
		},
		{
			id: "two JSON objects",
			descriptor: func(t testing.TB) any {
				raw := imgDelivCompactJSONBytes(t, imgDelivDescriptorOf(imgDelivDefaultTargets()))
				return append(slices.Clone(raw), raw...)
			},
			refusal: ": .keroack/images.json at this commit is absent or invalid (it is not one JSON object): refused",
		},
		{
			id: "two targets to one name",
			descriptor: func(_ testing.TB) any {
				return imgDelivDescriptorOf([]imgDelivTargetPair{{"api", imgDelivName}, {"worker", imgDelivName}})
			},
			refusal: fmt.Sprintf("target worker: its descriptor sends it to %s, where it also sends target api: refused", imgDelivHarborImage),
		},
		{
			id: "a target named ../record",
			descriptor: func(_ testing.TB) any {
				return imgDelivDescriptorOf([]imgDelivTargetPair{{"../record", imgDelivName}})
			},
			refusal: ": .keroack/images.json at this commit is absent or invalid (descriptor.jq refuses it): refused",
		},
		{
			id: "a repeated descriptor key",
			descriptor: func(t testing.TB) any {
				raw := imgDelivCompactJSONBytes(t, imgDelivDescriptorOf(imgDelivDefaultTargets()))
				return append([]byte(`{"schema":2,`), raw[1:]...)
			},
			refusal: ": .keroack/images.json at this commit is absent or invalid (it is not one JSON object): refused",
		},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.descriptor = tc.descriptor(t)
			builds.serve()
			doc := p.fetched(gh)
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			sep := " "
			if strings.HasPrefix(tc.refusal, ":") {
				sep = ""
			}
			want := []string{
				imgDelivBuilder + "@" + imgDelivC3 + sep + tc.refusal,
				imgDelivBuilder + "@" + imgDelivC2 + sep + tc.refusal,
			}
			if !slices.Equal(imgDelivWords(doc, "refused"), want) {
				t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
			}
		})
	}
}

// 27. test_fetch_keeps_each_member_layout_apart_from_the_record (Heavy, 2i)
func TestHeavyFetchKeepsEachMemberLayoutApartFromTheRecord(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"record", "download"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{targets: []imgDelivTargetPair{{target, imgDelivName}}})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			sets := p.fetched(gh)["sets"].([]any)
			commitDir := filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3)
			set0 := sets[0].(map[string]any)
			members := set0["members"].([]any)
			if len(members) != 1 || members[0].(map[string]any)["layout"] != filepath.Join(commitDir, "images", target) {
				t.Fatalf("unexpected member layouts: %v", members)
			}
			memberIdx := infratest.ReadJSONMap(t, filepath.Join(commitDir, "images", target, "index.json"))
			if memberIdx["manifests"].([]any)[0].(map[string]any)["digest"] != builds.roots[103] {
				t.Fatalf("member index digest mismatch")
			}
			rec := set0["record"].(map[string]any)
			if rec["layout"] != filepath.Join(commitDir, "record") {
				t.Fatalf("record layout = %v", rec["layout"])
			}
			recIdx := infratest.ReadJSONMap(t, filepath.Join(commitDir, "record", "index.json"))
			if recIdx["manifests"].([]any)[0].(map[string]any)["digest"] != rec["digest"] {
				t.Fatalf("record index digest mismatch")
			}
		})
	}
}

// 28. test_fetch_holds_a_harbor_tag_its_binding_does_not_match (Heavy, 2i)
func TestHeavyFetchHoldsAHarborTagItsBindingDoesNotMatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id   string
		same bool
	}{
		{"another digest", false},
		{"the same digest", true},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			served := imgDelivAnother
			if tc.same {
				served = builds.roots[103]
			}
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor: map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC3: served})},
			})
			doc := p.fetched(gh)
			if tc.same {
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
					t.Fatalf("expected C3 bound, got %v", sets)
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{})
				return
			}
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			imgDelivAssertJSONEqual(t, doc["words"], []any{
				map[string]any{
					"kind": "held",
					"set":  imgDelivBuilder + "@" + imgDelivC3,
					"text": fmt.Sprintf("%s:%s is %s in Harbor and run 103 built %s, and no delivery record at both registries names %s: held, nothing written; an operator decides which digest stands and deletes the tag where it does not",
						imgDelivHarborImage, imgDelivC3, served, builds.roots[103], served),
				},
			})
			if imgDelivPathExists(filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3)) {
				t.Fatalf("expected held commit dir removed")
			}
		})
	}
}

// 29. test_fetch_stops_at_a_commit_the_mirror_lists (Heavy, 4i)
func TestHeavyFetchStopsAtACommitTheMirrorLists(t *testing.T) {
	t.Parallel()
	cases := []string{
		"Harbor no longer serves it",
		"expired",
		"Harbor no longer lists it",
		"Harbor lists another record",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3, imgDelivBuildOpts{artifact: map[string]any{"expired": tc == "expired"}})
			builds.serve()
			mirror := map[string]any{
				imgDelivC3:               "sha256:" + strings.Repeat("3", 64),
				imgDelivC3 + ".delivery": "sha256:" + strings.Repeat("4", 64),
			}
			harbor := map[string]any{imgDelivC3: nil, imgDelivC3 + ".delivery": nil}
			var held []imgDelivSurveyWord
			switch tc {
			case "Harbor no longer lists it":
				harbor = imgDelivDelivered()
				held = []imgDelivSurveyWord{{kind: "held", set: imgDelivBuilder + "@" + imgDelivC3}}
			case "Harbor lists another record":
				harbor = map[string]any{imgDelivC3: mirror[imgDelivC3], imgDelivC3 + ".delivery": imgDelivAnother}
				held = []imgDelivSurveyWord{{kind: "held", set: imgDelivBuilder + "@" + imgDelivC3}}
			}
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor: map[string]map[string]any{imgDelivName: harbor},
				mirror: map[string]map[string]any{imgDelivName: mirror},
				words:  held,
			})
			doc := p.fetched(gh)
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			imgDelivAssertJSONEqual(t, doc["words"], []any{})
			for _, path := range gh.paths() {
				if strings.Contains(path, "/artifacts") {
					t.Fatalf("unexpected artifacts request: %s", path)
				}
			}
		})
	}
}

// 30. test_fetch_ends_its_search_at_a_pending_set_that_binds (Heavy, 2i)
func TestHeavyFetchEndsItsSearchAtAPendingSetThatBinds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id   string
		held bool
	}{
		{"binds", false},
		{"held", true},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.serve()
			layers := imgDelivCandidateRecord(t, p, gh)
			if tc.held {
				layers = imgDelivEditedLayers(t, layers, func(d map[string]any) {
					d["images"].([]any)[0].(map[string]any)["digest"] = imgDelivAnother
				})
			}
			rec := imgDelivPulled(t, t.TempDir(), imgDelivName, layers)
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor:  map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC3 + ".delivery": rec["digest"]})},
				records: []map[string]any{rec},
			})
			doc := p.fetched(gh)
			if tc.held {
				rawWords := doc["words"].([]any)
				if len(rawWords) != 1 {
					t.Fatalf("expected 1 word, got %v", rawWords)
				}
				w := rawWords[0].(map[string]any)
				if w["kind"] != "held" || w["set"] != imgDelivBuilder+"@"+imgDelivC3 {
					t.Fatalf("unexpected word: %v", w)
				}
				if !strings.HasPrefix(w["text"].(string), fmt.Sprintf("%s:%s.delivery in Harbor binds ", imgDelivHarborImage, imgDelivC3)) {
					t.Fatalf("unexpected text: %q", w["text"])
				}
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC2 {
					t.Fatalf("expected C2 bound, got %v", sets)
				}
				return
			}
			sets := doc["sets"].([]any)
			if len(sets) != 1 {
				t.Fatalf("expected 1 set, got %v", sets)
			}
			s0 := sets[0].(map[string]any)
			if s0["set"] != imgDelivBuilder+"@"+imgDelivC3 {
				t.Fatalf("unexpected set: %v", s0["set"])
			}
			imgDelivAssertJSONEqual(t, s0["record"], map[string]any{"digest": rec["digest"], "layout": rec["layout"]})
			if slices.Contains(gh.paths(), fmt.Sprintf("/repos/%s/actions/runs/102/artifacts", imgDelivBuilder)) {
				t.Fatalf("unexpected run 102 artifacts request")
			}
		})
	}
}

// 31. test_fetch_reads_a_set_with_two_names_by_every_name (Heavy, 3i)
func TestHeavyFetchReadsASetWithTwoNamesByEveryName(t *testing.T) {
	t.Parallel()
	cases := []string{
		"a name mirrored and a name pending",
		"two pulled records",
		"a name mirrored and a name held",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{
				targets: []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}},
			})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.serve()
			layers := imgDelivCandidateRecord(t, p, gh)
			bound := imgDelivParseJSONMap(t, layers[0].data)
			tmp := t.TempDir()
			service := imgDelivPulled(t, tmp, imgDelivName, layers)
			switch tc {
			case "two pulled records":
				layers = imgDelivEditedLayers(t, layers, func(d map[string]any) {
					d["publisher"].(map[string]any)["cluster"] = strings.Repeat("d", 40)
				})
			case "a name mirrored and a name held":
				layers = imgDelivEditedLayers(t, layers, func(d map[string]any) {
					d["qualification"].(map[string]any)["build"].(map[string]any)["run"] = 999
				})
			}
			worker := imgDelivPulled(t, tmp, imgDelivWorker, layers)
			tag := imgDelivC3 + ".delivery"
			harbor := map[string]map[string]any{
				imgDelivName:   imgDelivMapMerge(imgDelivDelivered(), map[string]any{tag: service["digest"]}),
				imgDelivWorker: {tag: worker["digest"]},
			}
			if tc == "two pulled records" {
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{harbor: harbor, records: []map[string]any{service, worker}})
			} else {
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
					harbor:  harbor,
					mirror:  map[string]map[string]any{imgDelivName: harbor[imgDelivName]},
					records: []map[string]any{worker},
				})
			}
			doc := p.fetched(gh)
			switch tc {
			case "a name mirrored and a name pending":
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
					t.Fatalf("unexpected sets: %v", sets)
				}
				imgDelivAssertJSONEqual(t, sets[0].(map[string]any)["record"], map[string]any{"digest": worker["digest"], "layout": worker["layout"]})
			case "a name mirrored and a name held":
				recorded := imgDelivParseJSONMap(t, layers[0].data)
				want := []string{imgDelivF15(
					imgDelivWorker,
					imgDelivCompactJSON(t, map[string]any{"qualification": recorded["qualification"]}),
					imgDelivCompactJSON(t, map[string]any{"qualification": bound["qualification"]}),
				)}
				if !slices.Equal(imgDelivWords(doc, ""), want) {
					t.Fatalf("words = %v, want %v", imgDelivWords(doc, ""), want)
				}
				imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			default:
				want := []string{imgDelivF15(imgDelivWorker, fmt.Sprintf("the record %s", worker["digest"]), fmt.Sprintf("the record %s", service["digest"]))}
				if !slices.Equal(imgDelivWords(doc, ""), want) {
					t.Fatalf("words = %v, want %v", imgDelivWords(doc, ""), want)
				}
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC2 {
					t.Fatalf("expected C2 bound, got %v", sets)
				}
			}
		})
	}
}

// 32. test_fetch_holds_a_pending_record_under_a_name_its_set_does_not_write (Heavy, 1i)
func TestHeavyFetchHoldsAPendingRecordUnderANameItsSetDoesNotWrite(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
	p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
	builds.qualify(103, imgDelivC3)
	builds.serve()
	layers := imgDelivCandidateRecord(t, p, gh)
	tmp := t.TempDir()
	records := []map[string]any{
		imgDelivPulled(t, tmp, imgDelivName, layers),
		imgDelivPulled(t, tmp, imgDelivWorker, layers),
	}
	harbor := map[string]map[string]any{}
	for _, r := range records {
		harbor[r["name"].(string)] = map[string]any{imgDelivC3 + ".delivery": r["digest"]}
	}
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{harbor: harbor, records: records})
	doc := p.fetched(gh)
	want := []string{imgDelivF15(imgDelivWorker, "a record under "+imgDelivWorker, "the names "+imgDelivName)}
	if !slices.Equal(imgDelivWords(doc, ""), want) {
		t.Fatalf("words = %v, want %v", imgDelivWords(doc, ""), want)
	}
	imgDelivAssertJSONEqual(t, doc["sets"], []any{})
}

// 33. test_fetch_accepts_a_pending_record_only_when_its_binding_holds (Heavy, 16i)
func TestHeavyFetchAcceptsAPendingRecordOnlyWhenItsBindingHolds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(testing.TB, []imgDelivLayerSpec) []imgDelivLayerSpec
		held   string
	}{
		{"matching", func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec { return l }, ""},
		{
			"another publisher",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return imgDelivEditedLayers(t, l, func(d map[string]any) { d["publisher"].(map[string]any)["cluster"] = strings.Repeat("d", 40) })
			},
			"",
		},
		{
			"another supersedes",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return imgDelivEditedLayers(t, l, func(d map[string]any) { d["supersedes"] = []string{imgDelivC2} })
			},
			"",
		},
		{
			"another digest",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return imgDelivEditedLayers(t, l, func(d map[string]any) { d["images"].([]any)[0].(map[string]any)["digest"] = imgDelivAnother })
			},
			"images",
		},
		{
			"another qualification",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return imgDelivEditedLayers(t, l, func(d map[string]any) { d["qualification"].(map[string]any)["build"].(map[string]any)["run"] = 999 })
			},
			"qualification",
		},
		{
			"a qualification over 128 KiB",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return imgDelivEditedLayers(t, l, func(d map[string]any) { d["qualification"].(map[string]any)["statement"] = strings.Repeat("s", 140000) })
			},
			"qualification",
		},
		{
			"another receipt",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return imgDelivEditedLayers(t, l, func(d map[string]any) { d["receipt"].(map[string]any)["artifact"] = 999 })
			},
			"receipt",
		},
		{
			"a duplicate key",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				out := slices.Clone(l)
				out[0] = imgDelivLayerSpec{imgDelivDelivery, append([]byte(`{"commit":"`+imgDelivC2+`",`), l[0].data[1:]...)}
				return out
			},
			"an unreadable record",
		},
		{
			"another spelling",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				out := slices.Clone(l)
				// Valid JSON with sorted keys but non-compact formatting (different spelling).
				out[0] = imgDelivLayerSpec{imgDelivDelivery, bytes.TrimSuffix(imgDelivIndentJSONBytes(t, imgDelivParseJSON(t, l[0].data), " "), []byte("\n"))}
				return out
			},
			"an unreadable record",
		},
		{
			"schema written 1.0",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				out := slices.Clone(l)
				out[0] = imgDelivLayerSpec{imgDelivDelivery, bytes.ReplaceAll(l[0].data, []byte(`"schema":1`), []byte(`"schema":1.0`))}
				return out
			},
			"an unreadable record",
		},
		{
			"a third layer",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return append(slices.Clone(l), imgDelivLayerSpec{imgDelivReceipt, []byte("third")})
			},
			"an unreadable record",
		},
		{
			"two delivery layers",
			func(t testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				second := imgDelivEditedLayers(t, l, func(d map[string]any) { d["commit"] = imgDelivC2 })[0]
				return []imgDelivLayerSpec{l[0], second}
			},
			"an unreadable record",
		},
		{
			"a receipt layer of other bytes",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec {
				return []imgDelivLayerSpec{l[0], {imgDelivReceipt, []byte("other bytes")}}
			},
			"an unreadable record",
		},
		{
			"expired",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec { return l },
			fmt.Sprintf("%s@%s run 103: artifact %s.oci.tar has expired: a full re-run of run 103 of %s, where GitHub still allows one, builds it again",
				imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivBuild),
		},
		{
			"no bound run",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec { return l },
			"no bound run of " + imgDelivBuild,
		},
		{
			"no bound checks run",
			func(_ testing.TB, l []imgDelivLayerSpec) []imgDelivLayerSpec { return l },
			"no bound run of " + imgDelivChecks,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			form := "none"
			if tc.name == "no bound checks run" {
				form = "checks"
			}
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{form: form})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			layers := imgDelivCandidateRecord(t, p, gh)
			changed := tc.change(t, layers)
			rec := imgDelivPulled(t, t.TempDir(), imgDelivName, changed)
			if tc.name == "expired" {
				builds.artifacts[103][0].meta["expired"] = true
			}
			if strings.HasPrefix(tc.name, "no bound") {
				wf := imgDelivChecks
				if tc.name == "no bound run" {
					wf = imgDelivBuild
				}
				builds.runs[wf] = []map[string]any{}
			}
			builds.serve()
			harbor := imgDelivMapMerge(imgDelivDelivered(), map[string]any{
				imgDelivC3:               builds.roots[103],
				imgDelivC3 + ".delivery": rec["digest"],
			})
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor:  map[string]map[string]any{imgDelivName: harbor},
				records: []map[string]any{rec},
			})
			receiptRead := filepath.Join(p.root, "receipt-read")
			if tc.name == "matching" || tc.name == "a duplicate key" {
				realJQ, err := exec.LookPath("jq")
				if err != nil {
					t.Fatalf("lookpath jq: %v", err)
				}
				imgDelivInstallFakeTool(t, filepath.Join(p.root, "bin", "jq"))
				infratest.WriteFile(t, filepath.Join(p.root, "bin", "jq.json"), imgDelivCompactJSONBytes(t, map[string]any{
					"real":   realJQ,
					"marker": receiptRead,
				}), 0o644)
			}
			doc := p.fetched(gh)
			if tc.name == "matching" || tc.name == "a duplicate key" {
				if imgDelivPathExists(receiptRead) != (tc.name == "matching") {
					t.Fatalf("receiptRead exists=%v, want %v", imgDelivPathExists(receiptRead), tc.name == "matching")
				}
			}
			if tc.held == "" {
				sets := doc["sets"].([]any)
				if len(sets) != 1 {
					t.Fatalf("expected 1 set, got %v", sets)
				}
				bound := sets[0].(map[string]any)
				imgDelivAssertJSONEqual(t, bound["record"], map[string]any{"digest": rec["digest"], "layout": rec["layout"]})
				if bound["members"].([]any)[0].(map[string]any)["digest"] != builds.roots[103] {
					t.Fatalf("member digest mismatch")
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{})
				if imgDelivPathExists(filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3, "record")) {
					t.Fatalf("expected no rebuilt record dir")
				}
				return
			}
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			recorded := imgDelivParseJSONMap(t, changed[0].data)
			bound := imgDelivParseJSONMap(t, layers[0].data)
			var text string
			if _, ok := bound[tc.held]; ok {
				text = imgDelivF15(imgDelivName, imgDelivCompactJSON(t, map[string]any{tc.held: recorded[tc.held]}), imgDelivCompactJSON(t, map[string]any{tc.held: bound[tc.held]}))
			} else if tc.held == "an unreadable record" {
				filtered := map[string]any{}
				for k, v := range bound {
					if k != "supersedes" && k != "publisher" {
						filtered[k] = v
					}
				}
				text = imgDelivF15(imgDelivName, tc.held, imgDelivCompactJSON(t, filtered))
			} else {
				text = imgDelivF16(imgDelivC3, tc.held)
			}
			imgDelivAssertJSONEqual(t, doc["words"], []any{
				map[string]any{"kind": "held", "set": imgDelivBuilder + "@" + imgDelivC3, "text": text},
			})
		})
	}
}

// 34. test_fetch_names_a_pending_record_its_walk_does_not_reach (Heavy, 2i)
func TestHeavyFetchNamesAPendingRecordItsWalkDoesNotReach(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id    string
		names []string
	}{
		{"one name", []string{imgDelivName}},
		{"c0 under two names", []string{imgDelivName, imgDelivWorker}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			targets := make([]imgDelivTargetPair, len(tc.names))
			for i, n := range tc.names {
				targets[i] = imgDelivTargetPair{n, n}
			}
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{targets: targets})
			builds.qualify(103, imgDelivC3)
			builds.serve(imgDelivC3, imgDelivC2, imgDelivC1, imgDelivC0)
			neverRead := filepath.Join(t.TempDir(), "never-read")
			var records []map[string]any
			for _, n := range tc.names {
				records = append(records, map[string]any{"name": n, "commit": imgDelivC0, "digest": imgDelivAnother, "layout": neverRead})
			}
			records = append(records, map[string]any{"name": imgDelivName, "commit": imgDelivC9, "digest": imgDelivAnother, "layout": neverRead})
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{records: records})
			doc := p.fetched(gh)
			sets := doc["sets"].([]any)
			if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
				t.Fatalf("unexpected sets: %v", sets)
			}
			imgDelivAssertJSONEqual(t, doc["words"], []any{
				map[string]any{"kind": "held", "set": imgDelivBuilder + "@" + imgDelivC0, "text": imgDelivF16(imgDelivC0, "an older set")},
				map[string]any{"kind": "held", "set": imgDelivBuilder + "@" + imgDelivC9, "text": imgDelivF16(imgDelivC9, "outside the commits of main this pass reads")},
			})
		})
	}
}

// 35. test_fetch_never_binds_a_commit_whose_record_the_survey_refused (Heavy, 1i)
func TestHeavyFetchNeverBindsACommitWhoseRecordTheSurveyRefused(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
	builds.qualify(102, imgDelivC2)
	builds.qualify(103, imgDelivC3)
	builds.serve()
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
		harbor: map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC3 + ".delivery": imgDelivAnother})},
		words:  []imgDelivSurveyWord{{kind: "refused", set: imgDelivBuilder + "@" + imgDelivC3}},
	})
	doc := p.fetched(gh)
	sets := doc["sets"].([]any)
	if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC2 {
		t.Fatalf("expected C2 bound, got %v", sets)
	}
}

// 36. test_fetch_stops_when_github_answers_what_it_cannot_read (Heavy, 4i)
func TestHeavyFetchStopsWhenGitHubAnswersWhatItCannotRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(testing.TB, *imgDelivGitHub)
		stop   string
	}{
		{
			name: "an artifact list counting fewer than it lists",
			change: func(t testing.TB, gh *imgDelivGitHub) {
				resp, _ := gh.getRoute(imgDelivArtifacts103)
				m := imgDelivParseJSONMap(t, resp.body)
				m["total_count"] = 1
				gh.setJSON(imgDelivArtifacts103, m)
			},
			stop: fmt.Sprintf("GitHub answered an unreadable body for %s?per_page=100", imgDelivArtifacts103),
		},
		{
			name: "a 500 for the build runs",
			change: func(_ testing.TB, gh *imgDelivGitHub) {
				gh.setRoute(imgDelivRuns, imgDelivHTTPResponse{status: 500})
			},
			stop: fmt.Sprintf("GitHub answered 500 for %s?branch=main&per_page=100", imgDelivRuns),
		},
		{
			name: "an unreadable branch",
			change: func(_ testing.TB, gh *imgDelivGitHub) {
				gh.setJSON(fmt.Sprintf("/repos/%s/branches/main", imgDelivBuilder), map[string]any{"commit": map[string]any{}})
			},
			stop: fmt.Sprintf("GitHub answered an unreadable body for /repos/%s/branches/main", imgDelivBuilder),
		},
		{
			name: "an archive past its bound as it downloads",
			change: func(_ testing.TB, gh *imgDelivGitHub) {
				gh.download(1030, make([]byte, 1048577))
			},
			stop: fmt.Sprintf("GitHub answered more bytes than its bound for /repos/%s/actions/artifacts/1030/zip", imgDelivBuilder),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			tc.change(t, gh)
			res := p.fetch(gh.url, nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := tc.stop + ": nothing changed this pass"
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected %q in stderr, got:\n%s", want, res.Stderr)
			}
			if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
				t.Fatalf("expected no fetch.json")
			}
		})
	}
}

// 37. test_fetch_refuses_what_github_no_longer_serves_or_limits_and_reads_on (Heavy, 15i)
func TestHeavyFetchRefusesWhatGitHubNoLongerServesOrLimitsAndReadsOn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		routes func(testing.TB) map[string]imgDelivHTTPResponse
		said   []string
		bound  []string
	}{
		{
			name: "an archive answered 410",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder): {status: 410}}
			},
			said: []string{fmt.Sprintf("%s@%s run 103: artifact %s.oci.tar has expired: a full re-run of run 103 of %s, where GitHub still allows one, builds it again", imgDelivBuilder, imgDelivC3, imgDelivName, imgDelivBuild)},
		},
		{
			name: "a receipt answered 410",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/actions/artifacts/1031/zip", imgDelivBuilder): {status: 410}}
			},
			bound: []string{imgDelivC3},
		},
		{
			name: "a receipt of other bytes",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/actions/artifacts/1031/zip", imgDelivBuilder): {status: 200, body: []byte("other receipt bytes")}}
			},
			said: []string{fmt.Sprintf("%s@%s artifact 1031 images-receipt.json: its bytes hash to %s and GitHub records {receipt}: refused", imgDelivBuilder, imgDelivC3, imgDelivDigest([]byte("other receipt bytes")))},
		},
		{
			name:   "a receipt listed without a digest",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse { return nil },
			said:   []string{fmt.Sprintf("%s@%s artifact 1031 images-receipt.json: its bytes hash to {receipt} and GitHub records none: refused", imgDelivBuilder, imgDelivC3)},
		},
		{
			name: "a rate limit on the commits",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/commits", imgDelivBuilder): {status: 429}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "429 (a rate limit)", fmt.Sprintf("/repos/%s/commits?sha=%s&per_page=100", imgDelivBuilder, imgDelivC3))},
		},
		{
			name: "a rate limit on the build runs",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{imgDelivRuns: {status: 403, headers: imgDelivLimitedHeaders()}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "403 (a rate limit)", imgDelivRuns+"?branch=main&per_page=100")},
		},
		{
			name: "a rate limit on a download",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder): {status: 429}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "429 (a rate limit)", fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder))},
		},
		{
			name: "an archive deleted",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder): {status: 404}}
			},
			said: []string{imgDelivF17(imgDelivBuilder+"@"+imgDelivC3, "404", fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder))},
		},
		{
			name: "a receipt deleted",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/actions/artifacts/1031/zip", imgDelivBuilder): {status: 404}}
			},
			said: []string{imgDelivF17(imgDelivBuilder+"@"+imgDelivC3, "404", fmt.Sprintf("/repos/%s/actions/artifacts/1031/zip", imgDelivBuilder))},
		},
		{
			name: "a rate limit on an artifact list, by its remaining count",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{imgDelivArtifacts103: {status: 403, headers: imgDelivLimitedHeaders()}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "403 (a rate limit)", imgDelivArtifacts103+"?per_page=100")},
		},
		{
			name: "a rate limit on an artifact list, by retry-after",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{imgDelivArtifacts103: {status: 403, headers: map[string]string{"retry-after": "60"}}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "403 (a rate limit)", imgDelivArtifacts103+"?per_page=100")},
		},
		{
			name: "a 429 on the descriptor",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{imgDelivDescriptorPath: {status: 429}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "429 (a rate limit)", imgDelivDescriptorPath+"?ref="+imgDelivC3)},
		},
		{
			name: "a rate limit on the branch",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse {
				return map[string]imgDelivHTTPResponse{fmt.Sprintf("/repos/%s/branches/main", imgDelivBuilder): {status: 403, headers: imgDelivLimitedHeaders()}}
			},
			said: []string{imgDelivF17(imgDelivBuilder, "403 (a rate limit)", fmt.Sprintf("/repos/%s/branches/main", imgDelivBuilder))},
		},
		{
			name:   "an artifact list over one page",
			routes: func(_ testing.TB) map[string]imgDelivHTTPResponse { return nil },
			said:   []string{fmt.Sprintf("%s@%s run 103: GitHub lists 101 artifacts for it, more than one page: refused", imgDelivBuilder, imgDelivC3)},
			bound:  []string{imgDelivC2},
		},
		{
			name: "a descriptor over its bound",
			routes: func(t testing.TB) map[string]imgDelivHTTPResponse {
				raw := imgDelivCompactJSONBytes(t, imgDelivDescriptorOf(imgDelivDefaultTargets()))
				padded := append(raw, bytes.Repeat([]byte(" "), 1048577-len(raw))...)
				return map[string]imgDelivHTTPResponse{imgDelivDescriptorPath: {status: 200, body: padded}}
			},
			said: []string{
				fmt.Sprintf("%s@%s: .keroack/images.json at this commit is absent or invalid (it is over 1048576 bytes): refused", imgDelivBuilder, imgDelivC3),
				fmt.Sprintf("%s@%s: .keroack/images.json at this commit is absent or invalid (it is over 1048576 bytes): refused", imgDelivBuilder, imgDelivC2),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			if tc.name == "a receipt listed without a digest" {
				for _, entry := range builds.artifacts[103] {
					if entry.meta["name"] == "images-receipt.json" {
						entry.meta["digest"] = nil
					}
				}
			}
			builds.serve()
			for k, v := range tc.routes(t) {
				gh.setRoute(k, v)
			}
			if tc.name == "an artifact list over one page" {
				resp, _ := gh.getRoute(imgDelivArtifacts103)
				m := imgDelivParseJSONMap(t, resp.body)
				m["total_count"] = 101
				gh.setJSON(imgDelivArtifacts103, m)
			}
			doc := p.fetched(gh)
			receiptDigest := imgDelivDigest(builds.receipts[103])
			wantWords := make([]string, len(tc.said))
			for i, s := range tc.said {
				wantWords[i] = strings.ReplaceAll(s, "{receipt}", receiptDigest)
			}
			if !slices.Equal(imgDelivWords(doc, ""), wantWords) {
				t.Fatalf("words:\ngot:  %v\nwant: %v", imgDelivWords(doc, ""), wantWords)
			}
			var gotBound []string
			for _, item := range doc["sets"].([]any) {
				gotBound = append(gotBound, item.(map[string]any)["commit"].(string))
			}
			if !slices.Equal(gotBound, tc.bound) {
				t.Fatalf("bound commits = %v, want %v", gotBound, tc.bound)
			}
			for _, item := range doc["words"].([]any) {
				s := item.(map[string]any)["set"]
				if s != nil && s != imgDelivBuilder+"@"+imgDelivC3 && s != imgDelivBuilder+"@"+imgDelivC2 {
					t.Fatalf("unexpected word set: %v", s)
				}
			}
			for _, commit := range []string{imgDelivC2, imgDelivC3} {
				exists := imgDelivPathExists(filepath.Join(p.work, "fetch", imgDelivBuilder, commit))
				want := slices.Contains(tc.bound, commit)
				if exists != want {
					t.Fatalf("commit %s dir exists=%v, want %v", commit, exists, want)
				}
			}
		})
	}
}

// 38. test_fetch_binds_a_builders_pending_sets_oldest_first (Heavy, 1i)
func TestHeavyFetchBindsABuildersPendingSetsOldestFirst(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivTwoPendingSets(t, p, gh)
	doc := p.fetched(gh)
	var commits []string
	for _, item := range doc["sets"].([]any) {
		commits = append(commits, item.(map[string]any)["commit"].(string))
	}
	if !slices.Equal(commits, []string{imgDelivC2, imgDelivC3}) {
		t.Fatalf("commits = %v, want [C2, C3]", commits)
	}
	if len(doc["words"].([]any)) != 0 {
		t.Fatalf("expected empty words, got %v", doc["words"])
	}
}

// 39. test_a_limit_never_leaves_an_older_pending_set_behind_a_bound_one (Heavy, 2i)
func TestHeavyALimitNeverLeavesAnOlderPendingSetBehindABoundOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id    string
		run   int
		bound []string
	}{
		{"on the older", 102, nil},
		{"on the newer", 103, []string{imgDelivC2}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivTwoPendingSets(t, p, gh)
			path := fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts", imgDelivBuilder, tc.run)
			gh.setRoute(path, imgDelivHTTPResponse{status: 429})
			doc := p.fetched(gh)
			var commits []string
			for _, item := range doc["sets"].([]any) {
				commits = append(commits, item.(map[string]any)["commit"].(string))
			}
			if !slices.Equal(commits, tc.bound) {
				t.Fatalf("commits = %v, want %v", commits, tc.bound)
			}
			imgDelivAssertJSONEqual(t, doc["words"], []any{
				map[string]any{"kind": "refused", "set": nil, "text": imgDelivF17(imgDelivBuilder, "429 (a rate limit)", path+"?per_page=100")},
			})
		})
	}
}

// 40. test_a_rate_limit_ends_the_builders_pass_and_keeps_what_it_bound (Heavy, 1i)
func TestHeavyARateLimitEndsTheBuildersPassAndKeepsWhatItBound(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivTwoPendingSets(t, p, gh)
	var rec map[string]any
	for _, item := range p.document("survey")["records"].([]any) {
		m := item.(map[string]any)
		if m["commit"] == imgDelivC2 {
			rec = m
			break
		}
	}
	gh.setRoute(imgDelivArtifacts103, imgDelivHTTPResponse{status: 403, headers: imgDelivLimitedHeaders()})
	doc := p.fetched(gh)
	sets := doc["sets"].([]any)
	if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC2 {
		t.Fatalf("unexpected sets: %v", sets)
	}
	imgDelivAssertJSONEqual(t, sets[0].(map[string]any)["record"], map[string]any{"digest": rec["digest"], "layout": rec["layout"]})
	imgDelivAssertJSONEqual(t, doc["words"], []any{
		map[string]any{"kind": "refused", "set": nil, "text": imgDelivF17(imgDelivBuilder, "403 (a rate limit)", imgDelivArtifacts103+"?per_page=100")},
	})
}

func TestHeavyFetchFollowsTokenRotation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, next string
	}{
		{"renewed", "fixture-next-token"},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{})
			infratest.WriteText(t, p.token+".next", tc.next)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/branches/main") {
					if err := os.Rename(p.token+".next", p.token); err != nil {
						t.Error(err)
					}
					_, _ = fmt.Fprintf(w, `{"commit":{"sha":"%s"}}`, imgDelivC3)
					return
				}
				if tc.next == "" || r.Header.Get("Authorization") != "Bearer "+tc.next {
					t.Error("fetch made a request without the current token")
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer api.Close()
			res := p.fetch(api.URL, nil)
			if tc.next == "" {
				if res.ExitCode != 1 || !strings.Contains(res.Stderr, "GitHub read token unavailable") || imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
					t.Fatal("expected an empty replacement to stop the pass")
				}
			} else if res.ExitCode != 0 || !strings.Contains(infratest.ReadText(t, filepath.Join(p.work, "fetch.json")), "429 (a rate limit)") {
				t.Fatalf("expected fetch to reach the second request: %s", res.Stderr)
			}
		})
	}
}

// 41. test_fetch_stops_when_github_refuses_the_token (Heavy, 2i)
func TestHeavyFetchStopsWhenGitHubRefusesTheToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id     string
		status int
	}{
		{"401", 401},
		{"403 without a rate limit's headers", 403},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			if tc.status == 401 {
				gh.mu.Lock()
				gh.token = "another-token"
				gh.mu.Unlock()
			} else {
				gh.setRoute(fmt.Sprintf("/repos/%s/branches/main", imgDelivBuilder), imgDelivHTTPResponse{status: 403})
			}
			res := p.fetch(gh.url, nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := fmt.Sprintf("GitHub refused the read token (%d): nothing read, nothing changed", tc.status)
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected %q in stderr, got:\n%s", want, res.Stderr)
			}
			if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
				t.Fatalf("expected no fetch.json")
			}
		})
	}
}

// 42. test_the_token_reaches_no_command_line_output_or_file (Heavy, 4i)
func TestHeavyTheTokenReachesNoCommandLineOutputOrFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id  string
		env map[string]string
	}{
		{"inherited shell options", map[string]string{"SHELLOPTS": "xtrace:allexport"}},
		{"exported token", map[string]string{"TOKEN": "fixture-inherited-token"}},
		{"exported clean guard", map[string]string{"TOKEN": "fixture-inherited-token", "_DELIVER_CLEAN": "1"}},
		{"inherited exec function", map[string]string{"TOKEN": "fixture-inherited-token", "BASH_FUNC_exec%%": "() { :; }"}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(102, imgDelivC2)
			builds.qualify(103, imgDelivC3)
			builds.serve()
			sum := sha256.Sum256([]byte(fmt.Sprintf("%d-%s", time.Now().UnixNano(), tc.id)))
			marker := "marker-" + hex.EncodeToString(sum[:])[:16]
			gh.mu.Lock()
			gh.token = marker
			gh.mu.Unlock()
			infratest.WriteText(t, p.token, marker+"\n")
			fixtureHome := filepath.Join(p.root, "home")
			if err := os.MkdirAll(fixtureHome, 0o755); err != nil {
				t.Fatalf("mkdir home: %v", err)
			}
			infratest.WriteText(t, filepath.Join(fixtureHome, ".curlrc"), "verbose\n")
			env := map[string]string{
				"HOME":      fixtureHome,
				"CURL_HOME": filepath.Join(p.root, "curl-home"),
			}
			for k, v := range tc.env {
				env[k] = v
			}
			res := p.fetch(gh.url, env)
			if res.ExitCode != 0 {
				t.Fatalf("fetch failed: %s", res.Stderr)
			}
			if strings.Contains(res.Stdout+res.Stderr, marker) {
				t.Fatalf("token marker leaked to output")
			}
			_ = filepath.WalkDir(p.work, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				data, err := os.ReadFile(path)
				if err == nil && bytes.Contains(data, []byte(marker)) {
					t.Errorf("token marker leaked into %s", path)
				}
				return nil
			})
			rawLog := infratest.ReadText(t, p.curlLog)
			if strings.TrimSpace(rawLog) == "" {
				t.Fatalf("expected curl log lines")
			}
			if strings.Contains(rawLog, marker) {
				t.Fatalf("token marker leaked into curl log")
			}
			forbidden := []string{"TOKEN", "WORDS", "REPOSITORIES", "SETS", "BINDING", "CURL_HOME", "SHELLOPTS", "_DELIVER_CLEAN"}
			for _, call := range p.curlCalls() {
				names := map[string]bool{}
				for _, item := range call["environment"].([]any) {
					names[item.(string)] = true
				}
				if !names["PATH"] || !names["HOME"] {
					t.Fatalf("missing PATH/HOME in curl env: %v", names)
				}
				for _, f := range forbidden {
					if names[f] {
						t.Fatalf("forbidden env var %s reached curl", f)
					}
				}
			}
			reqs := gh.snapshotRequests()
			if len(reqs) == 0 {
				t.Fatalf("expected github requests")
			}
			for _, r := range reqs {
				if r.headers["Authorization"] != "Bearer "+marker {
					t.Fatalf("missing bearer marker on request %v", r)
				}
				if strings.Contains(r.path+r.query, marker) {
					t.Fatalf("marker in path/query: %v", r)
				}
				for k, v := range r.headers {
					if k != "Authorization" && (strings.Contains(k, marker) || strings.Contains(v, marker)) {
						t.Fatalf("marker in non-auth header %s: %s", k, v)
					}
				}
			}
			downloads := gh.snapshotDownloads()
			if len(downloads) == 0 {
				t.Fatalf("expected storage downloads")
			}
			for _, d := range downloads {
				if _, ok := d["Authorization"]; ok {
					t.Fatalf("Authorization leaked to storage download: %v", d)
				}
			}
		})
	}
}

// 44. test_fetch_writes_sets_larger_than_one_argument (Heavy, 1i)
func TestHeavyFetchWritesSetsLargerThanOneArgument(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	baseLines := p.tableLines(imgDelivTableOpts{})
	lines := append([]string(nil), baseLines[:len(baseLines)-1]...)
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{})
	expected := make([]map[string]any, 0, 16)
	tmp := t.TempDir()
	for n := range 16 {
		builder := fmt.Sprintf("keroack/builder-%d", n)
		runID := 1000 + 100*n
		targets := make([]imgDelivTargetPair, 0, 32)
		names := make([]string, 0, 32)
		for idx := range 32 {
			tgt := fmt.Sprintf("b%02d-t%02d-%s", n, idx, strings.Repeat("x", 40))
			nm := fmt.Sprintf("b%02d-n%02d-%s", n, idx, strings.Repeat("y", 48))
			targets = append(targets, imgDelivTargetPair{tgt, nm})
			names = append(names, nm)
		}
		lines = append(lines, fmt.Sprintf("builder %s %s none workflow_dispatch %s", builder, imgDelivBuild, strings.Join(names, ",")))
		dir := filepath.Join(tmp, fmt.Sprintf("archives-%d", n))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		builds := imgDelivNewBuilds(t, gh, dir, "none", targets, builder, imgDelivBuild)
		builds.qualify(runID, imgDelivC3)
		builds.serve(imgDelivC3)
		for _, a := range builds.artifacts[runID] {
			if len(imgDelivCompactJSONBytes(t, a.meta)) >= 131072 {
				t.Fatalf("single artifact unexpectedly >= 128 KiB")
			}
		}
		members := make([]map[string]any, 0, 32)
		images := make([]map[string]any, 0, 32)
		for i, pair := range targets {
			manifest := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(fmt.Sprintf("%s %d %s", imgDelivC3, runID, pair.target))}).manifest
			member := map[string]any{
				"target": pair.target,
				"name":   pair.name,
				"digest": imgDelivDigest(manifest),
				"layout": filepath.Join(p.work, "fetch", builder, imgDelivC3, "images", pair.target),
			}
			members = append(members, member)
			art := builds.artifacts[runID][i].meta
			images = append(images, imgDelivMapMerge(member, map[string]any{"run": runID, "artifact": art}))
			if len(imgDelivCompactJSONBytes(t, map[string]any{"target": pair.target, "name": pair.name, "artifact": art})) >= 131072 {
				t.Fatalf("member metadata unexpectedly >= 128 KiB")
			}
		}
		if len(imgDelivCompactJSONBytes(t, images)) >= 131072 {
			t.Fatalf("images array unexpectedly >= 128 KiB")
		}
		expected = append(expected, map[string]any{
			"set":     builder + "@" + imgDelivC3,
			"builder": builder,
			"commit":  imgDelivC3,
			"run":     runID,
			"members": members,
		})
	}
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	if len(imgDelivCompactJSONBytes(t, expected)) <= 131072 {
		t.Fatalf("expected sets payload <= 128 KiB")
	}
	doc := p.fetched(gh)
	sets := doc["sets"].([]any)
	stripped := make([]map[string]any, len(sets))
	for i, item := range sets {
		m := map[string]any{}
		for k, v := range item.(map[string]any) {
			if k != "record" {
				m[k] = v
			}
		}
		stripped[i] = m
	}
	imgDelivAssertJSONEqual(t, stripped, expected)
	if len(imgDelivCompactJSONBytes(t, sets)) <= 131072 {
		t.Fatalf("actual sets payload <= 128 KiB")
	}
	for _, item := range sets {
		bound := item.(map[string]any)
		rec := bound["record"].(map[string]any)
		recLayout := rec["layout"].(string)
		manifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, rec))
		delivery := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, manifest["layers"].([]any)[0].(map[string]any)))
		imgs := delivery["images"].([]any)
		if len(imgs) != 32 {
			t.Fatalf("expected 32 images in delivery record, got %d", len(imgs))
		}
		if len(imgDelivCompactJSONBytes(t, imgs)) >= 131072 {
			t.Fatalf("delivery images unexpectedly >= 128 KiB")
		}
	}
	imgDelivAssertJSONEqual(t, doc["words"], []any{})
}

// 45. test_a_limit_on_a_pending_download_ends_the_builders_pass (Heavy, 1i)
func TestHeavyALimitOnAPendingDownloadEndsTheBuildersPass(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{staleAfter: 1})
	builds.qualify(102, imgDelivC2, imgDelivBuildOpts{age: 120, hasAge: true})
	builds.qualify(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true})
	builds.serve()
	tmp := t.TempDir()
	rec := imgDelivPulled(t, tmp, imgDelivName, imgDelivCandidateRecord(t, p, gh))
	pending := map[string]any{
		"name":   imgDelivName,
		"commit": imgDelivC9,
		"digest": imgDelivAnother,
		"layout": filepath.Join(tmp, "never-read"),
	}
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
		harbor: map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{
			imgDelivC3 + ".delivery": rec["digest"],
			imgDelivC9 + ".delivery": imgDelivAnother,
		})},
		records: []map[string]any{rec, pending},
	})
	path := fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder)
	gh.setRoute(path, imgDelivHTTPResponse{status: 429})
	doc := p.fetched(gh)
	imgDelivAssertJSONEqual(t, doc, map[string]any{
		"schema": 1,
		"sets":   []any{},
		"words":  []any{map[string]any{"kind": "refused", "set": nil, "text": imgDelivF17(imgDelivBuilder, "429 (a rate limit)", path)}},
	})
	paths := gh.paths()
	if len(paths) == 0 || paths[len(paths)-1] != path {
		t.Fatalf("last path = %v, want %s", paths, path)
	}
	count := 0
	for _, x := range paths {
		if x == path {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("count(%s) = %d, want 1", path, count)
	}
	if imgDelivPathExists(filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3)) {
		t.Fatalf("expected C3 dir cleaned up")
	}
}

// 46. test_a_limit_on_the_second_builder_keeps_the_first_builders_sets (Heavy, 1i)
func TestHeavyALimitOnTheSecondBuilderKeepsTheFirstBuildersSets(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	first := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
	first.qualify(103, imgDelivC3)
	first.serve()
	expected := p.fetched(gh)["sets"]
	_ = os.Remove(filepath.Join(p.work, "fetch.json"))
	gh.clearRequests()
	builder := "keroack/other"
	lines := append(p.tableLines(imgDelivTableOpts{}), fmt.Sprintf("builder %s %s none workflow_dispatch %s", builder, imgDelivBuild, imgDelivWorker))
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	second := imgDelivNewBuilds(t, gh, t.TempDir(), "none", []imgDelivTargetPair{{imgDelivWorker, imgDelivWorker}}, builder, imgDelivBuild)
	second.qualify(302, imgDelivC2)
	second.qualify(303, imgDelivC3)
	second.serve()
	path := fmt.Sprintf("/repos/%s/contents/.keroack/images.json", builder)
	gh.setRoute(path, imgDelivHTTPResponse{status: 403, headers: imgDelivLimitedHeaders()})
	doc := p.fetched(gh)
	imgDelivAssertJSONEqual(t, doc["sets"], expected)
	imgDelivAssertJSONEqual(t, doc["words"], []any{
		map[string]any{"kind": "refused", "set": nil, "text": imgDelivF17(builder, "403 (a rate limit)", path+"?ref="+imgDelivC3)},
	})
	paths := gh.paths()
	if len(paths) == 0 || paths[len(paths)-1] != path {
		t.Fatalf("last path = %v, want %s", paths, path)
	}
	count := 0
	for _, x := range paths {
		if x == path {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("count(%s) = %d, want 1", path, count)
	}
	if imgDelivPathExists(filepath.Join(p.work, "fetch", builder, imgDelivC3)) {
		t.Fatalf("expected second builder C3 dir absent")
	}
}

// 47. test_tar_reads_each_operation_from_standard_input (Heavy, 1i)
func TestHeavyTarReadsEachOperationFromStandardInput(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
	builds.qualify(103, imgDelivC3)
	builds.serve()
	realTar, err := exec.LookPath("tar")
	if err != nil {
		t.Fatalf("lookpath tar: %v", err)
	}
	tarLog := filepath.Join(p.root, "tar.jsonl")
	archive := filepath.Join(p.work, "fetch", imgDelivBuilder, imgDelivC3, "download", imgDelivName+".oci.tar")
	imgDelivInstallFakeTool(t, filepath.Join(p.root, "bin", "tar"))
	infratest.WriteFile(t, filepath.Join(p.root, "bin", "tar.json"), imgDelivCompactJSONBytes(t, map[string]any{
		"real":    realTar,
		"log":     tarLog,
		"archive": archive,
	}), 0o644)
	for _, tool := range []string{"env", "dirname", "jq", "sha256sum", "stat", "mktemp", "mkdir", "rm", "mv", "chmod", "rmdir"} {
		exe, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("lookpath %s: %v", tool, err)
		}
		if err := os.Symlink(exe, filepath.Join(p.root, "bin", tool)); err != nil {
			t.Fatalf("symlink %s: %v", tool, err)
		}
	}
	p.environment["PATH"] = filepath.Join(p.root, "bin")
	doc := p.fetched(gh)
	sets := doc["sets"].([]any)
	if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
		t.Fatalf("expected C3 bound, got %v", sets)
	}
	var entries []map[string]any
	sc := bufio.NewScanner(strings.NewReader(infratest.ReadText(t, tarLog)))
	for sc.Scan() {
		if sc.Text() != "" {
			entries = append(entries, imgDelivParseJSONMap(t, sc.Bytes()))
		}
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 tar calls, got %v", entries)
	}
	listing, extraction := entries[0], entries[1]
	imgDelivAssertJSONEqual(t, listing["arguments"], []string{"--numeric-owner", "-tvf", "-"})
	if listing["archive_input"] != true || imgDelivAsInt(listing["position"]) != 0 {
		t.Fatalf("unexpected listing tar call: %v", listing)
	}
	extArgs := extraction["arguments"].([]any)
	if len(extArgs) < 2 || extArgs[0] != "-xf" || extArgs[1] != "-" {
		t.Fatalf("unexpected extraction args: %v", extArgs)
	}
	if extraction["archive_input"] != true || imgDelivAsInt(extraction["position"]) != 0 {
		t.Fatalf("unexpected extraction tar call: %v", extraction)
	}
}

// 48. test_github_classifies_status_before_transfer_failure (Heavy, 15i)
func TestHeavyGitHubClassifiesStatusBeforeTransferFailure(t *testing.T) {
	t.Parallel()
	type transferCase struct {
		name    string
		status  int
		headers map[string]string
		body    []byte
		storage bool
		code    int
	}
	transfers := []transferCase{
		{"a declared 429 with an empty middle field", 429, map[string]string{"retry-after": "60"}, make([]byte, 1048577), false, 63},
		{"a chunked 403 with only remaining", 403, map[string]string{"x-ratelimit-remaining": "0", "Transfer-Encoding": "chunked"}, make([]byte, 1048577), false, 63},
		{"a declared 403 with only retry-after", 403, map[string]string{"retry-after": "60"}, make([]byte, 1048577), false, 63},
		{"a chunked 429 at storage", 429, map[string]string{"retry-after": "60", "Transfer-Encoding": "chunked"}, make([]byte, 1048577), true, 63},
		{"an interrupted 403 with retry-after", 403, map[string]string{"retry-after": "60", "Content-Length": "100"}, []byte("part"), false, 18},
	}
	for _, reqKind := range []string{"descriptor", "member", "receipt"} {
		for _, tc := range transfers {
			t.Run(reqKind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				first := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
				first.qualify(103, imgDelivC3)
				first.serve()
				completed := p.fetched(gh)["sets"].([]any)
				_ = os.Remove(filepath.Join(p.work, "fetch.json"))
				_ = os.Remove(p.curlLog)
				gh.clearRequests()

				builder, following := "keroack/limited", "keroack/following"
				lines := append(p.tableLines(imgDelivTableOpts{}),
					fmt.Sprintf("builder %s %s none workflow_dispatch %s", builder, imgDelivBuild, imgDelivWorker),
					fmt.Sprintf("builder %s %s none workflow_dispatch following-service", following, imgDelivBuild),
				)
				infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
				tmp := t.TempDir()
				second := imgDelivNewBuilds(t, gh, tmp, "none", []imgDelivTargetPair{{imgDelivWorker, imgDelivWorker}}, builder, imgDelivBuild)
				second.qualify(302, imgDelivC2)
				second.qualify(303, imgDelivC3)
				second.serve()
				third := imgDelivNewBuilds(t, gh, tmp, "none", []imgDelivTargetPair{{"following-service", "following-service"}}, following, imgDelivBuild)
				third.qualify(503, imgDelivC3)
				third.serve()

				var path, storageID string
				switch reqKind {
				case "descriptor":
					path, storageID = fmt.Sprintf("/repos/%s/contents/.keroack/images.json", builder), "descriptor-limit"
				case "member":
					path, storageID = fmt.Sprintf("/repos/%s/actions/artifacts/3030/zip", builder), "3030"
				case "receipt":
					path, storageID = fmt.Sprintf("/repos/%s/actions/artifacts/3031/zip", builder), "3031"
				}
				resp := imgDelivHTTPResponse{status: tc.status, headers: tc.headers, body: tc.body}
				if tc.storage {
					gh.mu.Lock()
					gh.blobs[storageID] = []byte("fixture-redirect")
					gh.mu.Unlock()
					gh.setRoute(path, imgDelivHTTPResponse{status: 302, headers: map[string]string{"Location": fmt.Sprintf("%s/blob/%s", gh.storage, storageID)}})
					gh.setStorageRoute("/blob/"+storageID, resp)
				} else {
					gh.setRoute(path, resp)
				}
				requested := path
				if reqKind == "descriptor" {
					requested = path + "?ref=" + imgDelivC3
				}
				doc := p.fetched(gh)
				sets := doc["sets"].([]any)
				imgDelivAssertJSONEqual(t, sets[:1], completed)
				gotBuilders := make([]string, len(sets))
				for i, s := range sets {
					gotBuilders[i] = s.(map[string]any)["builder"].(string)
				}
				if !slices.Equal(gotBuilders, []string{imgDelivBuilder, following}) {
					t.Fatalf("builders = %v", gotBuilders)
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{
					map[string]any{"kind": "refused", "set": nil, "text": imgDelivF17(builder, fmt.Sprintf("%d (a rate limit)", tc.status), requested)},
				})
				var own []string
				for _, pt := range gh.paths() {
					if strings.HasPrefix(pt, fmt.Sprintf("/repos/%s/", builder)) {
						own = append(own, pt)
					}
				}
				if len(own) == 0 || own[len(own)-1] != path {
					t.Fatalf("own last path = %v, want %s", own, path)
				}
				cnt := 0
				for _, x := range own {
					if x == path {
						cnt++
					}
				}
				if cnt != 1 {
					t.Fatalf("own count(%s) = %d, want 1", path, cnt)
				}
				if imgDelivPathExists(filepath.Join(p.work, "fetch", builder, imgDelivC3)) {
					t.Fatalf("expected limited builder dir absent")
				}
				var limitedCalls []map[string]any
				for _, c := range p.curlCalls() {
					args := c["arguments"].([]any)
					if args[len(args)-1].(string) == gh.url+requested {
						limitedCalls = append(limitedCalls, c)
					}
				}
				if len(limitedCalls) != 1 {
					t.Fatalf("expected 1 limited curl call, got %v", limitedCalls)
				}
				if imgDelivAsInt(limitedCalls[0]["code"]) != tc.code {
					t.Fatalf("curl code = %v, want %d", limitedCalls[0]["code"], tc.code)
				}
				wantWriteout := fmt.Sprintf("%d\n%s\n%s", tc.status, tc.headers["x-ratelimit-remaining"], tc.headers["retry-after"])
				if limitedCalls[0]["writeout"] != wantWriteout {
					t.Fatalf("writeout = %q, want %q", limitedCalls[0]["writeout"], wantWriteout)
				}
				downloads := gh.snapshotDownloads()
				if len(downloads) == 0 {
					t.Fatalf("expected downloads")
				}
				for _, d := range downloads {
					if _, ok := d["Authorization"]; ok {
						t.Fatalf("Authorization leaked to storage: %v", d)
					}
				}
			})
		}
	}
}

// 49. test_github_keeps_writeout_headers_on_their_own_lines (Heavy, 3i)
func TestHeavyGitHubKeepsWriteoutHeadersOnTheirOwnLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"a pipe", "no headers", "only remaining"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			path := fmt.Sprintf("/repos/%s/branches/main", imgDelivBuilder)
			if tc == "a pipe" {
				gh.setRoute(path, imgDelivHTTPResponse{status: 403, headers: map[string]string{"x-ratelimit-remaining": "5|x"}})
				res := p.fetch(gh.url, nil)
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
				}
				if !strings.Contains(res.Stderr, "GitHub refused the read token (403): nothing read, nothing changed") {
					t.Fatalf("unexpected stderr: %s", res.Stderr)
				}
				if imgDelivPathExists(filepath.Join(p.work, "fetch.json")) {
					t.Fatalf("expected no fetch.json")
				}
				return
			}
			if tc == "only remaining" {
				gh.setRoute(path, imgDelivHTTPResponse{status: 403, headers: imgDelivLimitedHeaders()})
			}
			doc := p.fetched(gh)
			if tc == "no headers" {
				sets := doc["sets"].([]any)
				if len(sets) != 1 || sets[0].(map[string]any)["set"] != imgDelivBuilder+"@"+imgDelivC3 {
					t.Fatalf("expected C3 bound, got %v", sets)
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{})
			} else {
				imgDelivAssertJSONEqual(t, doc["sets"], []any{})
				imgDelivAssertJSONEqual(t, doc["words"], []any{
					map[string]any{"kind": "refused", "set": nil, "text": imgDelivF17(imgDelivBuilder, "403 (a rate limit)", path)},
				})
				if !slices.Equal(gh.paths(), []string{path}) {
					t.Fatalf("paths = %v, want [%s]", gh.paths(), path)
				}
			}
		})
	}
}

// 52. test_fetch_checks_a_pulled_records_documents_before_selecting_members (Heavy, 2i)
func TestHeavyFetchChecksAPulledRecordsDocumentsBeforeSelectingMembers(t *testing.T) {
	t.Parallel()
	for _, docKind := range []string{"index", "manifest"} {
		t.Run(docKind, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve()
			layers := imgDelivCandidateRecord(t, p, gh)
			rec := imgDelivPulled(t, t.TempDir(), imgDelivName, layers)
			layout := rec["layout"].(string)
			indexPath := filepath.Join(layout, "index.json")
			if docKind == "index" {
				raw, err := os.ReadFile(indexPath)
				if err != nil {
					t.Fatalf("read index: %v", err)
				}
				infratest.WriteFile(t, indexPath, append([]byte(`{"manifests":[],`), raw[1:]...), 0o644)
			} else {
				manifest := imgDelivBlobOf(t, layout, rec)
				manifest = append([]byte(`{"layers":[],`), manifest[1:]...)
				entry := imgDelivDescriptor(imgDelivManifest, manifest)
				infratest.WriteFile(t, filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(entry["digest"].(string), "sha256:")), manifest, 0o644)
				infratest.WriteFile(t, indexPath, imgDelivCompactJSONBytes(t, map[string]any{"schemaVersion": 2, "manifests": []any{entry}}), 0o644)
				rec["digest"] = entry["digest"]
			}
			harbor := imgDelivMapMerge(imgDelivDelivered(), map[string]any{
				imgDelivC3:               builds.roots[103],
				imgDelivC3 + ".delivery": rec["digest"],
			})
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor:  map[string]map[string]any{imgDelivName: harbor},
				records: []map[string]any{rec},
			})
			doc := p.fetched(gh)
			bound := map[string]any{}
			for k, v := range imgDelivParseJSONMap(t, layers[0].data) {
				if k != "publisher" && k != "supersedes" {
					bound[k] = v
				}
			}
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			imgDelivAssertJSONEqual(t, doc["words"], []any{
				map[string]any{"kind": "held", "set": imgDelivBuilder + "@" + imgDelivC3, "text": imgDelivF15(imgDelivName, "an unreadable record", imgDelivCompactJSON(t, bound))},
			})
		})
	}
}
