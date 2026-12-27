package imagetest_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// 80. test_declared_dual_intake_requires_matching_same_attempt_receipt (Heavy, 16i)
func TestHeavyDeclaredDualIntakeRequiresMatchingSameAttemptReceipt(t *testing.T) {
	t.Parallel()
	cases := []string{
		"complete", "scoped", "missing receipt", "early receipt", "duplicate receipt",
		"missing child seal", "wrong child seal", "wrong archive seal", "wrong root seal",
		"duplicate receipt key", "wrong commit", "legacy policy", "legacy receipt",
		"legacy descriptor", "duplicate tar child", "failed tar extraction",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			if tc != "legacy policy" {
				infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("profile %s dual\n", imgDelivName))
			}
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			descImages := builds.descriptor.(map[string]any)["images"].(map[string]any)
			nameDesc := descImages[imgDelivName].(map[string]any)
			if tc != "legacy descriptor" {
				nameDesc["platforms"] = []string{"linux/amd64", "linux/arm64"}
			}
			scope := map[string]any{
				"gitlink": "third_party/acme/sdk",
				"path":    "contracts/product/python",
				"tree":    strings.Repeat("1", 40),
			}
			if tc == "scoped" {
				nameDesc["build_paths"] = append(nameDesc["build_paths"].([]any), map[string]any{
					"gitlink":     scope["gitlink"],
					"directories": []any{map[string]any{"path": scope["path"], "tree": scope["tree"]}},
				})
			}
			img := imgDelivDualIndex(t, "complete")
			archiveOpts := &imgDelivOCIArchiveOpts{rootedImage: &img}
			if tc == "duplicate tar child" {
				arm := imgDelivParseJSONMap(t, img.manifest)["manifests"].([]any)[0].(map[string]any)["digest"].(string)
				archiveOpts.duplicate = "blobs/sha256/" + strings.TrimPrefix(arm, "sha256:")
			}
			if tc == "failed tar extraction" {
				infratest.FailTarAfterExtraction(t, filepath.Join(p.root, "bin"))
			}
			builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: archiveOpts})
			kept := make([]imgDelivArtifactEntry, 0, len(builds.artifacts[103]))
			for _, e := range builds.artifacts[103] {
				if e.meta["name"] != "images-receipt.json" {
					kept = append(kept, e)
				}
			}
			builds.artifacts[103] = kept
			receipt := imgDelivDualReceipt(t, imgDelivC3, imgDelivName, imgDelivName, img, builds.archives[103])
			if tc == "scoped" {
				receipt["images"].(map[string]any)[imgDelivName].(map[string]any)["scoped_inputs"] = []any{
					imgDelivMapMerge(scope, map[string]any{"repository": "acme/sdk", "commit": strings.Repeat("2", 40)}),
				}
			}
			seal := receipt["export"].(map[string]any)["archives"].(map[string]any)[imgDelivName].(map[string]any)
			children := seal["children"].(map[string]any)
			switch tc {
			case "missing child seal":
				delete(children, "linux/arm64")
			case "wrong child seal":
				children["linux/arm64"] = imgDelivAnother
			case "wrong archive seal":
				seal["sha256"] = strings.TrimPrefix(imgDelivAnother, "sha256:")
			case "wrong root seal":
				seal["digest"] = imgDelivAnother
			case "wrong commit":
				receipt["source_commit"] = imgDelivC2
			case "legacy receipt":
				receipt = map[string]any{"schema": 1, "source_commit": imgDelivC3}
			}
			if tc != "missing receipt" && tc != "legacy descriptor" {
				data := imgDelivCompactJSONBytes(t, receipt)
				if tc == "duplicate receipt key" {
					data = append([]byte(`{"source_commit": 1, `), data[1:]...)
				}
				var changes map[string]any
				if tc == "early receipt" {
					changes = map[string]any{"created_at": gh.stamp(360)}
				}
				builds.addArtifact(103, 1031, imgDelivC3, "images-receipt.json", data, changes)
				if tc == "duplicate receipt" {
					builds.addArtifact(103, 1032, imgDelivC3, "images-receipt.json", data, changes)
				}
			}
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			doc := p.fetched(gh)
			if tc == "complete" || tc == "scoped" {
				sets := doc["sets"].([]any)
				if len(sets) != 1 {
					t.Fatalf("expected 1 set, got %v (words=%v)", sets, doc["words"])
				}
				member := sets[0].(map[string]any)["members"].([]any)[0].(map[string]any)
				if member["digest"] != imgDelivDigest(img.manifest) {
					t.Fatalf("digest mismatch")
				}
				if !imgDelivImagesEqual(imgDelivLayoutImage(t, member["layout"].(string)), img) {
					t.Fatalf("layout image mismatch")
				}
				if len(imgDelivWords(doc, "refused")) != 0 {
					t.Fatalf("unexpected refused words: %v", imgDelivWords(doc, "refused"))
				}
				return
			}
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			reason := "same-attempt producer receipt"
			switch tc {
			case "legacy policy", "legacy descriptor":
				reason = "disagrees with the trusted image profile"
			case "duplicate tar child":
				reason = "repeats the tar path"
			case "failed tar extraction":
				reason = "tar extraction failed"
			}
			matched := false
			for _, msg := range imgDelivWords(doc, "refused") {
				if strings.Contains(msg, reason) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected reason %q in refused words %v", reason, imgDelivWords(doc, "refused"))
			}
		})
	}
}

// Single-platform archives must also fail closed on repeated tar paths and tar extraction errors.
func TestHeavySinglePlatformArchiveRefusesDuplicateTarPathAndExtractionFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"duplicate tar path", "repeats the tar path"},
		{"failed tar extraction", "tar extraction failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			layer := []byte("single-platform " + tc.name)
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: layer})
			archiveOpts := &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{layer: layer}}
			if tc.name == "duplicate tar path" {
				archiveOpts.duplicate = "blobs/sha256/" + strings.TrimPrefix(imgDelivDigest(img.manifest), "sha256:")
			}
			if tc.name == "failed tar extraction" {
				infratest.FailTarAfterExtraction(t, filepath.Join(p.root, "bin"))
			}
			builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: archiveOpts})
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			doc := p.fetched(gh)
			imgDelivAssertJSONEqual(t, doc["sets"], []any{})
			refused := imgDelivWords(doc, "refused")
			if len(refused) == 0 || !strings.Contains(refused[0], tc.reason) {
				t.Fatalf("expected refused reason %q, got words=%v", tc.reason, doc["words"])
			}
		})
	}
}

// 81. test_dual_intake_selects_the_first_whole_attempt (Heavy, 10i)
func TestHeavyDualIntakeSelectsTheFirstWholeAttempt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		first    string
		second   string
		selected int
	}{
		{"archive", "complete", 104},
		{"duplicate receipt", "complete", 104},
		{"mixed-size duplicate receipt", "complete", 104},
		{"mixed-size duplicate receipt", "", 0},
		{"oversized receipt", "complete", 104},
		{"bad receipt digest", "complete", 104},
		{"bad archive digest", "complete", 104},
		{"oversized archive", "complete", 104},
		{"complete", "complete", 103},
		{"archive", "receipt", 0},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("%s/%s/%d", tc.first, tc.second, tc.selected)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("profile %s dual\n", imgDelivName))
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			builds.descriptor.(map[string]any)["images"].(map[string]any)[imgDelivName].(map[string]any)["platforms"] = []string{"linux/amd64", "linux/arm64"}
			img := imgDelivDualIndex(t, "complete")
			// Higher run ID listed first; selection uses admitted run order.
			for _, pair := range []struct {
				run   int
				scope string
			}{{104, tc.second}, {103, tc.first}} {
				if pair.scope == "" {
					continue
				}
				var artChanges map[string]any
				switch pair.scope {
				case "bad archive digest":
					artChanges = map[string]any{"digest": nil}
				case "oversized archive":
					artChanges = map[string]any{"size_in_bytes": 1048577}
				}
				builds.qualify(pair.run, imgDelivC3, imgDelivBuildOpts{
					archive:  &imgDelivOCIArchiveOpts{rootedImage: &img},
					artifact: artChanges,
				})
				kept := make([]imgDelivArtifactEntry, 0)
				for _, e := range builds.artifacts[pair.run] {
					if e.meta["name"] == imgDelivName+".oci.tar" && pair.scope != "receipt" {
						kept = append(kept, e)
					}
				}
				builds.artifacts[pair.run] = kept
				if pair.scope != "archive" {
					payload := imgDelivCompactJSONBytes(t, imgDelivDualReceipt(t, imgDelivC3, imgDelivName, imgDelivName, img, builds.archives[pair.run]))
					var meta map[string]any
					if pair.scope == "bad receipt digest" {
						meta = map[string]any{"digest": "no seal"}
					}
					if pair.scope == "oversized receipt" {
						payload = append(payload, bytes.Repeat([]byte(" "), 1048577-len(payload))...)
					}
					builds.addArtifact(pair.run, pair.run*10+1, imgDelivC3, "images-receipt.json", payload, meta)
					if pair.scope == "duplicate receipt" || pair.scope == "mixed-size duplicate receipt" {
						dup := payload
						if strings.HasPrefix(pair.scope, "mixed-size") {
							dup = append(slices.Clone(payload), bytes.Repeat([]byte(" "), 1048577-len(payload))...)
						}
						builds.addArtifact(pair.run, pair.run*10+2, imgDelivC3, "images-receipt.json", dup, meta)
					}
				}
			}
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			doc := p.fetched(gh)
			if tc.selected == 0 {
				imgDelivAssertJSONEqual(t, doc["sets"], []any{})
				found := false
				for _, text := range imgDelivWords(doc, "refused") {
					if strings.Contains(text, "same-attempt producer receipt") {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected same-attempt producer receipt in %v", imgDelivWords(doc, "refused"))
				}
				return
			}
			sets := doc["sets"].([]any)
			if len(sets) != 1 {
				t.Fatalf("expected 1 set, got %v (words=%v)", sets, doc["words"])
			}
			bound := sets[0].(map[string]any)
			if imgDelivAsInt(bound["run"]) != tc.selected {
				t.Fatalf("selected run = %v, want %d", bound["run"], tc.selected)
			}
			recLayout := bound["record"].(map[string]any)["layout"].(string)
			recImg := imgDelivLayoutImage(t, recLayout)
			layer0 := imgDelivParseJSONMap(t, recImg.manifest)["layers"].([]any)[0].(map[string]any)
			statement := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, layer0))
			if imgDelivAsInt(statement["images"].([]any)[0].(map[string]any)["artifact"].(map[string]any)["id"]) != tc.selected*10 {
				t.Fatalf("unexpected artifact id")
			}
			if imgDelivAsInt(statement["receipt"].(map[string]any)["artifact"]) != tc.selected*10+1 {
				t.Fatalf("unexpected receipt artifact id")
			}
		})
	}
}

