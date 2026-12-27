package imagetest_test

import (
	"bytes"
	"compress/gzip"
	"encoding/pem"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// 53. test_import_writes_the_bound_set_then_its_record (Heavy, 1i)
func TestHeavyImportWritesTheBoundSetThenItsRecord(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
	bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
	start := len(p.calls())
	res := p.imported()
	imgDelivAssertJSONEqual(t, res, map[string]any{
		"schema": 1, "mode": "pass", "imported": []string{imgDelivBuilder + "@" + imgDelivC3}, "words": []any{},
	})
	copied := p.writes(start)
	type expItem struct{ name, tag, root string }
	var expected []expItem
	for _, item := range bound["members"].([]any) {
		m := item.(map[string]any)
		expected = append(expected, expItem{m["name"].(string), imgDelivC3, m["digest"].(string)})
	}
	recDigest := bound["record"].(map[string]any)["digest"].(string)
	for _, item := range bound["members"].([]any) {
		m := item.(map[string]any)
		expected = append(expected, expItem{m["name"].(string), imgDelivC3 + ".delivery", recDigest})
	}
	gotDests := make([]string, len(copied))
	wantDests := make([]string, len(expected))
	for i, c := range copied {
		gotDests[i] = c[len(c)-1]
	}
	for i, e := range expected {
		wantDests[i] = fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, e.name, e.tag)
	}
	if !slices.Equal(gotDests, wantDests) {
		t.Fatalf("copied dests = %v, want %v", gotDests, wantDests)
	}
	for _, e := range expected {
		got, ok := p.tag(imgDelivHarbor, e.tag, e.name)
		if !ok || got != e.root {
			t.Fatalf("harbor tag %s:%s = (%q, %v), want %q", e.name, e.tag, got, ok, e.root)
		}
	}
	for _, call := range copied {
		if !slices.Contains(call, "--all") || !slices.Contains(call, "--preserve-digests") || !slices.Contains(call, "--digestfile") {
			t.Fatalf("missing required flags in %v", call)
		}
		idx := slices.Index(call, "--dest-authfile")
		if idx < 0 || call[idx+1] != p.authfiles[imgDelivHarbor] {
			t.Fatalf("missing/wrong --dest-authfile in %v", call)
		}
	}
	for _, c := range p.calls()[start:] {
		for _, a := range c {
			if strings.Contains(a, "ghcr.io") {
				t.Fatalf("unexpected ghcr.io in import call: %v", c)
			}
		}
		if c[0] == "inspect" && !slices.Contains(c, "--no-creds") {
			t.Fatalf("import inspect missing --no-creds: %v", c)
		}
	}
}

