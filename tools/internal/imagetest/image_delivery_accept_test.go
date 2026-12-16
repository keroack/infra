package imagetest_test

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
)

// accept appends the owner's accept rows to the delivery table the pass reads.
func (p *imgDelivPublisher) accept(rows ...string) {
	p.t.Helper()
	file, err := os.OpenFile(p.table, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		p.t.Fatalf("open table: %v", err)
	}
	defer file.Close()
	for _, row := range rows {
		if _, err := fmt.Fprintln(file, row); err != nil {
			p.t.Fatalf("append table: %v", err)
		}
	}
}

func imgDelivAcceptRow(name, tag, digest string) string {
	return fmt.Sprintf("accept %s:%s %s", name, tag, digest)
}

// A mirror-only tag the table accepts at its exact digest stays unwritten, is named in the log,
// and fails no pass; another digest or another tag still holds and fails it.
func TestHeavyAnAcceptedMirrorOnlyTagIsNamedAndFailsNoPass(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id       string
		accepted func(seeded string) string
		extra    bool
		exit     int
		held     int
	}{
		{"exact digest", func(seeded string) string { return seeded }, false, 0, 0},
		{"another digest", func(string) string { return imgDelivAnother }, false, 1, 1},
		{"an unaccepted second tag", func(seeded string) string { return seeded }, true, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			seeded := p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("mirror only")}), false)
			if tc.extra {
				p.seed("ghcr.io", "v1.0.0", imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("later alias")}), false)
			}
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve(imgDelivC3)
			p.freshPass()
			p.accept(imgDelivAcceptRow(imgDelivName, imgDelivC3, tc.accepted(seeded)))
			surveyed := p.survey(nil)
			if surveyed.ExitCode != 0 {
				t.Fatalf("survey failed (exit %d): %s", surveyed.ExitCode, surveyed.Stderr)
			}
			imgDelivAssertJSONEqual(t, p.fetched(gh)["sets"], []any{})
			p.imported()
			res, doc := p.mirrored()
			if res.ExitCode != tc.exit {
				t.Fatalf("expected exit %d, got %d: %s", tc.exit, res.ExitCode, res.Stderr)
			}
			survey := p.document("survey")
			if got := len(imgDelivWords(survey, "held")); got != tc.held {
				t.Fatalf("expected %d held words, got %d: %v", tc.held, got, survey["words"])
			}
			if tc.exit == 0 {
				want := fmt.Sprintf("%s:%s is %s in the mirror and Harbor does not list it: accepted by the delivery table, nothing written",
					imgDelivHarborImage, imgDelivC3, seeded)
				if got := imgDelivWords(survey, "accepted"); len(got) != 1 || got[0] != want {
					t.Fatalf("expected accepted word %q, got %v", want, got)
				}
				if !strings.Contains(surveyed.Stderr, want) {
					t.Fatalf("expected the acceptance in the survey log, got %s", surveyed.Stderr)
				}
				wantStdout := fmt.Sprintf("delivery of %s: 1 accepted by the delivery table\ndelivery of %s: 0 delivered, 0 refused, 0 held, 0 stale\n",
					imgDelivProject, imgDelivProject)
				if res.Stdout != wantStdout {
					t.Fatalf("expected stdout %q, got %q", wantStdout, res.Stdout)
				}
			}
			if len(p.writes(0)) != 0 {
				t.Fatalf("expected no writes, got %v", p.writes(0))
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
		})
	}
}