// 82. test_single_intake_preserves_optional_legacy_receipt (Heavy, 3i)
func TestHeavySingleIntakePreservesOptionalLegacyReceipt(t *testing.T) {
	t.Parallel()
	for _, receipt := range []string{"bounded", "absent", "mixed-size duplicate"} {
		t.Run(receipt, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			builds.qualify(104, imgDelivC3)
			builds.qualify(103, imgDelivC3)
			if receipt == "absent" {
				builds.artifacts[103] = builds.artifacts[103][:1]
			} else if receipt == "mixed-size duplicate" {
				padded := append(slices.Clone(builds.receipts[103]), bytes.Repeat([]byte(" "), 1048577-len(builds.receipts[103]))...)
				builds.addArtifact(103, 1032, imgDelivC3, "images-receipt.json", padded, nil)
			}
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			bound := p.fetched(gh)["sets"].([]any)[0].(map[string]any)
			member := bound["members"].([]any)[0].(map[string]any)
			if imgDelivAsInt(bound["run"]) != 103 || member["digest"] != builds.roots[103] {
				t.Fatalf("unexpected bound/member: %v", bound)
			}
			recLayout := bound["record"].(map[string]any)["layout"].(string)
			recImg := imgDelivLayoutImage(t, recLayout)
			layers := imgDelivParseJSONMap(t, recImg.manifest)["layers"].([]any)
			statement := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, layers[0].(map[string]any)))
			if receipt != "absent" {
				imgDelivAssertJSONEqual(t, statement["receipt"], map[string]any{"artifact": 1031, "digest": imgDelivDigest(builds.receipts[103])})
				if !bytes.Equal(imgDelivBlobOf(t, recLayout, layers[1].(map[string]any)), builds.receipts[103]) {
					t.Fatalf("receipt layer bytes mismatch")
				}
			} else {
				if statement["receipt"] != nil || len(layers) != 1 {
					t.Fatalf("expected nil receipt and 1 layer, got receipt=%v layers=%d", statement["receipt"], len(layers))
				}
			}
		})
	}
}

// 83. test_dual_profile_requires_one_owned_name (Heavy, 2i)
func TestHeavyDualProfileRequiresOneOwnedName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{imgDelivName, "unknown"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			repeat := 1
			reason := fmt.Sprintf("for unowned %s", name)
			if name == imgDelivName {
				repeat = 2
				reason = fmt.Sprintf("for %s twice", name)
			}
			infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+strings.Repeat(fmt.Sprintf("profile %s dual\n", name), repeat))
			res := p.survey(nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := "names a profile " + reason
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected %q in stderr, got:\n%s", want, res.Stderr)
			}
			if len(p.calls()) != 0 {
				t.Fatalf("expected no skopeo calls")
			}
		})
	}
}

// 84. test_receive_binds_the_trusted_dual_profile_and_exact_closure (Heavy, 14i)
func TestHeavyReceiveBindsTheTrustedDualProfileAndExactClosure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fault string
	}{
		{"complete", ""},
		{"legacy policy", "disagrees with the trusted image profile"},
		{"legacy archive", "the manifest is not an OCI image manifest"},
		{"missing child", "is missing"},
		{"missing layer", "is missing"},
		{"config platform", "its platform is linux/amd64"},
		{"root source", "its configuration links it to https://github.com/keroack/core"},
		{"child size", "bytes, not"},
		{"shared layer size", "conflicting descriptors"},
		{"nested index", "two runnable"},
		{"external descriptor", "external URLs"},
		{"duplicate platform", "two runnable"},
		{"unsupported variant", "two runnable"},
		{"partial index", "two runnable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			if tc.name != "legacy policy" {
				infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("profile %s dual\n", imgDelivName))
			}
			img := imgDelivDualIndex(t, tc.name)
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			var arch *imgDelivOCIArchiveOpts
			if tc.name != "legacy archive" {
				arch = &imgDelivOCIArchiveOpts{rootedImage: &img}
			}
			builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: arch})
			imgDelivAttachDualReceipt(t, builds, 103, imgDelivC3, imgDelivName, img, builds.archives[103])
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			doc := p.fetched(gh)
			if tc.fault != "" {
				imgDelivAssertJSONEqual(t, doc["sets"], []any{})
				found := false
				for _, m := range imgDelivWords(doc, "refused") {
					if strings.Contains(m, tc.fault) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected fault %q in %v", tc.fault, imgDelivWords(doc, "refused"))
				}
				return
			}
			sets := doc["sets"].([]any)
			if len(sets) != 1 {
				t.Fatalf("expected 1 set, got %v (words=%v)", sets, doc["words"])
			}
			bound := sets[0].(map[string]any)
			member := bound["members"].([]any)[0].(map[string]any)
			if member["digest"] != imgDelivDigest(img.manifest) {
				t.Fatalf("member digest mismatch")
			}
			if !imgDelivImagesEqual(imgDelivLayoutImage(t, member["layout"].(string)), img) {
				t.Fatalf("layout image mismatch")
			}
			p.imported()
			res, outcome := p.mirrored()
			if res.ExitCode != 0 {
				t.Fatalf("mirror failed: %s", res.Stderr)
			}
			imgDelivAssertJSONEqual(t, outcome["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
			for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
				if got, _ := p.tag(host, imgDelivC3); got != imgDelivDigest(img.manifest) {
					t.Fatalf("%s C3 tag mismatch", host)
				}
				if got, _ := p.tag(host, imgDelivC3+".delivery"); got != bound["record"].(map[string]any)["digest"] {
					t.Fatalf("%s C3.delivery tag mismatch", host)
				}
				for seal, data := range img.blobs {
					got, err := os.ReadFile(filepath.Join(p.registries, host, "blobs", strings.TrimPrefix(seal, "sha256:")))
					if err != nil || !bytes.Equal(got, data) {
						t.Fatalf("%s blob %s mismatch", host, seal)
					}
				}
			}
		})
	}
}

// 85. test_restore_requires_both_dual_leaves_before_the_record (Heavy, 5i)
func TestHeavyRestoreRequiresBothDualLeavesBeforeTheRecord(t *testing.T) {
	t.Parallel()
	for _, broken := range []string{"none", "ghcr.io", imgDelivHarbor, "copy layout", "restore write"} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			img := imgDelivDualIndex(t, "unavailable layer")
			root := p.seed("ghcr.io", imgDelivC3, img, false)
			record := imgDelivRecordImage(t, []imgDelivLayerSpec{{
				imgDelivDelivery,
				imgDelivCompactJSONBytes(t, map[string]any{"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + imgDelivC3, "digest": root}}}),
			}}, nil)
			recordRoot := p.seed("ghcr.io", imgDelivC3+".delivery", record, false)
			if broken == imgDelivHarbor {
				p.seed(imgDelivHarbor, imgDelivC3, img, false)
			}
			switch broken {
			case "ghcr.io", imgDelivHarbor:
				lostDir := filepath.Join(p.registries, broken, "lost")
				if err := os.MkdirAll(lostDir, 0o755); err != nil {
					t.Fatalf("mkdir lost: %v", err)
				}
				infratest.WriteText(t, filepath.Join(lostDir, strings.TrimPrefix(imgDelivDigest([]byte("arm64")), "sha256:")), "")
			case "copy layout":
				p.skopeoControl(map[string]any{"omit_oci_blob": map[string]string{"ghcr.io": imgDelivDigest([]byte("arm64"))}})
			case "restore write":
				p.skopeoControl(map[string]any{"omit_registry_blob": map[string]string{imgDelivHarbor: imgDelivDigest([]byte("arm64"))}})
			}
			if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			start := len(p.calls())
			res := p.importCmd(nil, "--restore")
			if broken != "none" {
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
				}
				if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); ok {
					t.Fatalf("expected no .delivery tag in harbor")
				}
				for _, c := range p.writes(start) {
					if strings.HasSuffix(c[len(c)-1], ".delivery") {
						t.Fatalf("unexpected .delivery write: %v", c)
					}
				}
				if broken == "restore write" {
					for _, text := range imgDelivWords(p.document("import"), "notice") {
						if strings.Contains(text, fmt.Sprintf("%s:%s: restored", imgDelivHarborImage, imgDelivC3)) {
							t.Fatalf("unexpected restored notice: %q", text)
						}
					}
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("restore import failed: %s", res.Stderr)
			}
			if got, _ := p.tag(imgDelivHarbor, imgDelivC3); got != root {
				t.Fatalf("harbor C3 mismatch")
			}
			if got, _ := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); got != recordRoot {
				t.Fatalf("harbor C3.delivery mismatch")
			}
			copied := p.writes(start)
			gotDests := make([]string, len(copied))
			for i, c := range copied {
				gotDests[i] = c[len(c)-1]
			}
			wantDests := []string{
				fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC3),
				fmt.Sprintf("docker://%s:%s.delivery", imgDelivHarborImage, imgDelivC3),
			}
			if !slices.Equal(gotDests, wantDests) {
				t.Fatalf("writes = %v, want %v", gotDests, wantDests)
			}
			var pulls [][]string
			for _, c := range p.calls()[:start] {
				if c[0] == "copy" && c[len(c)-2] == fmt.Sprintf("docker://%s@%s", imgDelivMirrorImage, root) {
					pulls = append(pulls, c)
				}
			}
			if len(pulls) != 1 || !slices.Contains(pulls[0], "--all") || !slices.Contains(pulls[0], "--preserve-digests") {
				t.Fatalf("unexpected pull calls: %v", pulls)
			}
			for seal, data := range img.blobs {
				got, err := os.ReadFile(filepath.Join(p.registries, imgDelivHarbor, "blobs", strings.TrimPrefix(seal, "sha256:")))
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("harbor blob %s mismatch", seal)
				}
			}
		})
	}
}