// 54. test_import_writes_nothing_for_a_held_set (Heavy, 3i)
func TestHeavyImportWritesNothingForAHeldSet(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"survey", "fetch record", "fetch member"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			member := bound["members"].([]any)[0].(map[string]any)
			img := imgDelivLayoutImage(t, member["layout"].(string))
			p.seed(imgDelivHarbor, imgDelivC3, img, true)
			p.seed("ghcr.io", imgDelivC3, img, false)
			p.freshPass()
			switch step {
			case "survey":
				p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, nil), false, imgDelivWorker)
				p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"different":1}`)}}, nil), false, imgDelivWorker)
			case "fetch member":
				p.seed(imgDelivHarbor, imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("different member")}), false, imgDelivWorker)
			default:
				recImg := imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string))
				recDoc := imgDelivParseJSONMap(t, recImg.manifest)
				recLayers := recDoc["layers"].([]any)
				deliveryBytes := recImg.blobs[recLayers[0].(map[string]any)["digest"].(string)]
				changed := imgDelivParseJSONMap(t, deliveryBytes)
				changed["qualification"].(map[string]any)["build"].(map[string]any)["run"] = 999
				receiptBytes := recImg.blobs[recLayers[1].(map[string]any)["digest"].(string)]
				p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{
					{imgDelivDelivery, imgDelivCompactJSONBytes(t, changed)},
					{imgDelivReceipt, receiptBytes},
				}, nil), false, imgDelivWorker)
			}
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			if len(p.document("survey")["restores"].([]any)) == 0 {
				t.Fatalf("expected non-empty restores")
			}
			p.fetched(gh)
			docStep := strings.Fields(step)[0]
			if len(imgDelivWords(p.document(docStep), "held")) == 0 {
				t.Fatalf("expected held word in %s", docStep)
			}
			start := len(p.calls())
			imgDelivAssertJSONEqual(t, p.imported()["imported"], []any{})
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected no writes, got %v", p.writes(start))
			}
		})
	}
}

// 55. test_import_reads_a_refused_tag_back (Heavy, 4i)
func TestHeavyImportReadsARefusedTagBack(t *testing.T) {
	t.Parallel()
	for _, record := range []bool{false, true} {
		recID := "member"
		if record {
			recID = "record"
		}
		for _, equal := range []bool{false, true} {
			eqID := "different"
			if equal {
				eqID = "equal"
			}
			t.Run(eqID+"/"+recID, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
				bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
				var entry map[string]any
				tag := imgDelivC3
				if record {
					entry = bound["record"].(map[string]any)
					tag = imgDelivC3 + ".delivery"
				} else {
					entry = bound["members"].([]any)[0].(map[string]any)
				}
				var img imgDelivImage
				if equal {
					img = imgDelivLayoutImage(t, entry["layout"].(string))
				} else {
					img = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("raced")})
				}
				raced := p.seed(imgDelivHarbor, "fixture-race", img, false)
				p.skopeoControl(map[string]any{"before_copy": map[string]string{fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, tag): raced}})
				start := len(p.calls())
				res := p.imported()
				calls := p.calls()[start:]
				copyIdx := -1
				for i, c := range calls {
					if c[0] == "copy" && c[len(c)-1] == fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, tag) {
						copyIdx = i
						break
					}
				}
				if copyIdx < 0 || copyIdx+1 >= len(calls) {
					t.Fatalf("missing copy+inspect in %v", calls)
				}
				wantInspect := []string{"inspect", "--raw", "--no-creds", fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, tag)}
				if !slices.Equal(calls[copyIdx+1], wantInspect) {
					t.Fatalf("call after copy = %v, want %v", calls[copyIdx+1], wantInspect)
				}
				if equal {
					imgDelivAssertJSONEqual(t, res["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
				} else {
					imgDelivAssertJSONEqual(t, res["imported"], []any{})
					want := []string{fmt.Sprintf("%s:%s is %s in Harbor and run 103 built %s, and no delivery record at both registries names %s: held, nothing written; an operator decides which digest stands and deletes the tag where it does not",
						imgDelivHarborImage, tag, raced, entry["digest"], raced)}
					if !slices.Equal(imgDelivWords(res, "held"), want) {
						t.Fatalf("held = %v, want %v", imgDelivWords(res, "held"), want)
					}
					if calls[len(calls)-1][0] != "inspect" {
						t.Fatalf("expected last call inspect, got %v", calls[len(calls)-1])
					}
				}
			})
		}
	}
}

// 56. test_import_restores_what_harbor_lists_and_no_longer_serves (Heavy, 5i)
func TestHeavyImportRestoresWhatHarborListsAndNoLongerServes(t *testing.T) {
	t.Parallel()
	cases := []string{"correct", "different", "read refused", "already restored", "conflict"}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("lost")})
			expected := p.seed(imgDelivHarbor, imgDelivC1, img, true)
			mirrorImg := img
			if tc == "different" {
				mirrorImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("other")})
			}
			restored := p.seed("ghcr.io", imgDelivC1, mirrorImg, false)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			builds.serve(imgDelivC1)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			p.fetched(gh)
			switch tc {
			case "read refused":
				p.skopeoControl(map[string]any{"inspect_failure": fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC1)})
			case "already restored":
				if err := os.Remove(filepath.Join(p.registries, imgDelivHarbor, "lost", strings.TrimPrefix(expected, "sha256:"))); err != nil {
					t.Fatalf("remove lost marker: %v", err)
				}
			case "conflict":
				p.seed(imgDelivHarbor, imgDelivC1, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("conflict")}), false)
			}
			start := len(p.calls())
			res := p.imported()
			copied := p.writes(start)
			if tc == "read refused" || tc == "already restored" || tc == "conflict" {
				if len(copied) != 0 {
					t.Fatalf("expected no writes, got %v", copied)
				}
			} else {
				if len(copied) != 1 || copied[0][len(copied[0])-1] != fmt.Sprintf("docker://%s@%s", imgDelivHarborImage, restored) {
					t.Fatalf("unexpected writes: %v", copied)
				}
			}
			switch tc {
			case "correct":
				want := []string{fmt.Sprintf("%s@%s: Harbor lists it and serves no manifest: restored from the mirror", imgDelivHarborImage, expected)}
				if !slices.Equal(imgDelivWords(res, "notice"), want) {
					t.Fatalf("notice = %v, want %v", imgDelivWords(res, "notice"), want)
				}
				if !imgDelivPathExists(filepath.Join(p.registries, imgDelivHarbor, "blobs", strings.TrimPrefix(expected, "sha256:"))) {
					t.Fatalf("expected restored blob")
				}
				if imgDelivPathExists(filepath.Join(p.registries, imgDelivHarbor, "lost", strings.TrimPrefix(expected, "sha256:"))) {
					t.Fatalf("expected lost marker removed")
				}
			case "different", "conflict":
				want := []string{fmt.Sprintf("%s:%s: Harbor lists it and serves no manifest, and the mirror's %s does not restore it: held, nothing written; an operator decides which digest stands",
					imgDelivHarborImage, imgDelivC1, restored)}
				if !slices.Equal(imgDelivWords(res, "held"), want) {
					t.Fatalf("held = %v, want %v", imgDelivWords(res, "held"), want)
				}
			case "read refused":
				line := imgDelivFormatManifestFailure(fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC1), imgDelivC1, imgDelivHarborImage, "fixture inspect refused")
				want := []string{fmt.Sprintf("Harbor refused %s:%s (%s): the set is not imported", imgDelivHarborImage, imgDelivC1, line)}
				if !slices.Equal(imgDelivWords(res, "refused"), want) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(res, "refused"), want)
				}
			}
		})
	}
}

// 57. test_import_refuses_a_destination_outside_the_table (Heavy, 9i)
func TestHeavyImportRefusesADestinationOutsideTheTable(t *testing.T) {
	t.Parallel()
	cases := []string{
		"name", "builder", "commit", "commit suffix", "member layout",
		"record layout", "repeated index", "malformed index", "object manifests",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			doc := p.document("fetch")
			bound := doc["sets"].([]any)[0].(map[string]any)
			member := bound["members"].([]any)[1].(map[string]any)
			reference := fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3)
			var why string
			switch tc {
			case "name", "builder":
				member["name"] = "other"
				if tc == "builder" {
					infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("builder keroack/other %s none workflow_dispatch other\n", imgDelivBuild))
				}
				reference = fmt.Sprintf("%s/%s/other:%s", imgDelivHarbor, imgDelivProject, imgDelivC3)
				why = fmt.Sprintf("other is not a name of %s", imgDelivBuilder)
			case "commit", "commit suffix":
				if tc == "commit" {
					bound["commit"] = imgDelivC3[:len(imgDelivC3)-1]
				} else {
					bound["commit"] = imgDelivC3 + ".delivery"
				}
				reference = fmt.Sprintf("%s:%s", imgDelivHarborImage, bound["commit"])
				why = fmt.Sprintf("%s is not 40 hex", bound["commit"])
			default:
				entry := member
				if tc == "record layout" {
					entry = bound["record"].(map[string]any)
					reference = fmt.Sprintf("%s:%s.delivery", imgDelivHarborImage, imgDelivC3)
				}
				indexPath := filepath.Join(entry["layout"].(string), "index.json")
				var listed string
				switch tc {
				case "member layout", "record layout":
					entry["digest"] = imgDelivAnother
					listed = infratest.ReadJSONMap(t, indexPath)["manifests"].([]any)[0].(map[string]any)["digest"].(string)
				case "object manifests":
					val := infratest.ReadJSONMap(t, indexPath)
					first := val["manifests"].([]any)[0].(map[string]any)
					listed = first["digest"].(string)
					val["manifests"] = map[string]any{"first": first}
					infratest.WriteFile(t, indexPath, imgDelivCompactJSONBytes(t, val), 0o644)
				default:
					raw, _ := os.ReadFile(indexPath)
					if tc == "repeated index" {
						infratest.WriteFile(t, indexPath, append([]byte(`{"manifests":[],`), raw[1:]...), 0o644)
					} else {
						infratest.WriteText(t, indexPath, "[")
					}
					listed = "nothing"
				}
				why = fmt.Sprintf("its layout names %s, not %s", listed, entry["digest"])
			}
			infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, doc), 0o644)
			start := len(p.calls())
			res := p.imported()
			if tc == "commit" || tc == "commit suffix" {
				want := []string{"import refused fetch.json: its binding in fetch.json is not a whole set (commit is not forty lowercase hex): the set is not imported"}
				if !slices.Equal(imgDelivWords(res, "refused"), want) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(res, "refused"), want)
				}
				if len(p.calls()[start:]) != 0 {
					t.Fatalf("expected no skopeo calls, got %v", p.calls()[start:])
				}
			} else {
				want := []string{fmt.Sprintf("import refused %s (%s): the set is not imported", reference, why)}
				if !slices.Equal(imgDelivWords(res, "refused"), want) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(res, "refused"), want)
				}
			}
			imgDelivAssertJSONEqual(t, res["imported"], []any{})
			for _, c := range p.writes(start) {
				if strings.TrimPrefix(c[len(c)-1], "docker://") == reference {
					t.Fatalf("refused reference was written: %v", c)
				}
			}
		})
	}
}

// 58. test_import_checks_the_digest_file_and_successful_copy_readback (Heavy, 2i)
func TestHeavyImportChecksTheDigestFileAndSuccessfulCopyReadback(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"digestfile", "after_copy"} {
		t.Run(control, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
			changed := p.seed(imgDelivHarbor, "fixture-other", imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("other")}), false)
			if control == "digestfile" {
				p.skopeoControl(map[string]any{"digestfile": changed})
			} else {
				p.skopeoControl(map[string]any{"after_copy": map[string]string{fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC3): changed}})
			}
			res := p.imported()
			imgDelivAssertJSONEqual(t, res["imported"], []any{})
			kind := "held"
			if control == "digestfile" {
				kind = "refused"
			}
			if len(imgDelivWords(res, kind)) == 0 {
				t.Fatalf("expected %s words, got %v", kind, res["words"])
			}
			if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no .delivery tag written")
			}
		})
	}
}

// 59. test_the_restore_import_copies_commit_tags_before_their_records (Heavy, 1i)
func TestHeavyTheRestoreImportCopiesCommitTagsBeforeTheirRecords(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
	roots := map[[2]string]string{}
	for _, name := range []string{imgDelivName, imgDelivWorker} {
		roots[[2]string{name, imgDelivC3}] = p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name)}), false, name)
	}
	var imgs []map[string]any
	for _, name := range []string{imgDelivName, imgDelivWorker} {
		imgs = append(imgs, map[string]any{
			"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, name, imgDelivC3),
			"digest": roots[[2]string{name, imgDelivC3}],
		})
	}
	record := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, imgDelivCompactJSONBytes(t, map[string]any{"images": imgs})}}, nil)
	for _, name := range []string{imgDelivName, imgDelivWorker} {
		roots[[2]string{name, imgDelivC3 + ".delivery"}] = p.seed("ghcr.io", imgDelivC3+".delivery", record, false, name)
	}
	if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
		t.Fatalf("restore survey failed: %s", res.Stderr)
	}
	start := len(p.calls())
	res := p.importCmd(nil, "--restore")
	if res.ExitCode != 0 {
		t.Fatalf("restore import failed: %s", res.Stderr)
	}
	wantStdout := fmt.Sprintf("delivery of %s: 0 delivered, 0 refused, 0 held, 0 stale\n", imgDelivProject)
	if res.Stdout != wantStdout {
		t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
	}
	copied := p.writes(start)
	isDeliv := make([]bool, len(copied))
	for i, c := range copied {
		isDeliv[i] = strings.HasSuffix(c[len(c)-1], ".delivery")
	}
	if !slices.Equal(isDeliv, []bool{false, false, true, true}) {
		t.Fatalf("copy order .delivery flags = %v", isDeliv)
	}
	order := [][2]string{{imgDelivName, imgDelivC3}, {imgDelivWorker, imgDelivC3}, {imgDelivName, imgDelivC3 + ".delivery"}, {imgDelivWorker, imgDelivC3 + ".delivery"}}
	wantNotices := make([]string, len(order))
	for i, pair := range order {
		wantNotices[i] = fmt.Sprintf("%s/%s/%s:%s: restored from the mirror as %s", imgDelivHarbor, imgDelivProject, pair[0], pair[1], roots[pair])
	}
	if !slices.Equal(imgDelivWords(p.document("import"), "notice"), wantNotices) {
		t.Fatalf("notices = %v, want %v", imgDelivWords(p.document("import"), "notice"), wantNotices)
	}
	for pair, d := range roots {
		if got, ok := p.tag(imgDelivHarbor, pair[1], pair[0]); !ok || got != d {
			t.Fatalf("harbor tag %v = (%q, %v), want %q", pair, got, ok, d)
		}
	}
}

// 60. test_import_completes_a_set_cut_between_two_record_writes (Heavy, 2i)
func TestHeavyImportCompletesASetCutBetweenTwoRecordWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id      string
		changed bool
	}{
		{"interrupted", false},
		{"retained bytes", true},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			img := imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string))
			if tc.changed {
				manifest := imgDelivParseJSONMap(t, img.manifest)
				rawLayers := manifest["layers"].([]any)
				layers := make([]imgDelivLayerSpec, len(rawLayers))
				for i, item := range rawLayers {
					m := item.(map[string]any)
					layers[i] = imgDelivLayerSpec{m["mediaType"].(string), img.blobs[m["digest"].(string)]}
				}
				layers = imgDelivEditedLayers(t, layers, func(d map[string]any) {
					d["publisher"] = map[string]any{"untrusted": "anything"}
					d["supersedes"] = []string{imgDelivC0}
				})
				img = imgDelivRecordImage(t, layers, map[string]any{"annotations": map[string]any{"retained": "as pulled"}})
			}
			original := p.seed(imgDelivHarbor, imgDelivC3+".delivery", img, false)
			for _, item := range bound["members"].([]any) {
				m := item.(map[string]any)
				p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, m["layout"].(string)), false, m["name"].(string))
			}
			p.freshPass()
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			doc := p.fetched(gh)
			recLayout := doc["sets"].([]any)[0].(map[string]any)["record"].(map[string]any)["layout"].(string)
			if !strings.HasPrefix(recLayout, filepath.Join(p.work, "survey", "pull")) {
				t.Fatalf("expected pulled record layout, got %q", recLayout)
			}
			start := len(p.calls())
			imgDelivAssertJSONEqual(t, p.imported()["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
			copied := p.writes(start)
			if len(copied) != 1 || copied[0][len(copied[0])-1] != fmt.Sprintf("docker://%s/%s/%s:%s.delivery", imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3) {
				t.Fatalf("unexpected writes: %v", copied)
			}
			if got, _ := p.tag(imgDelivHarbor, imgDelivC3+".delivery", imgDelivWorker); got != original {
				t.Fatalf("worker record tag = %q, want %q", got, original)
			}
			stored, err := os.ReadFile(filepath.Join(p.registries, imgDelivHarbor, "blobs", strings.TrimPrefix(original, "sha256:")))
			if err != nil || string(stored) != string(img.manifest) {
				t.Fatalf("stored manifest bytes mismatch")
			}
		})
	}
}

// 61. test_import_holds_a_member_record_already_standing_at_another_digest (Heavy, 1i)
func TestHeavyImportHoldsAMemberRecordAlreadyStandingAtAnotherDigest(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
	bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
	img := imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string))
	first := p.seed(imgDelivHarbor, imgDelivC3+".delivery", img, false)
	p.seed("ghcr.io", imgDelivC3+".delivery", img, false)
	manifest := imgDelivParseJSONMap(t, img.manifest)
	rawLayers := manifest["layers"].([]any)
	layers := make([]imgDelivLayerSpec, len(rawLayers))
	for i, item := range rawLayers {
		m := item.(map[string]any)
		layers[i] = imgDelivLayerSpec{m["mediaType"].(string), img.blobs[m["digest"].(string)]}
	}
	changed := p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivRecordImage(t, layers, map[string]any{"annotations": map[string]any{"outer": "different"}}), false, imgDelivWorker)
	for _, item := range bound["members"].([]any) {
		m := item.(map[string]any)
		p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, m["layout"].(string)), false, m["name"].(string))
	}
	p.freshPass()
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	p.fetched(gh)
	start := len(p.calls())
	res := p.imported()
	imgDelivAssertJSONEqual(t, res["imported"], []any{})
	want := []string{fmt.Sprintf("%s:%s.delivery is %s in Harbor and run 103 built %s, and no delivery record at both registries names %s: held, nothing written; an operator decides which digest stands and deletes the tag where it does not",
		imgDelivHarborImage, imgDelivC3, first, changed, first)}
	if !slices.Equal(imgDelivWords(res, "held"), want) {
		t.Fatalf("held = %v, want %v", imgDelivWords(res, "held"), want)
	}
	if len(p.writes(start)) != 0 {
		t.Fatalf("expected no writes, got %v", p.writes(start))
	}
}

// 62. test_import_uses_no_layout_of_a_refused_binding (Heavy, 1i)
func TestHeavyImportUsesNoLayoutOfARefusedBinding(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
	doc := p.document("fetch")
	doc["sets"] = []any{}
	doc["words"] = []any{map[string]any{"kind": "refused", "set": imgDelivBuilder + "@" + imgDelivC3, "text": "a refused binding"}}
	infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, doc), 0o644)
	start := len(p.calls())
	imgDelivAssertJSONEqual(t, p.imported()["imported"], []any{})
	if len(p.writes(start)) != 0 {
		t.Fatalf("expected no writes")
	}
}

// 63. test_import_needs_each_predecessor_in_its_mode (Heavy, 5i)
func TestHeavyImportNeedsEachPredecessorInItsMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mode    string
		files   map[string]map[string]any
		missing string
	}{
		{"pass_empty", "pass", map[string]map[string]any{}, "survey"},
		{"pass_restore_survey", "pass", map[string]map[string]any{"survey": {"mode": "restore"}}, "survey"},
		{"pass_no_fetch", "pass", map[string]map[string]any{"survey": {"mode": "pass"}}, "fetch"},
		{"restore_empty", "restore", map[string]map[string]any{}, "survey"},
		{"restore_pass_survey", "restore", map[string]map[string]any{"survey": {"mode": "pass"}}, "survey"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			for step, doc := range tc.files {
				merged := imgDelivMapMerge(map[string]any{"words": []any{}, "restores": []any{}}, doc)
				infratest.WriteFile(t, filepath.Join(p.work, step+".json"), imgDelivCompactJSONBytes(t, merged), 0o644)
			}
			var extra []string
			if tc.mode == "restore" {
				extra = []string{"--restore"}
			}
			res := p.importCmd(nil, extra...)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := fmt.Sprintf("import needs %s.json from %s, which has not run in %s: nothing read", tc.missing, tc.missing, p.work)
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected %q in stderr, got:\n%s", want, res.Stderr)
			}
			if len(p.calls()) != 0 {
				t.Fatalf("expected no skopeo calls")
			}
		})
	}
}

// 64. test_import_runs_with_only_the_named_environment (Heavy, 1i)
func TestHeavyImportRunsWithOnlyTheNamedEnvironment(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
	res := p.importCmd(map[string]string{
		"TOKEN":            "fixture",
		"WORDS":            "fixture",
		"_DELIVER_CLEAN":   "1",
		"BASH_FUNC_exec%%": "() { :; }",
	})
	if res.ExitCode != 0 {
		t.Fatalf("import failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, p.document("import")["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
	lines := imgDelivSplitLines(infratest.ReadText(t, filepath.Join(p.root, "bin", "skopeo.environment")))
	if len(lines) == 0 {
		t.Fatalf("expected skopeo.environment lines")
	}
	for _, line := range lines {
		names := imgDelivParseJSON(t, []byte(line)).([]any)
		for _, item := range names {
			s := item.(string)
			if s == "TOKEN" || s == "WORDS" || s == "_DELIVER_CLEAN" || s == "BASH_FUNC_exec%%" {
				t.Fatalf("leaked env var %s to skopeo", s)
			}
		}
	}
}

// 65. test_the_publisher_keeps_its_privileged_executable_launch (Heavy, 1i)
func TestHeavyThePublisherKeepsItsPrivilegedExecutableLaunch(t *testing.T) {
	t.Parallel()
	deliverPath := imgDelivDeliverPath(t)
	info, err := os.Stat(deliverPath)
	if err != nil {
		t.Fatalf("stat deliver.sh: %v", err)
	}
	if info.Mode().Perm()&0o111 != 0o111 {
		t.Fatalf("deliver.sh mode %o missing executable bits", info.Mode().Perm())
	}
	text := infratest.ReadText(t, deliverPath)
	lines := imgDelivSplitLines(text)
	if len(lines) == 0 || lines[0] != "#!/bin/bash -p" {
		t.Fatalf("unexpected shebang: %q", lines[0])
	}
	if !strings.Contains(text, "/bin/bash -p -c") {
		t.Fatalf("deliver.sh missing /bin/bash -p -c")
	}
}

// 66. test_the_restore_import_rechecks_its_destinations (Heavy, 4i)
func TestHeavyTheRestoreImportRechecksItsDestinations(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"equal", "equal race", "different race", "unknown name"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("restore")})
			root := p.seed("ghcr.io", imgDelivC3, img, false)
			if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			var raced string
			switch tc {
			case "equal":
				p.seed(imgDelivHarbor, imgDelivC3, img, false)
			case "equal race", "different race":
				raceImg := img
				if tc == "different race" {
					raceImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("other")})
				}
				raced = p.seed(imgDelivHarbor, "fixture-race", raceImg, false)
				p.skopeoControl(map[string]any{"before_copy": map[string]string{fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC3): raced}})
			default:
				doc := p.document("survey")
				doc["restores"].([]any)[0].(map[string]any)["name"] = "alien"
				infratest.WriteFile(t, filepath.Join(p.work, "survey.json"), imgDelivCompactJSONBytes(t, doc), 0o644)
			}
			start := len(p.calls())
			res := p.importCmd(nil, "--restore")
			doc := p.document("import")
			switch tc {
			case "unknown name":
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				want := []string{fmt.Sprintf("import refused %s/%s/alien:%s (alien is not a name of the table): the set is not imported", imgDelivHarbor, imgDelivProject, imgDelivC3)}
				if !slices.Equal(imgDelivWords(doc, "refused"), want) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
				}
				if len(p.calls()[start:]) != 0 {
					t.Fatalf("expected no skopeo calls")
				}
			case "different race":
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				want := []string{fmt.Sprintf("%s:%s: Harbor lists it and serves no manifest, and the mirror's %s does not restore it: held, nothing written; an operator decides which digest stands", imgDelivHarborImage, imgDelivC3, root)}
				if !slices.Equal(imgDelivWords(doc, "held"), want) {
					t.Fatalf("held = %v, want %v", imgDelivWords(doc, "held"), want)
				}
				if got, _ := p.tag(imgDelivHarbor, imgDelivC3); got != raced {
					t.Fatalf("harbor tag = %q, want %q", got, raced)
				}
			default:
				if res.ExitCode != 0 {
					t.Fatalf("expected exit 0, got %d: %s", res.ExitCode, res.Stderr)
				}
				want := []string{fmt.Sprintf("%s:%s: restored from the mirror as %s", imgDelivHarborImage, imgDelivC3, root)}
				if !slices.Equal(imgDelivWords(doc, "notice"), want) {
					t.Fatalf("notice = %v, want %v", imgDelivWords(doc, "notice"), want)
				}
				if got, _ := p.tag(imgDelivHarbor, imgDelivC3); got != root {
					t.Fatalf("harbor tag = %q, want %q", got, root)
				}
				if tc == "equal" && len(p.writes(start)) != 0 {
					t.Fatalf("expected no writes for equal")
				}
			}
		})
	}
}

// 67. test_import_keeps_completed_sets_after_a_builders_limit (Heavy, 3i)
func TestHeavyImportKeepsCompletedSetsAfterABuildersLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"ordinary", "oversized", "redirect target"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
			first := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			builds.qualify(102, imgDelivC2)
			builds.serve(imgDelivC2)
			p.freshPass()
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			second := p.fetched(gh)["sets"].([]any)[0].(map[string]any)
			for _, bound := range []map[string]any{first, second} {
				p.seed(imgDelivHarbor, bound["commit"].(string)+".delivery", imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string)), false)
			}
			other := "keroack/following"
			infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("builder %s %s none workflow_dispatch %s\n", other, imgDelivBuild, imgDelivWorker))
			following := imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{imgDelivWorker, imgDelivWorker}}, other, imgDelivBuild)
			following.qualify(509, imgDelivC9)
			following.serve(imgDelivC9)
			builds.serve(imgDelivC3, imgDelivC2)
			switch tc {
			case "ordinary":
				gh.setRoute(imgDelivArtifacts103, imgDelivHTTPResponse{status: 429})
			case "oversized":
				gh.setRoute(fmt.Sprintf("/repos/%s/actions/artifacts/1030/zip", imgDelivBuilder), imgDelivHTTPResponse{status: 429, body: make([]byte, 1048577)})
			default:
				gh.setStorageRoute("/blob/1030", imgDelivHTTPResponse{status: 403, headers: map[string]string{"retry-after": "60", "Transfer-Encoding": "chunked"}, body: make([]byte, 1048577)})
			}
			p.freshPass()
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			doc := p.fetched(gh)
			var gotSets []string
			for _, item := range doc["sets"].([]any) {
				gotSets = append(gotSets, item.(map[string]any)["set"].(string))
			}
			wantSets := []string{imgDelivBuilder + "@" + imgDelivC2, other + "@" + imgDelivC9}
			if !slices.Equal(gotSets, wantSets) {
				t.Fatalf("sets = %v, want %v", gotSets, wantSets)
			}
			rawWords := doc["words"].([]any)
			if len(rawWords) != 1 || rawWords[0].(map[string]any)["kind"] != "refused" || rawWords[0].(map[string]any)["set"] != nil {
				t.Fatalf("unexpected words: %v", rawWords)
			}
			start := len(p.calls())
			imgDelivAssertJSONEqual(t, p.imported()["imported"], wantSets)
			for _, c := range p.writes(start) {
				if strings.HasSuffix(c[len(c)-1], ":"+imgDelivC3) {
					t.Fatalf("C3 should not have been written: %v", c)
				}
			}
			res, delivered := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected mirror exit 1, got %d", res.ExitCode)
			}
			imgDelivAssertJSONEqual(t, delivered["delivered"], wantSets)
			wantStdout := fmt.Sprintf("delivery of %s: 2 delivered, 1 refused, 0 held, 0 stale\n", imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no ghcr C3.delivery tag")
			}
		})
	}
}

// 68. test_the_pass_delivers_a_bound_set_once_a_reader_can_pull_it (Heavy, 3i)
func TestHeavyThePassDeliversABoundSetOnceAReaderCanPullIt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reader string
		scheme string
	}{
		{"private", "https"},
		{"public QQ==", "https"},
		{"private", "http"},
	}
	for _, tc := range cases {
		t.Run(tc.reader+"/"+tc.scheme, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true, reader: tc.reader, scheme: tc.scheme})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			p.imported()
			if err := os.RemoveAll(filepath.Join(p.work, "fetch")); err != nil {
				t.Fatalf("rmtree fetch: %v", err)
			}
			start := len(p.calls())
			res, doc := p.mirrored()
			if res.ExitCode != 0 {
				t.Fatalf("mirror failed: %s", res.Stderr)
			}
			wantStdout := fmt.Sprintf("delivery of %s: 1 delivered, 0 refused, 0 held, 0 stale\n", imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
			recDigest := bound["record"].(map[string]any)["digest"].(string)
			members := bound["members"].([]any)
			wantDeliv := make([]string, len(members))
			for i, item := range members {
				m := item.(map[string]any)
				wantDeliv[i] = fmt.Sprintf("%s@%s: delivered, %s/%s/%s@%s and its record %s at both registries",
					imgDelivBuilder, imgDelivC3, imgDelivHarbor, imgDelivProject, m["name"], m["digest"], recDigest)
			}
			if !slices.Equal(imgDelivWords(doc, "delivered"), wantDeliv) {
				t.Fatalf("delivered words = %v, want %v", imgDelivWords(doc, "delivered"), wantDeliv)
			}
			copied := p.writes(start)
			isDeliv := make([]bool, len(copied))
			for i, c := range copied {
				isDeliv[i] = strings.HasSuffix(c[len(c)-1], ".delivery")
			}
			if !slices.Equal(isDeliv, []bool{false, false, true, true}) {
				t.Fatalf("copy order = %v", isDeliv)
			}
			for _, call := range copied {
				src := call[len(call)-2]
				if !strings.HasPrefix(src, "docker://"+imgDelivHarbor+"/") || !strings.Contains(src, "@sha256:") {
					t.Fatalf("unexpected mirror copy src: %v", call)
				}
				if !slices.Contains(call, "--src-no-creds") || !slices.Contains(call, "--all") || !slices.Contains(call, "--preserve-digests") {
					t.Fatalf("missing flags in %v", call)
				}
				idx := slices.Index(call, "--dest-authfile")
				if idx < 0 || call[idx+1] != p.authfiles["ghcr.io"] {
					t.Fatalf("wrong --dest-authfile in %v", call)
				}
			}
			calls := p.calls()[start:]
			var pulls, memberPulls, recordPulls [][]string
			for _, c := range calls {
				if c[0] == "validate" {
					memberPulls = append(memberPulls, c)
				}
				if c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "oci:") {
					pulls = append(pulls, c)
					if strings.HasSuffix(c[len(c)-2], recDigest) {
						recordPulls = append(recordPulls, c)
					} else {
						t.Fatalf("an image is downloaded to check it: %v", c)
					}
				}
			}
			if len(memberPulls) != 4 || len(recordPulls) != 4 {
				t.Fatalf("memberPulls=%d recordPulls=%d, want 4/4", len(memberPulls), len(recordPulls))
			}
			for _, call := range memberPulls {
				keys := "keys="
				if strings.HasPrefix(call[len(call)-1], "ghcr.io/") && tc.reader == "private" {
					keys += p.authfiles["ghcr.io"]
				}
				if call[1] != keys || slices.Contains(call, "--insecure") != (tc.scheme == "http") {
					t.Fatalf("check = %v, want %s", call, keys)
				}
			}
			for _, call := range pulls {
				if strings.HasPrefix(call[len(call)-2], "docker://"+imgDelivHarbor) {
					if !slices.Contains(call, "--src-no-creds") {
						t.Fatalf("harbor pull missing --src-no-creds: %v", call)
					}
				} else if tc.reader == "private" {
					idx := slices.Index(call, "--src-authfile")
					if idx < 0 || call[idx+1] != p.authfiles["ghcr.io"] {
						t.Fatalf("private mirror pull missing --src-authfile: %v", call)
					}
				} else {
					idx := slices.Index(call, "--src-registry-token")
					if idx < 0 || call[idx+1] != "QQ==" || slices.Contains(call, "--src-authfile") {
						t.Fatalf("public mirror pull auth mismatch: %v", call)
					}
				}
			}
			if strings.HasPrefix(tc.reader, "public ") {
				var inspections [][]string
				for _, c := range calls {
					if slices.Contains(c, "--registry-token") {
						inspections = append(inspections, c)
					}
				}
				if len(inspections) != 4 {
					t.Fatalf("expected 4 token inspections, got %d", len(inspections))
				}
				for _, c := range inspections {
					if slices.Contains(c, "--authfile") {
						t.Fatalf("public inspection carried --authfile: %v", c)
					}
				}
			}
			for _, item := range members {
				m := item.(map[string]any)
				nm := m["name"].(string)
				if got, _ := p.tag("ghcr.io", imgDelivC3, nm); got != m["digest"].(string) {
					t.Fatalf("mirror commit tag mismatch for %s", nm)
				}
				if got, _ := p.tag("ghcr.io", imgDelivC3+".delivery", nm); got != recDigest {
					t.Fatalf("mirror record tag mismatch for %s", nm)
				}
			}
			checksDir := filepath.Join(p.work, "mirror", "check")
			_ = filepath.WalkDir(checksDir, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && d.Name() == "index.json" {
					t.Errorf("leftover check index.json at %s", path)
				}
				return nil
			})
			lastReader := -1
			firstRecord := len(calls)
			for i, c := range calls {
				for _, mp := range memberPulls {
					if slices.Equal(c, mp) && i > lastReader {
						lastReader = i
					}
				}
				if c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "docker://") && strings.HasSuffix(c[len(c)-1], ".delivery") && i < firstRecord {
					firstRecord = i
				}
			}
			if lastReader >= firstRecord {
				t.Fatalf("lastReader=%d >= firstRecord=%d", lastReader, firstRecord)
			}
			for _, call := range recordPulls {
				idx := imgDelivSliceIndexOf(calls, call)
				if strings.HasPrefix(call[len(call)-2], "docker://"+imgDelivHarbor) {
					if idx >= firstRecord {
						t.Fatalf("harbor record pull %d not before firstRecord %d", idx, firstRecord)
					}
				} else {
					repo := strings.SplitN(call[len(call)-2], "@", 2)[0]
					writeIdx := -1
					for i, c := range calls {
						if c[0] == "copy" && c[len(c)-1] == repo+":"+imgDelivC3+".delivery" {
							writeIdx = i
							break
						}
					}
					if writeIdx < 0 || writeIdx >= idx {
						t.Fatalf("mirror record write %d not before readback pull %d", writeIdx, idx)
					}
				}
			}
			for _, call := range calls {
				if call[0] == "validate" {
					continue
				}
				expected := []string{"--tls-verify=false"}
				if call[0] == "copy" {
					expected = []string{"--src-tls-verify=false", "--dest-tls-verify=false"}
				}
				if tc.scheme == "http" {
					if !slices.Equal(call[1:1+len(expected)], expected) {
						t.Fatalf("http call missing tls flags: %v", call)
					}
				} else {
					for _, a := range call {
						if strings.Contains(a, "tls-verify") {
							t.Fatalf("https call had tls-verify: %v", call)
						}
					}
				}
			}
		})
	}
}

// 69. test_the_pass_run_again_writes_nothing (Heavy, 1i)
func TestHeavyThePassRunAgainWritesNothing(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
	p.imported()
	if res, _ := p.mirrored(); res.ExitCode != 0 {
		t.Fatalf("first mirror failed: %s", res.Stderr)
	}
	p.freshPass()
	start, asked := len(p.calls()), len(p.curlCalls())
	res, doc := p.fullPass(gh)
	if res.ExitCode != 0 {
		t.Fatalf("second pass failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
	if len(p.writes(start)) != 0 {
		t.Fatalf("expected no writes on rerun")
	}
	imgDelivAssertJSONEqual(t, p.document("fetch")["sets"], []any{})
	reads := map[string]int{}
	for _, call := range p.calls()[start:] {
		if slices.Contains(call, "inspect") {
			reads[strings.TrimPrefix(call[len(call)-1], "docker://")]++
		}
	}
	address := strings.NewReplacer("https://", "", "/v2/", "/", "/manifests/", ":")
	for _, call := range p.curlCalls()[asked:] {
		for _, arg := range call["arguments"].([]any) {
			if url, ok := arg.(string); ok && strings.Contains(url, "/manifests/") {
				reads[address.Replace(url)]++
			}
		}
	}
	if len(reads) == 0 {
		t.Fatal("the rerun read no tag")
	}
	for reference, n := range reads {
		if n != 1 {
			t.Errorf("read %s %d times with nothing to write, want once", reference, n)
		}
	}
}

func TestHeavyThePassDeliversOverConnectionsThatDrop(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	p.skopeoControl(map[string]any{"dropped": 1})
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
	p.imported()
	res, doc := p.mirrored()
	if res.ExitCode != 0 || len(imgDelivWords(doc, "refused")) != 0 {
		t.Fatalf("mirror: exit %d, refused %v: %s", res.ExitCode, imgDelivWords(doc, "refused"), res.Stderr)
	}
	if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); !ok {
		t.Fatal("the set was not delivered")
	}
}

func TestHeavyThePassDeliversNoImageThatTheMirrorHoldsInPart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dual, other bool
		changes     map[string]any
		says        string
	}{
		"an image that the mirror labels as an index":      {false, false, map[string]any{"called_index": "ghcr.io"}, "cannot pull it from the mirror"},
		"one whose manifest names another, complete image": {false, true, map[string]any{"called_index": "ghcr.io"}, "names other images"},
		"the second image of an index":                     {true, false, map[string]any{}, "cannot pull it from the mirror"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			archive := imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{layer: []byte("arm64")}}
			var img imgDelivImage
			if tc.other {
				other := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("complete")})
				p.seed("ghcr.io", "other", other, false)
				entry := imgDelivDescriptor(imgDelivManifest, other.manifest)
				entry["platform"] = map[string]any{"os": "linux", "architecture": "amd64"}
				archive.image.manifestExtra = map[string]any{"manifests": []any{entry}}
			}
			if tc.dual {
				img = imgDelivDualIndex(t, "unavailable layer")
				archive = imgDelivOCIArchiveOpts{rootedImage: &img}
				infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("profile %s dual\n", imgDelivName))
			}
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: &archive})
			if tc.dual {
				imgDelivAttachDualReceipt(t, builds, 103, imgDelivC3, imgDelivName, img, builds.archives[103])
			}
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			if words := imgDelivWords(p.fetched(gh), "refused"); len(words) != 0 {
				t.Fatalf("fetch refused %v", words)
			}
			refused := imgDelivWords(p.imported(), "refused")
			tc.changes["omit_registry_blob"] = map[string]string{"ghcr.io": imgDelivDigest([]byte("arm64"))}
			p.skopeoControl(tc.changes)
			res, doc := p.mirrored()
			refused = append(refused, imgDelivWords(doc, "refused")...)
			if res.ExitCode != 1 || len(refused) != 1 || !strings.Contains(refused[0], tc.says) {
				t.Fatalf("exit %d, refused %v: %s", res.ExitCode, refused, res.Stderr)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
		})
	}
}

func TestHeavySurveyReadsTagsSideBySide(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	refusals := []struct{ name, why string }{
		{"short of its length", "HTTP 200, curl 18"},
		{"cut short without a length", "not whole, or not the one the registry names"},
		{"encoded", "not whole, or not the one the registry names"},
		{"a fragment under its own digest", "not whole, or not the one the registry names"},
		{"encoded under its own digest", "not whole, or not the one the registry names"},
		{"whole under another's digest", "not whole, or not the one the registry names"},
		{"no document beside two", "not whole, or not the one the registry names"},
		{"no object", "not whole, or not the one the registry names"},
		{"two documents", "not whole, or not the one the registry names"},
		{"an encoding that completes the digest", "HTTP 200 without a digest, or encoded"},
		{"an empty encoding before another", "HTTP 200 without a digest, or encoded"},
		{"two digests", "HTTP 200 without a digest, or encoded"},
		{"marked as encoded", "HTTP 200 without a digest, or encoded"},
		{"without a digest", "HTTP 200 without a digest, or encoded"},
		{"larger than its bound", "HTTP 200, curl 63"},
		{"redirected", "HTTP 302"},
		{"forbidden", "HTTP 403"},
		{"always throttled", "HTTP 429"},
		{"token redirected", "no pull token"},
		{"token larger than its bound", "no pull token"},
	}
	var pass, reads atomic.Int32
	var mutex sync.Mutex
	asked := map[string]int{}
	gates := map[string]chan struct{}{}
	// count tells how often a request came in this pass, and opens its repository's gate at the eighth manifest.
	count := func(address string) (int, chan struct{}) {
		mutex.Lock()
		defer mutex.Unlock()
		request := fmt.Sprint(pass.Load(), address)
		repository, _, manifest := strings.Cut(request, "/manifests/")
		if asked[request]++; !manifest {
			return asked[request], nil
		}
		if gates[repository] == nil {
			gates[repository] = make(chan struct{})
		}
		if asked[repository]++; asked[repository] == 8 {
			close(gates[repository])
		}
		return asked[request], gates[repository]
	}
	trap := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("survey followed a redirect")
	}))
	defer trap.Close()
	manifest := func(tag string) string { return fmt.Sprintf(`{"schemaVersion":2,"of":%q}`, tag) }
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, now := r.Header.Get("Authorization"), int(pass.Load())
		if mirror := r.URL.Path == "/token" || strings.Contains(r.URL.Path, "/keroack/"); mirror != (r.TLS != nil) {
			t.Error("the mirror is asked over TLS alone, this Harbor without")
		}
		refusal := ""
		if now >= 2 {
			refusal = refusals[now-2].name
		}
		turn, gate := count(r.URL.Path)
		if gate == nil {
			want := ""
			if r.URL.Path == "/token" {
				want = "Basic ZmFrZTprZXk="
			}
			if auth != want {
				t.Error("wrong token credential")
			}
			switch {
			case now == 1 && turn == 1:
				// The answer of a failed try must not spoil the next one.
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"errors":[]}`)
			case refusal == "token redirected":
				http.Redirect(w, r, trap.URL, http.StatusFound)
			case refusal == "token larger than its bound":
				fmt.Fprintf(w, `{"token":"fake.bearer"}%70000s`, "")
			default:
				fmt.Fprint(w, `{"token":"fake.bearer"}`)
			}
			return
		}
		if auth != "Bearer fake.bearer" || r.Method != "GET" || r.Header.Get("Accept") != "application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, "+
			"application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json" {
			t.Error("expected authenticated GET of the four kinds of manifest")
		}
		reads.Add(1)
		select {
		case <-gate:
		case <-r.Context().Done():
		}
		body := manifest(path.Base(r.URL.Path))
		own := func(body string) {
			w.Header().Set("Docker-Content-Digest", imgDelivDigest([]byte(body)))
			fmt.Fprint(w, body)
		}
		w.Header().Set("Docker-Content-Digest", imgDelivDigest([]byte(body)))
		if strings.Contains(r.URL.Path, "/keroack/") {
			switch tag := path.Base(r.URL.Path); {
			case tag == imgDelivC1 && now == 0 && turn == 1, tag == imgDelivC0 && refusal == "always throttled":
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusTooManyRequests)
			case tag == imgDelivC1 && refusal == "no document beside two":
				own(" ")
				return
			case tag != imgDelivC0:
			case now == 0 && turn == 1:
				panic(http.ErrAbortHandler) // one lost connection among hundreds must not end a pass
			case now == 1:
				own("{ }")
				return
			case refusal == "whole under another's digest":
				fmt.Fprint(w, "{ }")
				return
			case refusal == "no document beside two":
				own("{}{}")
				return
			case refusal == "no object":
				own("null")
				return
			case refusal == "two documents":
				own("{}{}")
				return
			case refusal == "an encoding that completes the digest":
				digest := imgDelivDigest([]byte(body))
				w.Header().Set("Docker-Content-Digest", digest[:len(digest)-2])
				w.Header().Set("Content-Encoding", digest[len(digest)-2:])
			case refusal == "an empty encoding before another":
				w.Header()["Content-Encoding"] = []string{"", "gzip"}
			case refusal == "two digests":
				w.Header().Add("Docker-Content-Digest", imgDelivDigest([]byte("{ }")))
			case refusal == "marked as encoded":
				w.Header().Set("Content-Encoding", "gzip")
			case refusal == "short of its length":
				w.Header().Set("Content-Length", "1000")
			case refusal == "cut short without a length":
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				fmt.Fprint(w, "{")
				return
			case refusal == "a fragment under its own digest":
				own("{")
				return
			case strings.HasPrefix(refusal, "encoded"):
				var bytes bytes.Buffer
				packed := gzip.NewWriter(&bytes)
				fmt.Fprint(packed, body)
				packed.Close()
				if refusal == "encoded" {
					fmt.Fprint(w, bytes.String())
				} else {
					own(bytes.String())
				}
				return
			case refusal == "without a digest":
				w.Header().Set("Docker-Content-Digest", auth)
			case refusal == "larger than its bound":
				fmt.Fprintf(w, "{%4194304s}", "")
				return
			case refusal == "redirected":
				w.Header().Set("Location", trap.URL)
				w.WriteHeader(http.StatusFound)
				fmt.Fprint(w, auth)
				return
			case refusal == "forbidden":
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, auth)
				return
			}
		}
		fmt.Fprint(w, body)
	})
	server, mirror := httptest.NewServer(answer), httptest.NewTLSServer(answer)
	defer server.Close()
	defer mirror.Close()
	infratest.WriteText(t, filepath.Join(p.registries, strings.TrimPrefix(mirror.URL, "https://"), "ca.crt"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: mirror.Certificate().Raw})))
	hosts := map[string]string{"core": strings.TrimPrefix(server.URL, "http://"), "keroack/core": strings.TrimPrefix(mirror.URL, "https://")}
	lines := p.tableLines(imgDelivTableOpts{})
	lines[0], lines[1] = "harbor "+server.URL+" core", "mirror "+hosts["keroack/core"]+"/keroack private"
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	infratest.WriteText(t, p.authfiles["ghcr.io"], fmt.Sprintf(`{"auths":{"%s":{"auth":"ZmFrZTprZXk="}}}`, hosts["keroack/core"]))
	digests := map[string]any{}
	for repo, host := range hosts {
		for i := range 10 {
			tag := imgDelivSHA1Hex(fmt.Sprintf("c%d", i))
			infratest.WriteText(t, filepath.Join(p.registries, host, "tags", strings.ReplaceAll(repo, "/", "%2F")+"%2F"+imgDelivName, tag), "")
			digests[tag] = imgDelivDigest([]byte(manifest(tag)))
		}
	}
	survey := func() infratest.CmdResult {
		p.freshPass()
		return p.survey(nil)
	}
	// Per side a list, a token and a batch; one token and batch more for the two lost answers of
	// the first pass, one token more per side for the refused ones of the second.
	for i, want := range []struct{ commands, reads, held int }{{8, 22, 0}, {8, 20, 1}} {
		pass.Store(int32(i))
		reads.Store(0)
		before := len(p.calls()) + len(p.curlCalls())
		if res := survey(); res.ExitCode != 0 {
			t.Fatalf("pass %d: %s", i, res.Stderr)
		}
		if n, m := len(p.calls())+len(p.curlCalls())-before, int(reads.Load()); n != want.commands || m != want.reads {
			t.Fatalf("pass %d: %d commands and %d reads, want %d and %d", i, n, m, want.commands, want.reads)
		}
		if i == 0 {
			imgDelivAssertJSONEqual(t, p.document("survey")["repositories"], map[string]any{imgDelivName: map[string]any{"harbor": digests, "mirror": digests}})
		}
		if held := imgDelivWords(p.document("survey"), "held"); len(held) != want.held || i == 1 && !strings.Contains(held[0], imgDelivDigest([]byte("{ }"))) {
			t.Fatalf("pass %d held %v", i, held)
		}
	}
	for i, refusal := range refusals {
		pass.Store(int32(i + 2))
		if res := survey(); res.ExitCode != 1 || !strings.Contains(res.Stderr, "refused") || !strings.Contains(res.Stderr, refusal.why) || imgDelivPathExists(filepath.Join(p.work, "survey.json")) {
			t.Errorf("%s: want a refusal for %q: %+v", refusal.name, refusal.why, res)
		}
		_ = filepath.WalkDir(p.work, func(name string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() && strings.Contains(infratest.ReadText(t, name), "fake.bearer") {
				t.Errorf("%s: %s keeps the credential", refusal.name, name)
			}
			return err
		})
	}
	if log := infratest.ReadText(t, p.curlLog); strings.Contains(log, "fake.bearer") || strings.Contains(log, "ZmFrZTprZXk=") {
		t.Fatal("credential in curl arguments")
	}
}