// A stranded pending set is accepted only when every record alias Harbor serves for it, pulled or
// not, has a row at the digest Harbor serves.
func TestHeavyFetchAcceptsAStrandedSetOnlyWhenEveryRecordIsAccepted(t *testing.T) {
	t.Parallel()
	record := imgDelivC0 + ".delivery"
	cases := []struct {
		id       string
		accepted []string
		harbor   map[string]any // the worker's record in Harbor; absent from Harbor when nil
		pulled   []string
		kind     string
	}{
		{"every alias", []string{imgDelivName, imgDelivWorker}, map[string]any{record: imgDelivAnother}, []string{imgDelivName, imgDelivWorker}, "accepted"},
		{"one alias of two", []string{imgDelivName}, map[string]any{record: imgDelivAnother}, []string{imgDelivName, imgDelivWorker}, "held"},
		{"an alias survey did not pull", []string{imgDelivName}, map[string]any{record: imgDelivAnother}, []string{imgDelivName}, "held"},
		{"an alias Harbor lists and does not serve", []string{imgDelivName, imgDelivWorker}, map[string]any{record: nil}, []string{imgDelivName}, "held"},
		{"no record Harbor lists", []string{imgDelivName, imgDelivWorker}, nil, []string{imgDelivWorker}, "held"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			names := []string{imgDelivName, imgDelivWorker}
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{targets: []imgDelivTargetPair{{names[0], names[0]}, {names[1], names[1]}}})
			builds.qualify(103, imgDelivC3)
			builds.serve(imgDelivC3, imgDelivC2, imgDelivC1, imgDelivC0)
			never := t.TempDir()
			var records []map[string]any
			for _, n := range tc.pulled {
				records = append(records, map[string]any{"name": n, "commit": imgDelivC0, "digest": imgDelivAnother, "layout": never})
			}
			records = append(records, map[string]any{"name": imgDelivName, "commit": imgDelivC9, "digest": imgDelivAnother, "layout": never})
			harbor := map[string]map[string]any{imgDelivWorker: tc.harbor}
			if tc.harbor != nil {
				harbor[imgDelivName] = imgDelivMapMerge(imgDelivDelivered(), map[string]any{record: imgDelivAnother})
			}
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{harbor: harbor, records: records})
			for _, n := range tc.accepted {
				p.accept(imgDelivAcceptRow(n, imgDelivC0+".delivery", imgDelivAnother))
			}
			doc := p.fetched(gh)
			text := imgDelivF16(imgDelivC0, "an older set")
			if tc.kind == "accepted" {
				text = strings.TrimSuffix(text, "held, nothing written; an operator decides whether it stands") +
					"accepted by the delivery table, nothing written"
			}
			imgDelivAssertJSONEqual(t, doc["words"], []any{
				map[string]any{"kind": tc.kind, "set": imgDelivBuilder + "@" + imgDelivC0, "text": text},
				map[string]any{"kind": "held", "set": imgDelivBuilder + "@" + imgDelivC9, "text": imgDelivF16(imgDelivC9, "outside the commits of main this pass reads")},
			})
		})
	}
}

// An accepted pending set never hides a run fetch refused, and the walk passes it as it passes a hold.
func TestHeavyFetchAcceptanceKeepsARefusalAndTheWalk(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id    string
		build func(*imgDelivBuilds)
		kind  string
		sets  []any
	}{
		{"a refused run", func(b *imgDelivBuilds) {
			b.qualify(103, imgDelivC3, imgDelivBuildOpts{artifact: map[string]any{"digest": imgDelivAnother}})
		}, "held", []any{}},
		{"the walk past it", func(b *imgDelivBuilds) { b.qualify(102, imgDelivC2) }, "accepted", []any{imgDelivBuilder + "@" + imgDelivC2}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			tc.build(builds)
			builds.serve(imgDelivC3, imgDelivC2, imgDelivC1)
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor:  map[string]map[string]any{imgDelivName: imgDelivMapMerge(imgDelivDelivered(), map[string]any{imgDelivC3 + ".delivery": imgDelivAnother})},
				records: []map[string]any{{"name": imgDelivName, "commit": imgDelivC3, "digest": imgDelivAnother, "layout": t.TempDir()}},
			})
			p.accept(imgDelivAcceptRow(imgDelivName, imgDelivC3+".delivery", imgDelivAnother))
			doc := p.fetched(gh)
			var sets []any
			for _, set := range doc["sets"].([]any) {
				sets = append(sets, set.(map[string]any)["set"])
			}
			words := doc["words"].([]any)
			if len(words) != 1 || words[0].(map[string]any)["kind"] != tc.kind || fmt.Sprint(sets) != fmt.Sprint(tc.sets) {
				t.Fatalf("want one %s word and sets %v, got %v and %v", tc.kind, tc.sets, words, sets)
			}
		})
	}
}