// 86. test_mirror_refuses_a_dual_image_that_misses_a_layer (Heavy, 2i)
func TestHeavyMirrorRefusesADualImageThatMissesALayer(t *testing.T) {
	t.Parallel()
	for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("profile %s dual\n", imgDelivName))
			img := imgDelivDualIndex(t, "unavailable layer")
			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{rootedImage: &img}})
			imgDelivAttachDualReceipt(t, builds, 103, imgDelivC3, imgDelivName, img, builds.archives[103])
			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			if len(p.fetched(gh)["sets"].([]any)) == 0 {
				t.Fatalf("expected non-empty sets")
			}
			p.imported()
			armDig := imgDelivDigest([]byte("arm64"))
			p.seed("ghcr.io", imgDelivC3, img, false)
			infratest.WriteText(t, filepath.Join(p.registries, host, "lost", strings.TrimPrefix(armDig, "sha256:")), "")
			res, outcome := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			imgDelivAssertJSONEqual(t, outcome["delivered"], []any{})
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no mirror .delivery tag")
			}
			wantSub := fmt.Sprintf("blob %s: blob unknown to registry", armDig)
			found := false
			for _, m := range imgDelivWords(outcome, "") {
				if strings.Contains(m, wantSub) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected %q in %v", wantSub, imgDelivWords(outcome, ""))
			}
		})
	}
}

// 87. test_restore_bounds_dual_metadata_before_the_copy_tool_moves_layers (Heavy, 4i)
func TestHeavyRestoreBoundsDualMetadataBeforeTheCopyToolMovesLayers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fault string
	}{
		{"complete", "bytes, over 1000"},
		{"child size", "bytes, not"},
		{"config platform", "its platform is linux/amd64"},
		{"shared layer size", "conflicting descriptors"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			maxBytes := 1048576
			if tc.name == "complete" {
				maxBytes = 1000
			}
			p.writeTable(imgDelivTableOpts{maxArchiveBytes: maxBytes})
			p.seed("ghcr.io", imgDelivC3, imgDelivDualIndex(t, tc.name), false)
			res := p.survey(nil, "--restore")
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			imgDelivAssertJSONEqual(t, survey["restores"], []any{})
			found := false
			for _, m := range imgDelivWords(survey, "refused") {
				if strings.Contains(m, tc.fault) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected %q in %v", tc.fault, imgDelivWords(survey, "refused"))
			}
			for _, c := range p.calls() {
				if c[0] == "copy" {
					t.Fatalf("unexpected copy call: %v", c)
				}
			}
		})
	}
}

// 88. test_a_pass_cannot_repair_a_lost_record_while_a_dual_leaf_is_missing (Heavy, 1i)
func TestHeavyAPassCannotRepairALostRecordWhileADualLeafIsMissing(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	img := imgDelivDualIndex(t, "unavailable layer")
	root := p.seed(imgDelivHarbor, imgDelivC3, img, false)
	p.seed("ghcr.io", imgDelivC3, img, false)
	record := imgDelivRecordImage(t, []imgDelivLayerSpec{{
		imgDelivDelivery,
		imgDelivCompactJSONBytes(t, map[string]any{"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + imgDelivC3, "digest": root}}}),
	}}, nil)
	p.seed(imgDelivHarbor, imgDelivC3+".delivery", record, true)
	p.seed("ghcr.io", imgDelivC3+".delivery", record, false)
	infratest.WriteText(t, filepath.Join(p.registries, imgDelivHarbor, "lost", strings.TrimPrefix(imgDelivDigest([]byte("arm64")), "sha256:")), "")
	imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "").serve(imgDelivC3)
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, p.fetched(gh)["sets"], []any{})
	start := len(p.calls())
	outcome := p.imported()
	found := false
	for _, m := range imgDelivWords(outcome, "") {
		if strings.Contains(m, "an anonymous reader cannot pull") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected anonymous reader failure in %v", imgDelivWords(outcome, ""))
	}
	for _, c := range p.writes(start) {
		if strings.HasSuffix(c[len(c)-1], ".delivery") {
			t.Fatalf("unexpected .delivery write: %v", c)
		}
	}
}

// 89. test_pending_dual_import_checks_every_member_before_writing_the_sibling_record (Heavy, 1i)
func TestHeavyPendingDualImportChecksEveryMemberBeforeWritingTheSiblingRecord(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
	infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("profile %s dual\n", imgDelivWorker))
	gh := imgDelivNewOfflineGitHub(t)
	builds := imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{"api", imgDelivName}, {"worker", imgDelivWorker}}, "", "")
	builds.qualify(103, imgDelivC3)
	img := imgDelivDualIndex(t, "unavailable layer")
	dualPath := filepath.Join(p.root, "dual.oci.tar")
	imgDelivOCIArchive(t, dualPath, imgDelivOCIArchiveOpts{rootedImage: &img, image: imgDelivOCIImageOpts{layer: []byte("unused")}})
	dualBytes, err := os.ReadFile(dualPath)
	if err != nil {
		t.Fatalf("read dual archive: %v", err)
	}
	kept := make([]imgDelivArtifactEntry, 0, len(builds.artifacts[103]))
	for _, e := range builds.artifacts[103] {
		if e.meta["name"] != "worker.oci.tar" {
			kept = append(kept, e)
		}
	}
	builds.artifacts[103] = kept
	builds.addArtifact(103, 1032, imgDelivC3, "worker.oci.tar", dualBytes, nil)
	imgDelivAttachDualReceipt(t, builds, 103, imgDelivC3, "worker", img, dualBytes)
	builds.serve(imgDelivC3)
	imgDelivOfflineDeliveryRoutes(t, p, gh)
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	first := p.fetched(gh)["sets"].([]any)[0].(map[string]any)
	for _, item := range first["members"].([]any) {
		m := item.(map[string]any)
		p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, m["layout"].(string)), false, m["name"].(string))
	}
	root := p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivLayoutImage(t, first["record"].(map[string]any)["layout"].(string)), false)
	lostDir := filepath.Join(p.registries, imgDelivHarbor, "lost")
	if err := os.MkdirAll(lostDir, 0o755); err != nil {
		t.Fatalf("mkdir lost: %v", err)
	}
	layerMarker := filepath.Join(lostDir, strings.TrimPrefix(imgDelivDigest([]byte("arm64")), "sha256:"))
	infratest.WriteText(t, layerMarker, "")

	p.freshPass()
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("second survey failed: %s", res.Stderr)
	}
	pending := p.fetched(gh)["sets"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(pending["record"].(map[string]any)["layout"].(string), filepath.Join(p.work, "survey", "pull")) {
		t.Fatalf("expected pulled record layout")
	}
	start := len(p.calls())
	refused := p.imported()
	imgDelivAssertJSONEqual(t, refused["imported"], []any{})
	if len(imgDelivWords(refused, "refused")) == 0 {
		t.Fatalf("expected refused words")
	}
	if len(p.writes(start)) != 0 {
		t.Fatalf("expected no writes")
	}
	if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", imgDelivWorker); ok {
		t.Fatalf("expected no worker .delivery tag in harbor")
	}

	if err := os.Remove(layerMarker); err != nil {
		t.Fatalf("remove lost marker: %v", err)
	}
	p.freshPass()
	res, outcome := p.fullPass(gh)
	if res.ExitCode != 0 {
		t.Fatalf("recovery pass failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, outcome["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
	for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
		if got, _ := p.tag(host, imgDelivC3+".delivery", imgDelivWorker); got != root {
			t.Fatalf("%s worker record mismatch: %q != %q", host, got, root)
		}
	}
}

// 90. test_a_record_refused_in_survey_fences_its_siblings_but_other_sets_restore (Heavy, 1i)
func TestHeavyARecordRefusedInSurveyFencesItsSiblingsButOtherSetsRestore(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
	for _, pair := range [][2]string{{imgDelivName, imgDelivC3}, {imgDelivWorker, imgDelivC3}, {imgDelivName, imgDelivC2}} {
		name, commit := pair[0], pair[1]
		root := p.seed("ghcr.io", commit, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name + commit)}), false, name)
		delivery := imgDelivCompactJSONBytes(t, map[string]any{
			"images": []any{map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, name, commit), "digest": root}},
		})
		rec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil)
		p.seed("ghcr.io", commit+".delivery", rec, false, name)
		if name == imgDelivWorker {
			lostDir := filepath.Join(p.registries, "ghcr.io", "lost")
			if err := os.MkdirAll(lostDir, 0o755); err != nil {
				t.Fatalf("mkdir lost: %v", err)
			}
			infratest.WriteText(t, filepath.Join(lostDir, strings.TrimPrefix(imgDelivDigest(delivery), "sha256:")), "")
		}
	}
	if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	found := false
	for _, msg := range imgDelivWords(survey, "refused") {
		if strings.Contains(msg, fmt.Sprintf("%s:%s.delivery", imgDelivWorker, imgDelivC3)) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected worker C3.delivery refusal in %v", imgDelivWords(survey, "refused"))
	}
	res := p.importCmd(nil, "--restore")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
	}
	if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); ok {
		t.Fatalf("expected C3.delivery fenced")
	}
	if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", imgDelivWorker); ok {
		t.Fatalf("expected worker C3.delivery fenced")
	}
	wantC2, _ := p.tag("ghcr.io", imgDelivC2+".delivery")
	if gotC2, _ := p.tag(imgDelivHarbor, imgDelivC2+".delivery"); gotC2 != wantC2 {
		t.Fatalf("C2.delivery = %q, want %q", gotC2, wantC2)
	}
}