func TestHeavySurveyReadsARepeatedTagOnce(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	tag := fmt.Sprintf("%040x", 1)
	image := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(tag)})
	p.seed(imgDelivHarbor, tag, image, false)
	p.seed("ghcr.io", tag, image, false)
	p.skopeoControl(map[string]any{"list_twice": true})
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	reads := 0
	for _, call := range p.calls() {
		if slices.Contains(call, "inspect") {
			reads++
		}
	}
	if reads != 2 || len(p.curlCalls()) != 0 {
		t.Fatalf("%d reads and %d batches of one tag listed twice, want one read per side", reads, len(p.curlCalls()))
	}
}

func TestHeavySurveyNamesTheToolItLacks(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	tools := t.TempDir()
	for _, tool := range []string{"cat", "dirname", "env", "jq", "mktemp", "sha256sum", "stat"} {
		if err := os.Symlink(infratest.RequireExecutable(t, tool, "a prerequisite of the survey"), filepath.Join(tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	infratest.WriteExecutable(t, filepath.Join(tools, "skopeo"), "#!/bin/sh\n")
	if res := p.survey(map[string]string{"PATH": tools}); res.ExitCode == 0 || !strings.Contains(res.Stderr, "curl is required") {
		t.Fatalf("survey ended %d with %q", res.ExitCode, res.Stderr)
	}
}

func TestHeavySurveyRefusesAListThatIsNone(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{`{}`, `{"Tags":false}`, `null`} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			p.skopeoControl(map[string]any{"list_answer": answer})
			if res := p.survey(nil); res.ExitCode == 0 || !strings.Contains(res.Stderr, "an unreadable tag list") {
				t.Fatalf("survey ended %d with %q, want a refusal", res.ExitCode, res.Stderr)
			}
		})
	}
}