// An accepted stranded set keeps its Harbor-only members out of the mirror for the whole pass.
func TestHeavyAnAcceptedStrandedSetIsNeverCopiedToTheMirror(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.serve(imgDelivC3, imgDelivC2, imgDelivC1, imgDelivC0)
	for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
		p.seed(host, imgDelivC1, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("delivered")}), false)
		p.seed(host, imgDelivC1+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c1"}`)}}, nil), false)
	}
	p.seed(imgDelivHarbor, imgDelivC0, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("stranded")}), false)
	record := p.seed(imgDelivHarbor, imgDelivC0+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c0"}`)}}, nil), false)
	p.accept(imgDelivAcceptRow(imgDelivName, imgDelivC0+".delivery", record))
	res, _ := p.fullPass(gh)
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d: %s", res.ExitCode, res.Stderr)
	}
	if got := imgDelivWords(p.document("fetch"), "accepted"); len(got) != 1 {
		t.Fatalf("expected one accepted fetch word, got %v", p.document("fetch")["words"])
	}
	if _, ok := p.tag("ghcr.io", imgDelivC0); ok {
		t.Fatalf("an accepted stranded member reached the mirror")
	}
	if len(p.writes(0)) != 0 {
		t.Fatalf("expected no writes, got %v", p.writes(0))
	}
}

// An accept row names a tag of an owned name at one digest, once.
func TestHeavyTheTableRefusesAnAcceptRowForAnUnownedNameOrTwice(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("a", 64)
	cases := []struct {
		id   string
		rows []string
		want string
	}{
		{"unowned", []string{imgDelivAcceptRow("unowned", imgDelivC0, digest)}, "accepts a tag of unowned unowned"},
		{"twice", []string{imgDelivAcceptRow(imgDelivName, imgDelivC0, digest), imgDelivAcceptRow(imgDelivName, imgDelivC0, digest)},
			"accepts " + imgDelivName + ":" + imgDelivC0 + " twice"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			p.accept(tc.rows...)
			res := p.survey(nil)
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, tc.want) {
				t.Fatalf("expected %q, got %d: %s", tc.want, res.ExitCode, res.Stderr)
			}
		})
	}
}

func imgDelivEquivalentRow(name, tag, harbor, mirror string) string {
	return fmt.Sprintf("accept-equivalent %s:%s %s %s", name, tag, harbor, mirror)
}

var imgDelivZstd = map[string]any{"io.github.containers.compression.zstd": "true"}

// imgDelivPlatformIndex is an index of children at the platforms given, with the annotations given
// on each child descriptor and on the index itself.
func imgDelivPlatformIndex(t *testing.T, childAnnotations, indexAnnotations map[string]any, platforms []string, children ...imgDelivImage) imgDelivImage {
	t.Helper()
	return imgDelivOCIIndex(t, func(root []byte) []byte {
		doc := imgDelivParseJSONMap(t, root)
		for i, child := range doc["manifests"].([]any) {
			descriptor := child.(map[string]any)
			os, arch, _ := strings.Cut(platforms[i], "/")
			descriptor["platform"] = map[string]any{"os": os, "architecture": arch}
			if childAnnotations != nil {
				descriptor["annotations"] = maps.Clone(childAnnotations)
			}
		}
		if indexAnnotations != nil {
			doc["annotations"] = indexAnnotations
		}
		return imgDelivCompactJSONBytes(t, doc)
	}, children...)
}