func TestHeavyRestoreSeedsOnlySelectedCommit(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	for _, commit := range []string{imgDelivC2, imgDelivC3} {
		root := p.seed("ghcr.io", commit, imgDelivDualIndex(t, "complete"), false)
		delivery := imgDelivCompactJSONBytes(t, map[string]any{
			"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + commit, "digest": root}},
		})
		p.seed("ghcr.io", commit+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil), false)
	}
	for _, invalid := range [][]string{{"--restore-commit", imgDelivC3}, {"--restore", "--restore-commit", "abc"}} {
		if result := p.survey(nil, invalid...); result.ExitCode == 0 || !strings.Contains(result.Stderr, "--restore-commit requires --restore and a full commit SHA") {
			t.Fatalf("expected an invalid restore selector to be refused: %v, %s", invalid, result.Stderr)
		}
	}
	if calls := p.calls(); len(calls) != 0 {
		t.Fatalf("invalid selector contacted a registry: %v", calls)
	}
	if result := p.survey(nil, "--restore", "--restore-commit", imgDelivC3); result.ExitCode != 0 {
		t.Fatalf("selected restore survey failed: %s", result.Stderr)
	}
	if result := p.importCmd(nil, "--restore"); result.ExitCode != 0 {
		t.Fatalf("selected restore import failed: %s", result.Stderr)
	}
	for _, suffix := range []string{"", ".delivery"} {
		selected := imgDelivC3 + suffix
		want, _ := p.tag("ghcr.io", selected)
		if got, present := p.tag(imgDelivHarbor, selected); !present || got != want {
			t.Fatalf("restored %s = %q, want %q", selected, got, want)
		}
		if _, present := p.tag(imgDelivHarbor, imgDelivC2+suffix); present {
			t.Fatalf("unselected tag %s was restored", imgDelivC2+suffix)
		}
	}
	for _, call := range p.calls() {
		if strings.Contains(strings.Join(call, " "), ":"+imgDelivC2) {
			t.Fatalf("unselected tag was read: %v", call)
		}
	}
	if batches := fmt.Sprint(p.curlCalls()); !strings.Contains(batches, "/manifests/"+imgDelivC3) || strings.Contains(batches, "/manifests/"+imgDelivC2) {
		t.Fatalf("want the selected tags alone in the batches: %s", batches)
	}
}

func TestHeavyScopedRestoreRefusesAnUnavailableImage(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	root := p.seed("ghcr.io", imgDelivC2, imgDelivDualIndex(t, "complete"), false)

	result := p.survey(nil, "--restore", "--restore-commit", imgDelivC3)
	if result.ExitCode == 0 || !strings.Contains(result.Stderr, "has no readable Harbor image or restorable mirror image") {
		t.Fatalf("expected the missing scoped image to be refused, got %d: %s", result.ExitCode, result.Stderr)
	}
	delivery := imgDelivCompactJSONBytes(t, map[string]any{
		"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + imgDelivC3, "digest": root}},
	})
	p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil), false)
	if result := p.survey(nil, "--restore", "--restore-commit", imgDelivC3); result.ExitCode == 0 ||
		!strings.Contains(result.Stderr, "has no readable Harbor image or restorable mirror image") {
		t.Fatalf("an orphan delivery record must not qualify the selected image, got %d: %s", result.ExitCode, result.Stderr)
	}
	if result := p.importCmd(nil, "--restore"); result.ExitCode == 0 || !strings.Contains(result.Stderr, "which has not run") {
		t.Fatalf("a refused survey must leave nothing to import, got %d: %s", result.ExitCode, result.Stderr)
	}
	for _, call := range p.calls() {
		if len(call) > 0 && call[0] == "copy" {
			t.Fatalf("orphan delivery record moved data for an unavailable image: %v", call)
		}
	}
	p.seed(imgDelivHarbor, imgDelivC3, imgDelivDualIndex(t, "complete"), false)
	if result := p.survey(nil, "--restore", "--restore-commit", imgDelivC3); result.ExitCode != 0 {
		t.Fatalf("a retry with the exact image already in Harbor failed: %s", result.Stderr)
	}
}

func TestHeavyScopedRestoreRequiresApprovedDigests(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name, worker, fault string
		reuseHarbor         bool
	}{
		{name: "all approved", worker: "complete"},
		{name: "resume from Harbor", worker: "complete", reuseHarbor: true},
		{name: "missing member", fault: "not available at the approved digest"},
		{name: "different digest", worker: "root source", fault: "not available at the approved digest"},
		{name: "failed staging", worker: "child size", fault: "could not stage all approved images"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			const extra = "unapproved"
			p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker, extra}})
			image := imgDelivDualIndex(t, "complete")
			root := p.seed("ghcr.io", imgDelivC3, image, false)
			p.seed("ghcr.io", imgDelivC3, image, false, extra)
			worker := root
			if scenario.worker != "" {
				host := "ghcr.io"
				if scenario.reuseHarbor {
					host = imgDelivHarbor
				}
				actual := p.seed(host, imgDelivC3, imgDelivDualIndex(t, scenario.worker), false, imgDelivWorker)
				if scenario.name == "failed staging" {
					worker = actual
				}
			}
			digests := filepath.Join(p.root, "approved.json")
			infratest.WriteFile(t, digests, imgDelivCompactJSONBytes(t, map[string]string{imgDelivName: root, imgDelivWorker: worker}), 0o644)
			result := p.survey(nil, "--restore", "--restore-commit", imgDelivC3, "--restore-digests", digests)
			if scenario.fault != "" {
				if result.ExitCode == 0 || !strings.Contains(result.Stderr, scenario.fault) ||
					!strings.Contains(result.Stderr, imgDelivWorker) {
					t.Fatalf("wanted %s for %s, got %d: %s", scenario.fault, imgDelivWorker, result.ExitCode, result.Stderr)
				}
				if _, err := os.Stat(filepath.Join(p.work, "survey.json")); !os.IsNotExist(err) {
					t.Fatalf("failed restore left an importable survey: %v", err)
				}
				if scenario.name != "failed staging" {
					for _, call := range p.calls() {
						if len(call) > 0 && call[0] == "copy" {
							t.Fatalf("preflight failure copied a registry object: %v", call)
						}
					}
				}
				return
			}
			if result.ExitCode != 0 {
				t.Fatalf("approved restore survey failed: %s", result.Stderr)
			}
			if result := p.importCmd(nil, "--restore"); result.ExitCode != 0 {
				t.Fatalf("approved restore import failed: %s", result.Stderr)
			}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				if digest, _ := p.tag(imgDelivHarbor, imgDelivC3, name); digest != root {
					t.Errorf("restored %s as %s, want %s", name, digest, root)
				}
			}
			if _, found := p.tag(imgDelivHarbor, imgDelivC3, extra); found {
				t.Error("restore imported an image absent from the approved set")
			}
		})
	}
}

func TestHeavyScopedRestoreRejectsInvalidDigestSetsBeforeRegistryReads(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	digest := "sha256:" + strings.Repeat("a", 64)
	path := filepath.Join(p.root, "approved.json")
	for _, invalid := range []string{
		"{}",
		fmt.Sprintf(`{%q:%q,%q:%q}`, imgDelivName, digest, imgDelivName, digest),
		fmt.Sprintf(`{"unknown":%q}`, digest),
		fmt.Sprintf(`{%q:"latest"}`, imgDelivName),
	} {
		infratest.WriteText(t, path, invalid)
		result := p.survey(nil, "--restore", "--restore-commit", imgDelivC3, "--restore-digests", path)
		if result.ExitCode == 0 || !strings.Contains(result.Stderr, "--restore-digests must be one nonempty JSON object") {
			t.Fatalf("expected an invalid digest set to be rejected: %d, %s", result.ExitCode, result.Stderr)
		}
	}
	if result := p.survey(nil, "--restore", "--restore-digests", path); result.ExitCode == 0 ||
		!strings.Contains(result.Stderr, "--restore-digests requires --restore-commit") {
		t.Fatalf("expected the digest set to require a commit: %d, %s", result.ExitCode, result.Stderr)
	}
	if calls := p.calls(); len(calls) > 0 {
		t.Fatalf("invalid input contacted a registry: %v", calls)
	}
}