func TestHeavySurveyRefusesATagItCannotHash(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	tag := fmt.Sprintf("%040x", 1)
	image := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(tag)})
	p.seed(imgDelivHarbor, tag, image, false)
	p.seed("ghcr.io", tag, image, false)
	p.skopeoControl(map[string]any{"inspect_warning": "sha256:" + strings.Repeat("e", 64)})
	hash := infratest.RequireExecutable(t, "sha256sum", "the stub hashes everything else with it")
	infratest.WriteExecutable(t, filepath.Join(filepath.Dir(p.skopeoFixture), "sha256sum"),
		"#!/bin/sh\ncase \"$PWD\" in */manifests) exit 1 ;; esac\nexec "+hash+" \"$@\"\n")
	res := p.survey(nil)
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "refused") {
		t.Fatalf("survey ended %d with %q, want a refusal", res.ExitCode, res.Stderr)
	}
}

// 70. test_a_planted_record_never_reaches_the_mirror (Heavy, 2i)
func TestHeavyAPlantedRecordNeverReachesTheMirror(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"different member", "no bound run"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string)), false)
			if tc == "different member" {
				p.seed(imgDelivHarbor, imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("planted")}), false)
			} else {
				builds.runs[imgDelivBuild] = []map[string]any{}
				builds.serve(imgDelivC3)
			}
			p.freshPass()
			res, doc := p.fullPass(gh)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("planted record reached mirror")
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
			text := strings.Join(imgDelivWords(p.document("fetch"), "held"), "\n")
			wantSub := "no bound run of " + imgDelivBuild
			if tc == "different member" {
				wantSub = "and run 103 built"
			}
			if !strings.Contains(text, wantSub) {
				t.Fatalf("expected %q in held words %q", wantSub, text)
			}
		})
	}
}