// Two indexes a tag serves at different digests are accepted only when the table names both
// digests and a fresh read of each finds the same index, differing only in child zstd annotations.
func TestHeavyAnEquivalentConflictIsAcceptedOnlyWhenItsChildrenAgree(t *testing.T) {
	t.Parallel()
	amd := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("amd64")})
	arm := imgDelivOCIImage(t, imgDelivOCIImageOpts{arch: "arm64", layer: []byte("arm64")})
	harbor := imgDelivPlatformIndex(t, nil, nil, []string{"linux/amd64", "linux/arm64"}, amd, arm)
	same := imgDelivPlatformIndex(t, imgDelivZstd, nil, []string{"linux/amd64", "linux/arm64"}, amd, arm)
	cases := []struct {
		id     string
		mirror imgDelivImage
		// change adjusts the registries and returns the row's Harbor and mirror digests.
		change func(p *imgDelivPublisher, harbor, mirror string) (string, string)
		exit   int
	}{
		{"identical children", same, nil, 0},
		{"a changed child", imgDelivPlatformIndex(t, imgDelivZstd, nil, []string{"linux/amd64", "linux/arm64"}, amd,
			imgDelivOCIImage(t, imgDelivOCIImageOpts{arch: "arm64", layer: []byte("other arm64")})), nil, 1},
		{"an added child", imgDelivPlatformIndex(t, imgDelivZstd, nil, []string{"linux/amd64", "linux/arm64", "linux/amd64"}, amd, arm,
			imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("third")})), nil, 1},
		{"a changed platform", imgDelivPlatformIndex(t, imgDelivZstd, nil, []string{"linux/amd64", "linux/riscv64"}, amd, arm), nil, 1},
		{"another child annotation", imgDelivPlatformIndex(t, map[string]any{"org.opencontainers.image.ref.name": "other"}, nil,
			[]string{"linux/amd64", "linux/arm64"}, amd, arm), nil, 1},
		{"an index annotation", imgDelivPlatformIndex(t, imgDelivZstd, map[string]any{"org.opencontainers.image.source": "https://github.com/keroack/other"},
			[]string{"linux/amd64", "linux/arm64"}, amd, arm), nil, 1},
		{"a third Harbor digest", same, func(_ *imgDelivPublisher, _, mirror string) (string, string) { return imgDelivAnother, mirror }, 1},
		{"a third mirror digest", same, func(_ *imgDelivPublisher, harbor, _ string) (string, string) { return harbor, imgDelivAnother }, 1},
		{"an unreadable index", same, func(p *imgDelivPublisher, harbor, mirror string) (string, string) {
			p.skopeoControl(map[string]any{"inspect_failure": "docker://" + imgDelivMirrorImage + "@" + mirror, "inspect_status": 1})
			return harbor, mirror
		}, 1},
		{"other bytes at the digest", same, func(p *imgDelivPublisher, _, md string) (string, string) {
			// The tag serves the equivalent index; a read by its digest answers Harbor's bytes.
			listed := p.registries + "/ghcr.io/tags/" + strings.ReplaceAll("keroack/"+imgDelivProject+"/"+imgDelivName, "/", "%2F") + "/" + imgDelivC3
			blobs := p.registries + "/ghcr.io/blobs/"
			for path, data := range map[string][]byte{
				listed: []byte(imgDelivAnother), blobs + strings.TrimPrefix(imgDelivAnother, "sha256:"): same.manifest,
				blobs + strings.TrimPrefix(md, "sha256:"): harbor.manifest,
			} {
				if err := os.WriteFile(path, data, 0o644); err != nil {
					t.Fatalf("write %s: %v", path, err)
				}
			}
			return imgDelivDigest(harbor.manifest), md
		}, 1},
		{"a repeated key", imgDelivImage{}, nil, 1},
		{"single image manifests", imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("amd64"),
			manifestExtra: map[string]any{"annotations": map[string]any{"io.github.containers.compression.zstd": "true"}}}), nil, 1},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			harborImage, mirror := harbor, tc.mirror
			switch tc.id {
			case "a repeated key":
				raw := strings.Replace(string(same.manifest), `"manifests":`, `"manifests":[],"manifests":`, 1)
				mirror = imgDelivImage{manifest: []byte(raw), blobs: map[string][]byte{imgDelivDigest([]byte(raw)): []byte(raw)}}
				for k, v := range same.blobs {
					if k != imgDelivDigest(same.manifest) {
						mirror.blobs[k] = v
					}
				}
			case "single image manifests":
				harborImage = amd
			}
			harborDigest := p.seed(imgDelivHarbor, imgDelivC3, harborImage, false)
			mirrorDigest := p.seed("ghcr.io", imgDelivC3, mirror, false)
			rowHarbor, rowMirror := harborDigest, mirrorDigest
			if tc.change != nil {
				rowHarbor, rowMirror = tc.change(p, harborDigest, mirrorDigest)
			}
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{})
			builds.qualify(103, imgDelivC3)
			builds.serve(imgDelivC3)
			p.freshPass()
			p.accept(imgDelivEquivalentRow(imgDelivName, imgDelivC3, rowHarbor, rowMirror))
			surveyed := p.survey(nil)
			if surveyed.ExitCode != 0 {
				t.Fatalf("survey failed (exit %d): %s", surveyed.ExitCode, surveyed.Stderr)
			}
			imgDelivAssertJSONEqual(t, p.fetched(gh)["sets"], []any{})
			p.imported()
			res, _ := p.mirrored()
			if res.ExitCode != tc.exit {
				t.Fatalf("expected exit %d, got %d: %s%s", tc.exit, res.ExitCode, surveyed.Stderr, res.Stdout)
			}
			survey := p.document("survey")
			if tc.exit == 0 {
				want := fmt.Sprintf("%s:%s is %s in Harbor and %s in the mirror, indexes that differ only in child zstd annotations: accepted by the delivery table, nothing written",
					imgDelivHarborImage, imgDelivC3, harborDigest, mirrorDigest)
				if got := imgDelivWords(survey, "accepted"); len(got) != 1 || got[0] != want || !strings.Contains(surveyed.Stderr, want) {
					t.Fatalf("expected accepted word %q, got %v", want, survey["words"])
				}
			} else if len(imgDelivWords(survey, "held")) != 1 || len(imgDelivWords(survey, "accepted")) != 0 {
				t.Fatalf("expected one hold and no acceptance, got %v", survey["words"])
			}
			if len(p.writes(0)) != 0 {
				t.Fatalf("expected no writes, got %v", p.writes(0))
			}
			if got, _ := p.tag(imgDelivHarbor, imgDelivC3); got != harborDigest {
				t.Fatalf("the Harbor tag moved to %s", got)
			}
		})
	}
}