func TestHeavyRestorePeerRegistryAdmitsDeclaredPeerRecordsOnlyInRestoreMode(t *testing.T) {
	t.Parallel()
	const peer = "peer.example.test:18443"
	const foreign = "foreign.example.test:18443"
	for _, scenario := range []struct {
		name           string
		declarePeer    bool
		passMode       bool
		recordHosts    []string
		wantRecord     bool
		wantDiagnostic string
	}{
		{
			name:        "declared peer record restores with approved digests",
			declarePeer: true,
			recordHosts: []string{peer, peer},
			wantRecord:  true,
		},
		{
			name:           "undeclared peer record refused",
			declarePeer:    false,
			recordHosts:    []string{peer, peer},
			wantDiagnostic: fmt.Sprintf("its record names %s/%s/%s:%s, which is not a member of", peer, imgDelivProject, imgDelivName, imgDelivC3),
		},
		{
			name:           "foreign peer record refused",
			declarePeer:    true,
			recordHosts:    []string{foreign, foreign},
			wantDiagnostic: fmt.Sprintf("its record names %s/%s/%s:%s, which is not a member of", foreign, imgDelivProject, imgDelivName, imgDelivC3),
		},
		{
			name:           "mixed peer and local record refused",
			declarePeer:    true,
			recordHosts:    []string{peer, imgDelivHarbor},
			wantDiagnostic: fmt.Sprintf("its record names %s/%s/%s:%s, which is not a member of", imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3),
		},
		{
			name:           "pass mode refuses peer record even when declared",
			declarePeer:    true,
			passMode:       true,
			recordHosts:    []string{peer, peer},
			wantDiagnostic: fmt.Sprintf("its record names %s/%s/%s:%s, which is not a member of", peer, imgDelivProject, imgDelivName, imgDelivC3),
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			lines := p.tableLines(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
			if scenario.declarePeer {
				lines = append(lines, "restore-peer-registry "+peer)
			}
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			img := imgDelivDualIndex(t, "complete")
			root := p.seed("ghcr.io", imgDelivC3, img, false, imgDelivName)
			workerRoot := p.seed("ghcr.io", imgDelivC3, img, false, imgDelivWorker)
			p.seed("ghcr.io", imgDelivC2, img, false, imgDelivName)

			delivery := imgDelivCompactJSONBytes(t, map[string]any{
				"images": []any{
					map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", scenario.recordHosts[0], imgDelivProject, imgDelivName, imgDelivC3), "digest": root},
					map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", scenario.recordHosts[1], imgDelivProject, imgDelivWorker, imgDelivC3), "digest": workerRoot},
				},
			})
			record := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil)
			wantRecordDigest := p.seed("ghcr.io", imgDelivC3+".delivery", record, false, imgDelivName)
			p.seed("ghcr.io", imgDelivC3+".delivery", record, false, imgDelivWorker)

			if scenario.passMode {
				p.seed(imgDelivHarbor, imgDelivC3, img, false, imgDelivName)
				p.seed(imgDelivHarbor, imgDelivC3, img, false, imgDelivWorker)
				p.seed(imgDelivHarbor, imgDelivC2, img, false, imgDelivName)
				p.seed(imgDelivHarbor, imgDelivC3+".delivery", record, true, imgDelivName)
				p.seed(imgDelivHarbor, imgDelivC3+".delivery", record, true, imgDelivWorker)
				gh := imgDelivNewOfflineGitHub(t)
				imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}, "", "").serve(imgDelivC3)
				imgDelivOfflineDeliveryRoutes(t, p, gh)
				if res := p.survey(nil); res.ExitCode != 0 {
					t.Fatalf("pass survey failed: %s", res.Stderr)
				}
				p.fetched(gh)
				start := len(p.calls())
				outcome := p.imported()
				if !strings.Contains(strings.Join(imgDelivWords(outcome, "refused"), "\n"), scenario.wantDiagnostic) {
					t.Fatalf("pass import refused = %v, want %q", imgDelivWords(outcome, "refused"), scenario.wantDiagnostic)
				}
				for _, c := range p.writes(start) {
					if strings.HasSuffix(c[len(c)-1], ".delivery") {
						t.Fatalf("pass mode wrote peer delivery record: %v", c)
					}
				}
				return
			}

			digests := filepath.Join(p.root, "approved.json")
			infratest.WriteFile(t, digests, imgDelivCompactJSONBytes(t, map[string]string{
				imgDelivName:   root,
				imgDelivWorker: workerRoot,
			}), 0o644)
			if res := p.survey(nil, "--restore", "--restore-commit", imgDelivC3, "--restore-digests", digests); res.ExitCode != 0 {
				t.Fatalf("scoped restore survey failed: %s", res.Stderr)
			}
			res := p.importCmd(nil, "--restore")
			if scenario.wantRecord {
				if res.ExitCode != 0 {
					t.Fatalf("peer restore import failed: %s", res.Stderr)
				}
				for _, name := range []string{imgDelivName, imgDelivWorker} {
					if got, ok := p.tag(imgDelivHarbor, imgDelivC3, name); !ok || got != root {
						t.Fatalf("restored image %s = %q (%v), want %q", name, got, ok, root)
					}
					if got, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", name); !ok || got != wantRecordDigest {
						t.Fatalf("restored delivery record %s = %q (%v), want %q", name, got, ok, wantRecordDigest)
					}
				}
				if _, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivName); ok {
					t.Fatalf("unselected commit %s was restored", imgDelivC2)
				}
				for _, call := range p.calls() {
					if strings.Contains(strings.Join(call, " "), peer) {
						t.Fatalf("restore contacted peer registry directly instead of mirror: %v", call)
					}
				}
				return
			}
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, scenario.wantDiagnostic) {
				t.Fatalf("expected refusal containing %q, got exit %d:\n%s", scenario.wantDiagnostic, res.ExitCode, res.Stderr)
			}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				if got, ok := p.tag(imgDelivHarbor, imgDelivC3, name); !ok || got != root {
					t.Fatalf("approved image %s = %q (%v), want %q", name, got, ok, root)
				}
				if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", name); ok {
					t.Fatalf("refused peer delivery record was written for %s", name)
				}
			}
		})
	}
}

func TestHeavySourceRegistryVerifiesProducerAndEnforcesLocalStaging(t *testing.T) {
	t.Parallel()
	const producer = "producer.example.test:18443"
	const foreign = "other.example.test:18443"
	const stagePrefix = "core-build-cache/stage"

	for _, scenario := range []struct {
		name        string
		staged      bool
		descRepo    string
		receiptRepo string
		stageHost   string
		wantDeliver bool
		wantRefusal string
	}{
		{
			name:        "dual archive accepts declared source-registry",
			descRepo:    fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			receiptRepo: fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			wantDeliver: true,
		},
		{
			name:        "dual archive refuses foreign descriptor authority",
			descRepo:    fmt.Sprintf("%s/%s/%s", foreign, imgDelivProject, imgDelivName),
			receiptRepo: fmt.Sprintf("%s/%s/%s", foreign, imgDelivProject, imgDelivName),
			wantRefusal: fmt.Sprintf("outside %s/%s/", producer, imgDelivProject),
		},
		{
			name:        "descriptor targeting build-cache project refused",
			descRepo:    fmt.Sprintf("%s/core-build-cache/%s", producer, imgDelivName),
			receiptRepo: fmt.Sprintf("%s/core-build-cache/%s", producer, imgDelivName),
			wantRefusal: fmt.Sprintf("outside %s/%s/", producer, imgDelivProject),
		},
		{
			name:        "descriptor targeting models project refused",
			descRepo:    fmt.Sprintf("%s/models/llm", producer),
			receiptRepo: fmt.Sprintf("%s/models/llm", producer),
			wantRefusal: fmt.Sprintf("outside %s/%s/", producer, imgDelivProject),
		},
		{
			name:        "dual archive refuses receipt with foreign repository authority",
			descRepo:    fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			receiptRepo: fmt.Sprintf("%s/%s/%s", imgDelivHarbor, imgDelivProject, imgDelivName),
			wantRefusal: "its same-attempt producer receipt does not bind the exact dual archive and both children",
		},
		{
			name:        "staged accepts declared source-registry on local destination stage",
			staged:      true,
			descRepo:    fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			receiptRepo: fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			stageHost:   imgDelivHarbor,
			wantDeliver: true,
		},
		{
			name:        "staged refuses peer stage authority",
			staged:      true,
			descRepo:    fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			receiptRepo: fmt.Sprintf("%s/%s/%s", producer, imgDelivProject, imgDelivName),
			stageHost:   producer,
			wantRefusal: "its staged producer receipt is invalid or does not match the declared targets",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			lines := append(p.tableLines(imgDelivTableOpts{}),
				"profile "+imgDelivName+" dual",
				"source-registry "+producer,
			)
			if scenario.staged {
				lines = append(lines, "stage "+stagePrefix)
			}
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			gh := imgDelivNewOfflineGitHub(t)
			builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
			nameDesc := builds.descriptor.(map[string]any)["images"].(map[string]any)[imgDelivName].(map[string]any)
			nameDesc["repository"] = scenario.descRepo
			nameDesc["platforms"] = []string{"linux/amd64", "linux/arm64"}

			img := imgDelivDualIndex(t, "complete")
			wantDigest := imgDelivDigest(img.manifest)

			if scenario.staged {
				entries := []imgDelivStagedEntry{{imgDelivName, imgDelivName, img, "built", true}}
				receipt := imgDelivStagedReceiptDoc(t, imgDelivC3, stagePrefix, entries, "v0.34.2")
				imgEntry := receipt["images"].(map[string]any)[imgDelivName].(map[string]any)
				imgEntry["repository"] = scenario.receiptRepo
				recipeSHA := imgEntry["recipe_sha256"].(string)
				stEntry := receipt["export"].(map[string]any)["staged"].(map[string]any)[imgDelivName].(map[string]any)
				stEntry["ref"] = fmt.Sprintf("%s/%s/%s/%s:build-v2-%s", scenario.stageHost, stagePrefix, strings.ToLower(imgDelivBuilder), imgDelivName, recipeSHA)
				imgDelivSeedStagedBlobs(t, p, img, fmt.Sprintf("%s/%s/%s", stagePrefix, strings.ToLower(imgDelivBuilder), imgDelivName), "build-v2-"+recipeSHA)
				builds.addRun(103, imgDelivC3, imgDelivBuild, 20, nil)
				builds.addArtifact(103, 1031, imgDelivC3, "images-receipt.json", imgDelivCompactJSONBytes(t, receipt), nil)
			} else {
				builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{rootedImage: &img}})
				kept := make([]imgDelivArtifactEntry, 0, len(builds.artifacts[103]))
				for _, e := range builds.artifacts[103] {
					if e.meta["name"] != "images-receipt.json" {
						kept = append(kept, e)
					}
				}
				builds.artifacts[103] = kept
				receipt := imgDelivDualReceipt(t, imgDelivC3, imgDelivName, imgDelivName, img, builds.archives[103])
				receipt["images"].(map[string]any)[imgDelivName].(map[string]any)["repository"] = scenario.receiptRepo
				builds.addArtifact(103, 1031, imgDelivC3, "images-receipt.json", imgDelivCompactJSONBytes(t, receipt), nil)
			}

			builds.serve(imgDelivC3)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			if scenario.wantDeliver {
				res, doc := p.fullPass(gh)
				if res.ExitCode != 0 {
					t.Fatalf("fullPass failed: %s", res.Stderr)
				}
				imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
				for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
					if got, ok := p.tag(host, imgDelivC3, imgDelivName); !ok || got != wantDigest {
						t.Fatalf("%s image = %q (%v), want %q", host, got, ok, wantDigest)
					}
				}
				// Published delivery record must name the destination Harbor, not source-registry.
				rec := p.document("fetch")["sets"].([]any)[0].(map[string]any)["record"].(map[string]any)
				recLayout := rec["layout"].(string)
				recIdx := infratest.ReadJSONMap(t, filepath.Join(recLayout, "index.json"))
				recManifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, recIdx["manifests"].([]any)[0].(map[string]any)))
				deliveryDoc := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, recManifest["layers"].([]any)[0].(map[string]any)))
				wantHarborRef := fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, imgDelivName, imgDelivC3)
				gotHarborRef := deliveryDoc["images"].([]any)[0].(map[string]any)["harbor"]
				if gotHarborRef != wantHarborRef {
					t.Fatalf("delivery record harbor = %v, want %q", gotHarborRef, wantHarborRef)
				}
				for _, call := range p.calls() {
					if strings.Contains(strings.Join(call, " "), producer) {
						t.Fatalf("delivery contacted source-registry directly: %v", call)
					}
				}
				return
			}

			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			fetched := p.fetched(gh)
			imgDelivAssertJSONEqual(t, fetched["sets"], []any{})
			refusals := strings.Join(imgDelivWords(fetched, "refused"), "\n")
			if !strings.Contains(refusals, scenario.wantRefusal) {
				t.Fatalf("fetch refusals = %q, want %q", refusals, scenario.wantRefusal)
			}
			for _, call := range p.calls() {
				if strings.Contains(strings.Join(call, " "), producer) || strings.Contains(strings.Join(call, " "), foreign) {
					t.Fatalf("refused pass contacted non-destination registry: %v", call)
				}
			}
		})
	}
}