// 71. test_the_mirror_is_never_copied_into_harbor (Heavy, 1i)
func TestHeavyTheMirrorIsNeverCopiedIntoHarbor(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("mirror only")}), false)
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.serve(imgDelivC3)
	res, doc := p.fullPass(gh)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d", res.ExitCode)
	}
	if !strings.Contains(strings.Join(imgDelivWords(p.document("survey"), "held"), "\n"), "Harbor does not list it") {
		t.Fatalf("expected Harbor does not list it in survey held words")
	}
	if len(p.writes(0)) != 0 {
		t.Fatalf("expected no writes")
	}
	if _, ok := p.tag(imgDelivHarbor, imgDelivC3); ok {
		t.Fatalf("mirror was copied into harbor")
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
}

// 72. test_a_differing_mirror_tag_is_held_and_nothing_is_written (Heavy, 2i)
func TestHeavyADifferingMirrorTagIsHeldAndNothingIsWritten(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before mirror", "after copy"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			p.imported()
			_ = os.Remove(filepath.Join(p.registries, "ghcr.io", "immutable"))
			seedTag := "fixture-other"
			if when == "before mirror" {
				seedTag = imgDelivC3
			}
			changed := p.seed("ghcr.io", seedTag, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("different")}), false)
			if when == "after copy" {
				p.skopeoControl(map[string]any{"after_copy": map[string]string{fmt.Sprintf("docker://%s:%s", imgDelivMirrorImage, imgDelivC3): changed}})
			}
			start := len(p.calls())
			res, doc := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			wantStdout := fmt.Sprintf("delivery of %s: 0 delivered, 0 refused, 1 held, 0 stale\n", imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
			m0Digest := bound["members"].([]any)[0].(map[string]any)["digest"].(string)
			wantHeld := []string{fmt.Sprintf("%s:%s is %s in Harbor and %s in the mirror: held, nothing written; an operator decides which digest stands and deletes the tag at the other registry",
				imgDelivHarborImage, imgDelivC3, m0Digest, changed)}
			if !slices.Equal(imgDelivWords(doc, "held"), wantHeld) {
				t.Fatalf("held = %v, want %v", imgDelivWords(doc, "held"), wantHeld)
			}
			wantWrites := 1
			if when == "before mirror" {
				wantWrites = 0
			}
			if len(p.writes(start)) != wantWrites {
				t.Fatalf("writes = %d, want %d", len(p.writes(start)), wantWrites)
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no mirror .delivery tag")
			}
		})
	}
}