// An accepted conflict is held for the rest of its pass, pulling no record of its set; a record
// Harbor serves for that set and the mirror lacks needs its own row, or the pass holds it; an
// operator restore never accepts a conflict.
func TestHeavyAnAcceptedConflictStaysHeldAndARestoreHoldsIt(t *testing.T) {
	t.Parallel()
	amd := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("amd64")})
	arm := imgDelivOCIImage(t, imgDelivOCIImageOpts{arch: "arm64", layer: []byte("arm64")})
	platforms := []string{"linux/amd64", "linux/arm64"}
	for _, mode := range []string{"pass with its record row", "pass without its record row", "restore"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			builds := imgDelivWorld(t, p, gh, imgDelivWorldOpts{targets: []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}})
			builds.serve(imgDelivC3)
			harbor := p.seed(imgDelivHarbor, imgDelivC3, imgDelivPlatformIndex(t, imgDelivZstd, nil, platforms, amd, arm), false)
			mirror := p.seed("ghcr.io", imgDelivC3, imgDelivPlatformIndex(t, nil, nil, platforms, amd, arm), false)
			p.freshPass()
			p.accept(imgDelivEquivalentRow(imgDelivName, imgDelivC3, harbor, mirror))
			if mode == "restore" {
				p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("worker")}), false, imgDelivWorker)
				if res := p.survey(nil, "--restore", "--restore-commit", imgDelivC3); res.ExitCode != 0 {
					t.Fatalf("survey failed (exit %d): %s", res.ExitCode, res.Stderr)
				}
				survey := p.document("survey")
				if len(imgDelivWords(survey, "held")) != 1 || len(imgDelivWords(survey, "accepted")) != 0 {
					t.Fatalf("a restore must hold the conflict: %v", survey["words"])
				}
				if res := p.importCmd(nil, "--restore"); res.ExitCode == 0 {
					t.Fatalf("the restore skipped the held set and reported success: %s", res.Stdout)
				}
				return
			}
			record := p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c3"}`)}}, nil), false, imgDelivWorker)
			accepted, held, exit := 2, 0, 0
			if mode == "pass with its record row" {
				p.accept(imgDelivAcceptRow(imgDelivWorker, imgDelivC3+".delivery", record))
			} else {
				accepted, held, exit = 1, 1, 1
			}
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			p.fetched(gh)
			p.imported()
			res, _ := p.mirrored()
			survey := p.document("survey")
			if len(imgDelivWords(survey, "accepted")) != accepted || len(imgDelivWords(survey, "held")) != held ||
				len(survey["records"].([]any)) != 0 || res.ExitCode != exit {
				t.Fatalf("want %d accepted, %d held, no record pulled and exit %d; got %v, %v and exit %d",
					accepted, held, exit, survey["words"], survey["records"], res.ExitCode)
			}
		})
	}
}

// An accept-equivalent row names a tag of an owned name, once.
func TestHeavyTheTableRefusesAnEquivalentRowForAnUnownedNameOrTwice(t *testing.T) {
	t.Parallel()
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	cases := []struct {
		id   string
		rows []string
		want string
	}{
		{"unowned", []string{imgDelivEquivalentRow("unowned", imgDelivC0, a, b)}, "accepts a tag of unowned unowned"},
		{"twice", []string{imgDelivEquivalentRow(imgDelivName, imgDelivC0, a, b), imgDelivEquivalentRow(imgDelivName, imgDelivC0, a, b)},
			"accepts " + imgDelivName + ":" + imgDelivC0 + " twice"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			p.accept(tc.rows...)
			res := p.survey(nil)
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, tc.want) {
				t.Fatalf("expected %q, got %d: %s", tc.want, res.ExitCode, res.Stderr)
			}
		})
	}
}