// 91. test_matching_record_manifests_need_readable_attachments_for_delivery (Heavy, 6i)
func TestHeavyMatchingRecordManifestsNeedReadableAttachmentsForDelivery(t *testing.T) {
	t.Parallel()
	hostFailures := []struct {
		host    string
		failure string
	}{
		{imgDelivHarbor, "lost"},
		{"ghcr.io", "lost"},
		{"ghcr.io", "copied"},
	}
	attachments := []struct {
		id        string
		mediaType string
	}{
		{"delivery", imgDelivDelivery},
		{"receipt", imgDelivReceipt},
	}
	for _, att := range attachments {
		for _, hf := range hostFailures {
			t.Run(att.id+"/"+hf.host+"/"+hf.failure, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
				bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
				p.imported()
				record := imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string))
				recordRoot := p.seed("ghcr.io", imgDelivC3+".delivery", record, false)
				var layer string
				for _, item := range imgDelivParseJSONMap(t, record.manifest)["layers"].([]any) {
					m := item.(map[string]any)
					if m["mediaType"] == att.mediaType {
						layer = m["digest"].(string)
						break
					}
				}
				lostDir := filepath.Join(p.registries, hf.host, "lost")
				if err := os.MkdirAll(lostDir, 0o755); err != nil {
					t.Fatalf("mkdir lost: %v", err)
				}
				marker := filepath.Join(lostDir, strings.TrimPrefix(layer, "sha256:"))
				if hf.failure == "lost" {
					infratest.WriteText(t, marker, "")
				} else {
					p.skopeoControl(map[string]any{"omit_oci_blob": map[string]string{hf.host: layer}})
				}
				res, outcome := p.mirrored()
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
				}
				imgDelivAssertJSONEqual(t, outcome["delivered"], []any{})
				found := false
				for _, text := range imgDelivWords(outcome, "refused") {
					if strings.Contains(text, recordRoot) && strings.Contains(text, layer) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected refusal naming %s and %s in %v", recordRoot, layer, imgDelivWords(outcome, "refused"))
				}
				if got, _ := p.tag(hf.host, imgDelivC3+".delivery"); got != recordRoot {
					t.Fatalf("tag mismatch")
				}

				_ = os.Remove(marker)
				p.skopeoControl(map[string]any{"omit_oci_blob": map[string]string{}})
				p.freshPass()
				res, outcome = p.fullPass(gh)
				if res.ExitCode != 0 {
					t.Fatalf("recovery failed: %s", res.Stderr)
				}
				imgDelivAssertJSONEqual(t, outcome["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
				if got, _ := p.tag("ghcr.io", imgDelivC3+".delivery", imgDelivWorker); got != recordRoot {
					t.Fatalf("worker mirror record mismatch")
				}
			})
		}
	}
}

// Go, and so crane, reads a field in any letter case.
func TestHeavyRestoreRefusesAMemberThatNamesOtherImages(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"manifests", "Manifests"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			other := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("complete")})
			p.seed(imgDelivHarbor, "other", other, false)
			entry := imgDelivDescriptor(imgDelivManifest, other.manifest)
			entry["platform"] = map[string]any{"os": "linux", "architecture": "amd64"}
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("lost"), manifestExtra: map[string]any{field: []any{entry}}})
			root := p.seed(imgDelivHarbor, imgDelivC3, img, false)
			p.seed("ghcr.io", imgDelivC3, img, false)
			infratest.WriteText(t, filepath.Join(p.registries, imgDelivHarbor, "lost", strings.TrimPrefix(imgDelivDigest([]byte("lost")), "sha256:")), "")
			delivery := imgDelivCompactJSONBytes(t, map[string]any{"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + imgDelivC3, "digest": root}}})
			p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil), false)
			p.skopeoControl(map[string]any{"called_index": imgDelivHarbor})
			if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			res := p.importCmd(nil, "--restore")
			if _, restored := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); res.ExitCode != 1 || restored {
				t.Fatalf("exit %d, record restored %t, %v", res.ExitCode, restored, p.document("import")["words"])
			}
		})
	}
}

// 92. test_restore_refuses_completion_after_a_copy_omits_the_record_attachment (Heavy, 1i)
func TestHeavyRestoreRefusesCompletionAfterACopyOmitsTheRecordAttachment(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	root := p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("restored member")}), false)
	delivery := imgDelivCompactJSONBytes(t, map[string]any{"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + imgDelivC3, "digest": root}}})
	recordRoot := p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil), false)
	p.skopeoControl(map[string]any{"omit_registry_blob": map[string]string{imgDelivHarbor: imgDelivDigest(delivery)}})
	if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	res := p.importCmd(nil, "--restore")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
	}
	if got, _ := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); got != recordRoot {
		t.Fatalf("harbor C3.delivery tag = %q, want %q", got, recordRoot)
	}
	outcome := p.document("import")
	found := false
	for _, text := range imgDelivWords(outcome, "refused") {
		if strings.Contains(text, imgDelivDigest(delivery)) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected delivery digest in refused words %v", imgDelivWords(outcome, "refused"))
	}
	for _, text := range imgDelivWords(outcome, "notice") {
		if strings.Contains(text, ".delivery: restored") {
			t.Fatalf("unexpected restored notice: %q", text)
		}
	}
}

// 93. test_a_legacy_manifest_with_an_empty_manifests_field_keeps_its_declared_type (Heavy, 2i)
func TestHeavyALegacyManifestWithAnEmptyManifestsFieldKeepsItsDeclaredType(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"publish", "restore"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			extra := map[string]any{"manifests": []any{}}
			if operation == "publish" {
				gh := imgDelivNewGitHub(t)
				builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
				builds.qualify(103, imgDelivC3, imgDelivBuildOpts{archive: &imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{manifestExtra: extra}}})
				builds.serve(imgDelivC3)
				res, outcome := p.fullPass(gh)
				if res.ExitCode != 0 {
					t.Fatalf("publish failed: %s", res.Stderr)
				}
				imgDelivAssertJSONEqual(t, outcome["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
			} else {
				root := p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("legacy"), manifestExtra: extra}), false)
				delivery := imgDelivCompactJSONBytes(t, map[string]any{"images": []any{map[string]any{"harbor": imgDelivHarborImage + ":" + imgDelivC3, "digest": root}}})
				rec := p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, delivery}}, nil), false)
				if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				if res := p.importCmd(nil, "--restore"); res.ExitCode != 0 {
					t.Fatalf("restore import failed: %s", res.Stderr)
				}
				if got, _ := p.tag(imgDelivHarbor, imgDelivC3); got != root {
					t.Fatalf("harbor C3 mismatch")
				}
				if got, _ := p.tag(imgDelivHarbor, imgDelivC3+".delivery"); got != rec {
					t.Fatalf("harbor C3.delivery mismatch")
				}
			}
		})
	}
}