// 73. test_a_mirror_refusal_leaves_the_set_undelivered (Heavy, 1i)
func TestHeavyAMirrorRefusalLeavesTheSetUndelivered(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
	p.imported()
	p.skopeoControl(map[string]any{"copy_failure_destination": fmt.Sprintf("docker://%s:%s", imgDelivMirrorImage, imgDelivC3)})
	res, doc := p.mirrored()
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d", res.ExitCode)
	}
	want := []string{fmt.Sprintf("the mirror refused %s (fixture copy refused): Harbor holds it, the set is not delivered", imgDelivMirrorImage)}
	if !slices.Equal(imgDelivWords(doc, "refused"), want) {
		t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
	if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
		t.Fatalf("expected no mirror .delivery tag")
	}
}

// 74. test_a_set_interrupted_after_import_is_delivered_by_the_next_pass (Heavy, 1i)
func TestHeavyASetInterruptedAfterImportIsDeliveredByTheNextPass(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
	original := p.document("fetch")["sets"].([]any)[0].(map[string]any)["record"].(map[string]any)["digest"].(string)
	p.imported()
	p.freshPass()
	start := len(p.calls())
	res, doc := p.fullPass(gh)
	if res.ExitCode != 0 {
		t.Fatalf("fullPass failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
	recLayout := p.document("fetch")["sets"].([]any)[0].(map[string]any)["record"].(map[string]any)["layout"].(string)
	if !strings.HasPrefix(recLayout, filepath.Join(p.work, "survey", "pull")) {
		t.Fatalf("expected pulled record layout, got %q", recLayout)
	}
	for _, c := range p.writes(start) {
		if !strings.Contains(c[len(c)-1], "ghcr.io") {
			t.Fatalf("unexpected non-mirror write: %v", c)
		}
	}
	if got, _ := p.tag("ghcr.io", imgDelivC3+".delivery", imgDelivWorker); got != original {
		t.Fatalf("worker mirror record = %q, want %q", got, original)
	}
}

// 75. test_mirror_leaves_a_builders_newer_sets_until_its_older_set_is_delivered (Heavy, 2i)
func TestHeavyMirrorLeavesABuildersNewerSetsUntilItsOlderSetIsDelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"a pending set before a candidate", "two pending sets"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPendingBeforeCandidate(t, p, gh)
			if tc == "two pending sets" {
				if res := p.survey(nil); res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				p.fetched(gh)
				p.imported()
				p.freshPass()
			}
			res, doc := p.fullPass(gh)
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no C3.delivery on mirror")
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3); ok {
				t.Fatalf("expected no C3 on mirror")
			}
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			want := []string{fmt.Sprintf("%s@%s: left for the next pass behind %s@%s, which was not delivered", imgDelivBuilder, imgDelivC3, imgDelivBuilder, imgDelivC2)}
			if !slices.Equal(imgDelivWords(doc, "notice"), want) {
				t.Fatalf("notice = %v, want %v", imgDelivWords(doc, "notice"), want)
			}

			p.skopeoControl(map[string]any{"copy_failure_destination": nil})
			p.freshPass()
			res, doc = p.fullPass(gh)
			imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC2, imgDelivBuilder + "@" + imgDelivC3})
			if len(imgDelivWords(p.document("fetch"), "held")) != 0 {
				t.Fatalf("unexpected held words")
			}
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d: %s", res.ExitCode, res.Stderr)
			}
		})
	}
}