// 94. test_bounded_restore_counts_a_shared_dual_blob_once_at_the_exact_limit (Heavy, 1i)
func TestHeavyBoundedRestoreCountsASharedDualBlobOnceAtTheExactLimit(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	img := imgDelivDualIndex(t, "complete")
	size := 0
	for _, b := range img.blobs {
		size += len(b)
	}
	p.writeTable(imgDelivTableOpts{maxArchiveBytes: size})
	root := p.seed("ghcr.io", imgDelivC3, img, false)
	if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	restores := p.document("survey")["restores"].([]any)
	if len(restores) != 1 || restores[0].(map[string]any)["digest"] != root {
		t.Fatalf("unexpected restores: %v", restores)
	}
	if res := p.importCmd(nil, "--restore"); res.ExitCode != 0 {
		t.Fatalf("restore import failed: %s", res.Stderr)
	}
	if got, _ := p.tag(imgDelivHarbor, imgDelivC3); got != root {
		t.Fatalf("harbor C3 tag mismatch")
	}
}

// 95. test_mirror_checks_generic_documents_the_survey_only_listed (Heavy, 13i)
func TestHeavyMirrorChecksGenericDocumentsTheSurveyOnlyListed(t *testing.T) {
	t.Parallel()
	type mirrorDocCase struct {
		name  string
		image imgDelivImage
		fault string
	}
	var cases []mirrorDocCase
	for _, gc := range imgDelivGenericConfigs(t) {
		cases = append(cases, mirrorDocCase{gc.name, gc.image, gc.fault})
	}
	cases = append(cases,
		mirrorDocCase{
			"a repeated manifest key",
			imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), manifestTransform: func(d []byte) []byte { return append([]byte(`{"layers":[],`), d[1:]...) }}),
			"its manifest is not one JSON object",
		},
		mirrorDocCase{
			"a non-object manifest",
			imgDelivImage{manifest: []byte("[]"), blobs: map[string][]byte{imgDelivDigest([]byte("[]")): []byte("[]")}},
			"its manifest is not one JSON object",
		},
		mirrorDocCase{
			"another manifest case",
			imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), manifestExtra: map[string]any{"Layers": []any{}}}),
			`its manifest has the key "Layers", an OCI field in another case`,
		},
		mirrorDocCase{
			"a repeated index",
			imgDelivOCIIndex(t, func(d []byte) []byte { return append([]byte(`{"manifests":[],`), d[1:]...) }, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic")})),
			"its manifest is not one JSON object",
		},
		mirrorDocCase{
			"a case-conflicting index",
			imgDelivOCIIndex(t, func(d []byte) []byte { return append([]byte(`{"Manifests":[],`), d[1:]...) }, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic")})),
			`its manifest has the key "Manifests", an OCI field in another case`,
		},
		mirrorDocCase{
			"a repeated child manifest",
			imgDelivOCIIndex(t, nil, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), manifestTransform: func(d []byte) []byte { return append([]byte(`{"layers":[],`), d[1:]...) }})),
			"its manifest is not one JSON object",
		},
		mirrorDocCase{
			"a repeated child config",
			imgDelivOCIIndex(t, nil, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), configTransform: imgDelivRepeatedConfiguration})),
			"its config is not one JSON object",
		},
		mirrorDocCase{
			"an empty record config",
			imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, nil),
			"",
		},
		mirrorDocCase{
			"an index of two platforms",
			imgDelivOCIIndex(t, nil,
				imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("amd64")}),
				imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("arm64"), os: "linux", arch: "arm64"}),
			),
			"",
		},
		mirrorDocCase{
			"an index with non-array manifests object",
			imgDelivImage{
				manifest: []byte(`{"schemaVersion":2,"manifests":{"bad":1}}`),
				blobs:    map[string][]byte{imgDelivDigest([]byte(`{"schemaVersion":2,"manifests":{"bad":1}}`)): []byte(`{"schemaVersion":2,"manifests":{"bad":1}}`)},
			},
			"its manifest list is invalid",
		},
		mirrorDocCase{
			"an index with non-object manifests entry",
			func() imgDelivImage {
				child := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("child")})
				childDig := imgDelivDigest(child.manifest)
				raw := []byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":["bad",{"digest":%q}]}`, childDig))
				blobs := map[string][]byte{imgDelivDigest(raw): raw}
				for k, v := range child.blobs {
					blobs[k] = v
				}
				return imgDelivImage{manifest: raw, blobs: blobs}
			}(),
			"its manifest list is invalid",
		},
		mirrorDocCase{
			"an index exceeding the nesting depth bound",
			func() imgDelivImage {
				cur := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("deep leaf")})
				for range 5 {
					cur = imgDelivOCIIndex(t, nil, cur)
				}
				return cur
			}(),
			"its manifest index nesting exceeds the depth bound",
		},
		mirrorDocCase{
			"a manifest with non-object config",
			imgDelivImage{
				manifest: []byte(`{"schemaVersion":2,"config":"bad"}`),
				blobs:    map[string][]byte{imgDelivDigest([]byte(`{"schemaVersion":2,"config":"bad"}`)): []byte(`{"schemaVersion":2,"config":"bad"}`)},
			},
			"its config descriptor is invalid",
		},
		mirrorDocCase{
			"a diamond index sharing one valid child manifest",
			func() imgDelivImage {
				child := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("shared child")})
				return imgDelivOCIIndex(t, nil, child, child)
			}(),
			"",
		},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			root := p.seed(imgDelivHarbor, "latest", tc.image, false)
			imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "").serve(imgDelivC3)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			imgDelivAssertJSONEqual(t, p.document("survey")["repositories"].(map[string]any)[imgDelivName].(map[string]any)["harbor"], map[string]any{"latest": root})
			for _, c := range p.calls() {
				if c[0] == "copy" || slices.Contains(c, "--config") {
					t.Fatalf("survey should only list latest, got %v", c)
				}
			}
			p.fetched(gh)
			p.imported()
			start := len(p.calls())
			res, doc := p.mirrored()
			if tc.fault != "" {
				if _, ok := p.tag("ghcr.io", "latest"); ok {
					t.Fatalf("expected no mirror latest tag")
				}
				if len(p.writes(start)) != 0 {
					t.Fatalf("expected no writes")
				}
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				want := []string{fmt.Sprintf("%s:latest: %s, outside the bounds a restore may copy: refused", imgDelivHarborImage, tc.fault)}
				if !slices.Equal(imgDelivWords(doc, "refused"), want) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
				}
			} else {
				if res.ExitCode != 0 {
					t.Fatalf("mirror failed: %s", res.Stderr)
				}
				if got, _ := p.tag("ghcr.io", "latest"); got != root {
					t.Fatalf("mirror latest = %q, want %q", got, root)
				}
				storedRoot, err := os.ReadFile(filepath.Join(p.registries, "ghcr.io", "blobs", strings.TrimPrefix(root, "sha256:")))
				if err != nil || !bytes.Equal(storedRoot, tc.image.manifest) {
					t.Fatalf("stored root bytes mismatch")
				}
				for d, data := range tc.image.blobs {
					got, err := os.ReadFile(filepath.Join(p.registries, "ghcr.io", "blobs", strings.TrimPrefix(d, "sha256:")))
					if err != nil || !bytes.Equal(got, data) {
						t.Fatalf("mirror blob %s mismatch", d)
					}
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{})
				if tc.name == "a diamond index sharing one valid child manifest" {
					childDig := imgDelivParseJSONMap(t, tc.image.manifest)["manifests"].([]any)[0].(map[string]any)["digest"].(string)
					childRef := fmt.Sprintf("docker://%s@%s", imgDelivHarborImage, childDig)
					inspects := 0
					for _, c := range p.calls()[start:] {
						if len(c) > 0 && c[0] == "inspect" && !slices.Contains(c, "--config") && c[len(c)-1] == childRef {
							inspects++
						}
					}
					if inspects != 1 {
						t.Fatalf("expected shared diamond child %s inspected once, got %d", childDig, inspects)
					}
				}
			}
		})
	}
}

// forwarded_documents must verify SHA-256 on both inspected manifests and configs, failing closed
// on tampered bytes (including forged cyclic child manifests) without copying to the mirror.
func TestHeavyMirrorForwardedDocumentsVerifiesManifestAndConfigDigests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		tamperCfg bool
		selfCycle bool
		wantFault string
	}{
		{"tampered child manifest bytes", false, false, "the manifest does not hash to"},
		{"tampered config bytes", true, false, "the config does not hash to"},
		{"forged cyclic index manifest", false, true, "the manifest does not hash to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			child := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("digest check " + tc.name)})
			var seeded imgDelivImage
			if tc.tamperCfg {
				seeded = child
			} else {
				seeded = imgDelivOCIIndex(t, nil, child)
			}
			root := p.seed(imgDelivHarbor, "latest", seeded, false)
			imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "").serve(imgDelivC3)
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			p.fetched(gh)
			p.imported()

			// Corrupt the Harbor blob in place after survey so skopeo inspect returns mismatched bytes.
			if tc.tamperCfg {
				cfgDig := imgDelivParseJSONMap(t, child.manifest)["config"].(map[string]any)["digest"].(string)
				blobPath := filepath.Join(p.registries, imgDelivHarbor, "blobs", strings.TrimPrefix(cfgDig, "sha256:"))
				infratest.WriteFile(t, blobPath, []byte(`{"os":"linux","architecture":"amd64","tampered":true}`), 0o644)
			} else {
				childDig := imgDelivDigest(child.manifest)
				blobPath := filepath.Join(p.registries, imgDelivHarbor, "blobs", strings.TrimPrefix(childDig, "sha256:"))
				if tc.selfCycle {
					infratest.WriteFile(t, blobPath, []byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"digest":%q}]}`, root)), 0o644)
				} else {
					infratest.WriteFile(t, blobPath, []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`), 0o644)
				}
			}

			start := len(p.calls())
			res, doc := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1 for %s, got %d:\nstdout=%s\nstderr=%s", tc.name, res.ExitCode, res.Stdout, res.Stderr)
			}
			if _, ok := p.tag("ghcr.io", "latest"); ok {
				t.Fatalf("tampered image reached mirror")
			}
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected zero mirror writes, got %v", p.writes(start))
			}
			refused := imgDelivWords(doc, "refused")
			if len(refused) != 1 || !strings.Contains(refused[0], tc.wantFault) {
				t.Fatalf("refused = %v, want substring %q", refused, tc.wantFault)
			}
		})
	}
}