// 76. test_mirror_leaves_nothing_behind_a_held_or_fenced_set (Heavy, 3i)
func TestHeavyMirrorLeavesNothingBehindAHeldOrFencedSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"held at import", "held at the mirror", "fenced"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPendingBeforeCandidate(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			fetch := p.fetched(gh)
			if tc == "held at import" {
				p.seed(imgDelivHarbor, imgDelivC2, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("another digest")}), false)
			}
			importDoc := p.imported()
			if tc == "held at the mirror" {
				p.seed("ghcr.io", imgDelivC2, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("another digest")}), false)
			} else if tc == "fenced" {
				fetch["sets"].([]any)[0].(map[string]any)["members"] = []any{}
				infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, fetch), 0o644)
			}
			res, doc := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
			if len(imgDelivWords(doc, "notice")) != 0 {
				t.Fatalf("expected no notices, got %v", imgDelivWords(doc, "notice"))
			}
			kind := "held"
			if tc == "fenced" {
				kind = "refused"
			}
			stepDoc := doc
			if tc == "held at import" {
				stepDoc = importDoc
			}
			var gotSets []string
			for _, item := range stepDoc["words"].([]any) {
				m := item.(map[string]any)
				if m["kind"] == kind {
					gotSets = append(gotSets, m["set"].(string))
				}
			}
			if !slices.Equal(gotSets, []string{imgDelivBuilder + "@" + imgDelivC2}) {
				t.Fatalf("matching %s sets = %v, want [C2]", kind, gotSets)
			}
		})
	}
}