// 96. test_mirror_requires_every_members_blobs_before_any_record (Heavy, 2i)
func TestHeavyMirrorRequiresEveryMembersBlobsBeforeAnyRecord(t *testing.T) {
	t.Parallel()
	for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			p.imported()
			for _, item := range bound["members"].([]any) {
				m := item.(map[string]any)
				p.seed("ghcr.io", imgDelivC3, imgDelivLayoutImage(t, m["layout"].(string)), false, m["name"].(string))
			}
			member := bound["members"].([]any)[1].(map[string]any)
			img := imgDelivLayoutImage(t, member["layout"].(string))
			layer := imgDelivParseJSONMap(t, img.manifest)["layers"].([]any)[0].(map[string]any)["digest"].(string)
			lostDir := filepath.Join(p.registries, host, "lost")
			if err := os.MkdirAll(lostDir, 0o755); err != nil {
				t.Fatalf("mkdir lost: %v", err)
			}
			infratest.WriteText(t, filepath.Join(lostDir, strings.TrimPrefix(layer, "sha256:")), "")
			res, doc := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			side, who := "the mirror", "the publisher"
			if host == imgDelivHarbor {
				side, who = "Harbor", "a reader"
			}
			want := []string{fmt.Sprintf("%s@%s %s/%s/%s@%s: %s cannot pull it from %s (Error copying blob %s: blob unknown to registry): the set is not delivered",
				imgDelivBuilder, imgDelivC3, imgDelivHarbor, imgDelivProject, imgDelivWorker, member["digest"], who, side, layer)}
			if !slices.Equal(imgDelivWords(doc, "refused"), want) {
				t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery"); ok {
				t.Fatalf("expected no mirror C3.delivery")
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery", imgDelivWorker); ok {
				t.Fatalf("expected no mirror worker C3.delivery")
			}
			_ = filepath.WalkDir(filepath.Join(p.work, "mirror", "check"), func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && d.Name() == "index.json" {
					t.Errorf("leftover check index.json at %s", path)
				}
				return nil
			})
		})
	}
}

// 97. test_mirror_checks_the_record_at_every_member_repository (Heavy, 2i)
func TestHeavyMirrorChecksTheRecordAtEveryMemberRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id     string
		record bool
	}{{"member", false}, {"later record", true}} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			p.imported()
			members := bound["members"].([]any)
			member := members[0].(map[string]any)
			tag := imgDelivC3
			expected := member["digest"].(string)
			if tc.record {
				member = members[1].(map[string]any)
				tag = imgDelivC3 + ".delivery"
				expected = bound["record"].(map[string]any)["digest"].(string)
			}
			changed := p.seed(imgDelivHarbor, tag, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("changed")}), false, member["name"].(string))
			start := len(p.calls())
			res, doc := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			want := []string{fmt.Sprintf("%s/%s/%s:%s is %s in Harbor where this pass binds %s: held, nothing written",
				imgDelivHarbor, imgDelivProject, member["name"], tag, changed, expected)}
			if !slices.Equal(imgDelivWords(doc, "held"), want) {
				t.Fatalf("held = %v, want %v", imgDelivWords(doc, "held"), want)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
			if !tc.record && len(p.writes(start)) != 0 {
				t.Fatalf("expected no writes")
			}
			if _, ok := p.tag("ghcr.io", imgDelivC3+".delivery", imgDelivWorker); ok {
				t.Fatalf("expected no worker mirror .delivery tag")
			}
		})
	}
}

// 98. test_mirror_keeps_destinations_inside_the_table (Heavy, 3i)
func TestHeavyMirrorKeepsDestinationsInsideTheTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"unknown name", "other builder", "commit"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{two: true})
			p.imported()
			doc := p.document("fetch")
			bound := doc["sets"].([]any)[0].(map[string]any)
			if tc == "commit" {
				short := imgDelivC3[:len(imgDelivC3)-1]
				bound["commit"] = short
				for _, item := range bound["members"].([]any) {
					m := item.(map[string]any)
					p.seed(imgDelivHarbor, short, imgDelivLayoutImage(t, m["layout"].(string)), false, m["name"].(string))
					p.seed(imgDelivHarbor, short+".delivery", imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string)), false, m["name"].(string))
				}
				infratest.WriteFile(t, filepath.Join(p.work, "import.json"), imgDelivCompactJSONBytes(t, map[string]any{
					"schema": 1, "mode": "pass", "imported": []string{imgDelivBuilder + "@" + short}, "words": []any{},
				}), 0o644)
			} else {
				member := bound["members"].([]any)[0].(map[string]any)
				p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, member["layout"].(string)), false, "alien")
				p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string)), false, "alien")
				member["name"] = "alien"
				if tc == "other builder" {
					infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("builder keroack/other %s none workflow_dispatch alien\n", imgDelivBuild))
				}
			}
			infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, doc), 0o644)
			start := len(p.calls())
			res, outcome := p.mirrored()
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d", res.ExitCode)
			}
			imgDelivAssertJSONEqual(t, outcome["delivered"], []any{})
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected no writes")
			}
			if tc == "commit" {
				want := []string{"mirror refused fetch.json: its binding in fetch.json is not a whole set (commit is not forty lowercase hex): the set is not mirrored"}
				if !slices.Equal(imgDelivWords(outcome, "refused"), want) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(outcome, "refused"), want)
				}
				if len(p.calls()[start:]) != 0 {
					t.Fatalf("expected no skopeo calls")
				}
			}
		})
	}
}

// 99. test_mirror_needs_every_predecessor (Heavy, 5i)
func TestHeavyMirrorNeedsEveryPredecessor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		files   map[string]map[string]any
		missing string
	}{
		{"none", map[string]map[string]any{}, "survey"},
		{"restore_survey", map[string]map[string]any{"survey": {"mode": "restore"}}, "survey"},
		{"no_fetch", map[string]map[string]any{"survey": {"mode": "pass"}}, "fetch"},
		{"no_import", map[string]map[string]any{"survey": {"mode": "pass"}, "fetch": {}}, "import"},
		{"restore_import", map[string]map[string]any{"survey": {"mode": "pass"}, "fetch": {}, "import": {"mode": "restore"}}, "import"},
	}
	arrays := map[string]map[string]any{
		"survey": {"words": []any{}},
		"fetch":  {"words": []any{}, "sets": []any{}},
		"import": {"words": []any{}, "imported": []any{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			for step, doc := range tc.files {
				infratest.WriteFile(t, filepath.Join(p.work, step+".json"), imgDelivCompactJSONBytes(t, imgDelivMapMerge(arrays[step], doc)), 0o644)
			}
			res := p.mirror(nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := fmt.Sprintf("mirror needs %s.json from %s, which has not run in %s: nothing read", tc.missing, tc.missing, p.work)
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected %q in stderr, got:\n%s", want, res.Stderr)
			}
			if len(p.calls()) != 0 {
				t.Fatalf("expected no skopeo calls")
			}
		})
	}
}

// 100. test_help_names_only_steps_the_publisher_runs (Heavy, 1i)
func TestHeavyHelpNamesOnlyStepsThePublisherRuns(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	help := p.run(nil, "--help")
	re := regexp.MustCompile(`deliver\.sh (\w+)`)
	matches := re.FindAllStringSubmatch(help.Stdout, -1)
	names := make([]string, len(matches))
	for i, m := range matches {
		names[i] = m[1]
	}
	if !slices.Equal(names, []string{"survey", "fetch", "import", "mirror"}) {
		t.Fatalf("help steps = %v", names)
	}
	for _, want := range []string{
		"--restore-commit SHA",
		"--restore-digests FILE",
		"source-registry AUTHORITY",
		"restore-peer-registry AUTHORITY",
	} {
		if !strings.Contains(help.Stdout, want) {
			t.Fatalf("help missing %q:\n%s", want, help.Stdout)
		}
	}
	for _, step := range names {
		p.freshPass()
		own := "--mirror-authfile"
		val := p.authfiles[imgDelivHarbor]
		if step == "fetch" {
			own = "--github-token-file"
			val = p.token
		} else if step == "import" {
			own = "--harbor-authfile"
		}
		res := p.run(nil, step, own, val, "--table", p.table, "--work", p.work)
		if strings.Contains(res.Stderr, fmt.Sprintf("Unknown argument: %s", step)) {
			t.Fatalf("step %s reported unknown: %s", step, res.Stderr)
		}
		if step != "survey" && !strings.Contains(res.Stderr, fmt.Sprintf("%s needs survey.json from survey", step)) {
			t.Fatalf("step %s unexpected stderr: %s", step, res.Stderr)
		}
	}
}

// 101. test_mirror_runs_with_only_the_named_environment (Heavy, 1i)
func TestHeavyMirrorRunsWithOnlyTheNamedEnvironment(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
	p.imported()
	res := p.mirror(map[string]string{
		"TOKEN":            "fixture",
		"WORDS":            "fixture",
		"_DELIVER_CLEAN":   "1",
		"BASH_FUNC_exec%%": "() { :; }",
	})
	if res.ExitCode != 0 {
		t.Fatalf("mirror failed: %s", res.Stderr)
	}
	imgDelivAssertJSONEqual(t, p.document("mirror")["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
	for _, line := range imgDelivSplitLines(infratest.ReadText(t, filepath.Join(p.root, "bin", "skopeo.environment"))) {
		for _, item := range imgDelivParseJSON(t, []byte(line)).([]any) {
			s := item.(string)
			if s == "TOKEN" || s == "WORDS" || s == "_DELIVER_CLEAN" || s == "BASH_FUNC_exec%%" {
				t.Fatalf("leaked env var %s to skopeo", s)
			}
		}
	}
}