// 77. test_mirror_leaves_newer_sets_only_of_the_builder_whose_import_failed (Heavy, 1i)
func TestHeavyMirrorLeavesNewerSetsOnlyOfTheBuilderWhoseImportFailed(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPendingBeforeCandidate(t, p, gh)
	other := "keroack/following"
	infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("builder %s %s none workflow_dispatch %s\n", other, imgDelivBuild, imgDelivWorker))
	following := imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{imgDelivWorker, imgDelivWorker}}, other, imgDelivBuild)
	following.qualify(509, imgDelivC9)
	following.serve(imgDelivC9)
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	p.fetched(gh)
	p.skopeoControl(map[string]any{"inspect_failure": fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC2)})
	imgDelivAssertJSONEqual(t, p.imported()["imported"], []string{imgDelivBuilder + "@" + imgDelivC3, other + "@" + imgDelivC9})
	res, doc := p.mirrored()
	imgDelivAssertJSONEqual(t, doc["delivered"], []string{other + "@" + imgDelivC9})
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d", res.ExitCode)
	}
	want := []string{fmt.Sprintf("%s@%s: left for the next pass behind %s@%s, which was not delivered", imgDelivBuilder, imgDelivC3, imgDelivBuilder, imgDelivC2)}
	if !slices.Equal(imgDelivWords(doc, "notice"), want) {
		t.Fatalf("notice = %v, want %v", imgDelivWords(doc, "notice"), want)
	}
}

// 78. test_the_pass_counts_a_rate_limit_as_refused (Heavy, 1i)
func TestHeavyThePassCountsARateLimitAsRefused(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	gh.setRoute(fmt.Sprintf("/repos/%s/branches/main", imgDelivBuilder), imgDelivHTTPResponse{status: 429})
	res, doc := p.fullPass(gh)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d", res.ExitCode)
	}
	wantStdout := fmt.Sprintf("delivery of %s: 0 delivered, 1 refused, 0 held, 0 stale\n", imgDelivProject)
	if res.Stdout != wantStdout {
		t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
	}
	if p.document("fetch")["words"].([]any)[0].(map[string]any)["set"] != nil {
		t.Fatalf("expected nil set on rate limit word")
	}
	imgDelivAssertJSONEqual(t, doc["words"], []any{})
}

// 79. test_the_pass_counts_staleness_without_holding_the_set (Heavy, 1i)
func TestHeavyThePassCountsStalenessWithoutHoldingTheSet(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	p.writeTable(imgDelivTableOpts{staleAfter: 1})
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.qualify(103, imgDelivC3, imgDelivBuildOpts{age: 120, hasAge: true})
	builds.serve(imgDelivC3)
	res, doc := p.fullPass(gh)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d", res.ExitCode)
	}
	imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
	wantStdout := fmt.Sprintf("delivery of %s: 1 delivered, 0 refused, 0 held, 1 stale\n", imgDelivProject)
	if res.Stdout != wantStdout {
		t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
	}
}
