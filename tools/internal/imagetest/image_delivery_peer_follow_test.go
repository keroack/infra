package imagetest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

const (
	imgDelivPeerHost    = "peer.example.test:18482"
	imgDelivPeerStage   = "core-build-cache/stage"
	imgDelivPeerCluster = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type imgDelivPeerRecordOpts struct {
	commit      string
	harborHost  string
	stageHost   string
	stagePrefix string
	buildRun    int
	buildEvent  string
	checksRun   int
	checksEvent string
	entries     []imgDelivStagedEntry
	archives    map[string]map[string]any // target -> artifact metadata (for archive transport)
	receiptID   int
	receiptData []byte
	omitReceipt bool
}

func imgDelivPeerStagedReceipt(t testing.TB, peerHost, commit, stagePrefix string, entries []imgDelivStagedEntry) map[string]any {
	t.Helper()
	receipt := imgDelivStagedReceiptDoc(t, commit, stagePrefix, entries, "v0.34.2")
	imgs := receipt["images"].(map[string]any)
	staged := receipt["export"].(map[string]any)["staged"].(map[string]any)
	for _, e := range entries {
		imgEntry := imgs[e.target].(map[string]any)
		imgEntry["repository"] = fmt.Sprintf("%s/%s/%s", peerHost, imgDelivProject, e.name)
		recipeSHA := imgEntry["recipe_sha256"].(string)
		stEntry := staged[e.target].(map[string]any)
		stEntry["ref"] = fmt.Sprintf("%s/%s/%s/%s:build-v2-%s", peerHost, stagePrefix, strings.ToLower(imgDelivBuilder), e.target, recipeSHA)
	}
	return receipt
}

func imgDelivPeerDeliveryRecord(t testing.TB, opts imgDelivPeerRecordOpts) (imgDelivImage, map[string]any) {
	t.Helper()
	harborHost := opts.harborHost
	if harborHost == "" {
		harborHost = imgDelivPeerHost
	}
	stageHost := opts.stageHost
	if stageHost == "" {
		stageHost = harborHost
	}
	stagePrefix := opts.stagePrefix
	if stagePrefix == "" {
		stagePrefix = imgDelivPeerStage
	}
	buildEvent := opts.buildEvent
	if buildEvent == "" {
		buildEvent = "push"
	}
	sortedEntries := slices.Clone(opts.entries)
	slices.SortFunc(sortedEntries, func(a, b imgDelivStagedEntry) int {
		return strings.Compare(a.target, b.target)
	})
	images := make([]any, 0, len(sortedEntries))
	for _, e := range sortedEntries {
		dig := imgDelivDigest(e.image.manifest)
		item := map[string]any{
			"target": e.target,
			"run":    opts.buildRun,
			"digest": dig,
			"harbor": fmt.Sprintf("%s/%s/%s:%s", harborHost, imgDelivProject, e.name, opts.commit),
			"mirror": fmt.Sprintf("%s/%s/%s:%s", imgDelivMirror, imgDelivProject, e.name, opts.commit),
		}
		if opts.archives != nil {
			item["artifact"] = opts.archives[e.target]
		} else {
			item["staged"] = fmt.Sprintf("%s/%s/%s/%s@%s", stageHost, stagePrefix, strings.ToLower(imgDelivBuilder), e.target, dig)
		}
		images = append(images, item)
	}
	var checks any
	if opts.checksRun != 0 {
		checksEvent := opts.checksEvent
		if checksEvent == "" {
			checksEvent = "push"
		}
		checks = map[string]any{
			"workflow": imgDelivChecks,
			"run":      opts.checksRun,
			"event":    checksEvent,
		}
	}
	var receiptField any
	layers := []imgDelivLayerSpec{}
	if len(opts.receiptData) > 0 && !opts.omitReceipt {
		receiptField = map[string]any{
			"artifact": opts.receiptID,
			"digest":   imgDelivDigest(opts.receiptData),
		}
	}
	doc := map[string]any{
		"schema":  1,
		"builder": imgDelivBuilder,
		"commit":  opts.commit,
		"qualification": map[string]any{
			"statement": imgDelivStatement,
			"build": map[string]any{
				"workflow": imgDelivBuild,
				"run":      opts.buildRun,
				"event":    buildEvent,
			},
			"checks": checks,
		},
		"images":     images,
		"supersedes": []any{},
		"publisher": map[string]any{
			"cluster":     imgDelivPeerCluster,
			"fetch_image": imgDelivFetchImage,
			"copy_image":  "peer-skopeo@sha256:" + strings.Repeat("1", 64),
		},
		"receipt": receiptField,
	}
	layers = append(layers, imgDelivLayerSpec{imgDelivDelivery, imgDelivCompactJSONBytes(t, doc)})
	if len(opts.receiptData) > 0 && !opts.omitReceipt {
		layers = append(layers, imgDelivLayerSpec{imgDelivReceipt, opts.receiptData})
	}
	return imgDelivRecordImage(t, layers, nil), doc
}

func imgDelivWritePeerFollowerTable(t testing.TB, p *imgDelivPublisher, names []string, form string, withStage bool, extra ...string) {
	t.Helper()
	base := p.tableLines(imgDelivTableOpts{form: form, names: names})
	lines := append(slices.Clone(base),
		"source-registry "+imgDelivPeerHost,
		"restore-peer-registry "+imgDelivPeerHost,
	)
	if withStage {
		lines = append(lines, "stage "+imgDelivPeerStage)
	}
	lines = append(lines, extra...)
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
}

func imgDelivSetDescriptorPeer(builds *imgDelivBuilds, peerHost string, entries []imgDelivStagedEntry) {
	descImages := builds.descriptor.(map[string]any)["images"].(map[string]any)
	for _, e := range entries {
		entry := descImages[e.target].(map[string]any)
		entry["repository"] = fmt.Sprintf("%s/%s/%s", peerHost, imgDelivProject, e.name)
		if e.isDual {
			entry["platforms"] = []string{"linux/amd64", "linux/arm64"}
		}
	}
}

// Peer-follower automatically syncs verified peer-published commits from the mirror (both staged
// and archive transports, single/dual members, and partial retries) without contacting the peer
// Harbor or writing to the mirror.
func TestHeavyPeerFollowerSyncsVerifiedPeerPublicationFromMirror(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"staged dual+single", "partial retry", "archive transport"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			primaryImg := imgDelivDualIndex(t, "complete")
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("worker payload " + scenario)})
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", true},
				{imgDelivWorker, imgDelivWorker, workerImg, "reused", false},
			}
			targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
			names := []string{imgDelivName, imgDelivWorker}

			withStage := scenario != "archive transport"
			imgDelivWritePeerFollowerTable(t, p, names, "checks", withStage, "profile "+imgDelivName+" dual")

			// Seed an already-synced C1 in both Harbor and mirror.
			prevImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("previous c1")})
			prevRec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c1"}`)}}, nil)
			for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
				for _, n := range names {
					p.seed(host, imgDelivC1, prevImg, false, n)
					p.seed(host, imgDelivC1+".delivery", prevRec, false, n)
				}
			}

			builds := imgDelivNewBuilds(t, gh, p.root, "checks", targets, "", "")
			imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

			var rec imgDelivImage
			if withStage {
				receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
				receiptBytes := imgDelivCompactJSONBytes(t, receiptDoc)
				builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
				builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
				builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptBytes, nil)
				rec, _ = imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:      imgDelivC2,
					buildRun:    102,
					checksRun:   202,
					entries:     entries,
					receiptID:   1021,
					receiptData: receiptBytes,
				})
			} else {
				primaryPath := filepath.Join(t.TempDir(), imgDelivName+".oci.tar")
				workerPath := filepath.Join(t.TempDir(), imgDelivWorker+".oci.tar")
				imgDelivOCIArchive(t, primaryPath, imgDelivOCIArchiveOpts{rootedImage: &primaryImg})
				imgDelivOCIArchive(t, workerPath, imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{layer: []byte("worker payload " + scenario)}})
				primaryArchive, err := os.ReadFile(primaryPath)
				if err != nil {
					t.Fatalf("read primary archive: %v", err)
				}
				workerArchive, err := os.ReadFile(workerPath)
				if err != nil {
					t.Fatalf("read worker archive: %v", err)
				}
				builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
				builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
				builds.addArtifact(102, 1020, imgDelivC2, imgDelivName+".oci.tar", primaryArchive, nil)
				builds.addArtifact(102, 1022, imgDelivC2, imgDelivWorker+".oci.tar", workerArchive, nil)
				dualReceipt := imgDelivDualReceipt(t, imgDelivC2, imgDelivName, imgDelivName, primaryImg, primaryArchive)
				dualReceipt["images"].(map[string]any)[imgDelivName].(map[string]any)["repository"] = fmt.Sprintf("%s/%s/%s", imgDelivPeerHost, imgDelivProject, imgDelivName)
				receiptBytes := imgDelivCompactJSONBytes(t, dualReceipt)
				builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptBytes, nil)
				rec, _ = imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:    imgDelivC2,
					buildRun:  102,
					checksRun: 202,
					entries:   entries,
					archives: map[string]map[string]any{
						imgDelivName:   {"id": 1020, "name": imgDelivName + ".oci.tar", "digest": imgDelivDigest(primaryArchive), "bytes": len(primaryArchive)},
						imgDelivWorker: {"id": 1022, "name": imgDelivWorker + ".oci.tar", "digest": imgDelivDigest(workerArchive), "bytes": len(workerArchive)},
					},
					receiptID:   1021,
					receiptData: receiptBytes,
				})
			}
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			wantPrimary := p.seed("ghcr.io", imgDelivC2, primaryImg, false, imgDelivName)
			wantWorker := p.seed("ghcr.io", imgDelivC2, workerImg, false, imgDelivWorker)
			wantRec := p.seed("ghcr.io", imgDelivC2+".delivery", rec, false, imgDelivName)
			p.seed("ghcr.io", imgDelivC2+".delivery", rec, false, imgDelivWorker)

			if scenario == "partial retry" {
				p.seed(imgDelivHarbor, imgDelivC2, primaryImg, false, imgDelivName)
				p.seed(imgDelivHarbor, imgDelivC2+".delivery", rec, false, imgDelivName)
			}

			res, doc := p.fullPass(gh)
			if res.ExitCode != 0 {
				t.Fatalf("fullPass failed (exit %d):\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			wantStdout := fmt.Sprintf("delivery of %s: 0 delivered, 0 refused, 0 held, 0 stale\n", imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})

			if got, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivName); !ok || got != wantPrimary {
				t.Fatalf("harbor %s:%s = %q (%v), want %q", imgDelivName, imgDelivC2, got, ok, wantPrimary)
			}
			if got, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivWorker); !ok || got != wantWorker {
				t.Fatalf("harbor %s:%s = %q (%v), want %q", imgDelivWorker, imgDelivC2, got, ok, wantWorker)
			}
			for _, n := range names {
				if got, ok := p.tag(imgDelivHarbor, imgDelivC2+".delivery", n); !ok || got != wantRec {
					t.Fatalf("harbor %s:%s.delivery = %q (%v), want %q", n, imgDelivC2, got, ok, wantRec)
				}
			}
			for _, call := range p.calls() {
				joined := strings.Join(call, " ")
				if strings.Contains(joined, imgDelivPeerHost) {
					t.Fatalf("peer-follower contacted source-registry directly: %v", call)
				}
				if call[0] == "copy" && strings.HasPrefix(call[len(call)-1], "docker://ghcr.io/") {
					t.Fatalf("peer-follower unexpectedly wrote to mirror: %v", call)
				}
			}

			// A second pass now sees Harbor == mirror with zero writes.
			start := len(p.calls())
			p.freshPass()
			res2, _ := p.fullPass(gh)
			if res2.ExitCode != 0 {
				t.Fatalf("second fullPass failed (exit %d): %s", res2.ExitCode, res2.Stderr)
			}
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected zero writes on steady-state second pass, got %v", p.writes(start))
			}
		})
	}
}

// Compromised, tampered, or unverified mirror tags are refused and fenced in fetch and NEVER
// imported into Harbor.
func TestHeavyPeerFollowerFencesSpoofedOrUnverifiedMirrorTags(t *testing.T) {
	t.Parallel()
	cases := []string{
		"wrong image digest",
		"tampered delivery digest",
		"delivery names local harbor",
		"delivery missing receipt layer",
		"mismatched sibling delivery records",
		"non-main commit",
		"missing checks run",
		"wrong stage authority in receipt",
		"forbidden org source label",
		"missing sibling image with delivery present",
		"import fails closed without verified_restores",
		"unaccepted non-commit tag holds",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			primaryImg := imgDelivDualIndex(t, "complete")
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("legit worker")})
			if tc == "forbidden org source label" {
				workerImg = imgDelivOCIImage(t, imgDelivOCIImageOpts{
					layer:       []byte("linked worker"),
					sourceLabel: "https://github.com/keroack/private-repo",
				})
			}
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", true},
				{imgDelivWorker, imgDelivWorker, workerImg, "built", false},
			}
			targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
			names := []string{imgDelivName, imgDelivWorker}

			imgDelivWritePeerFollowerTable(t, p, names, "checks", true, "profile "+imgDelivName+" dual")

			commit := imgDelivC2
			if tc == "non-main commit" {
				commit = imgDelivC9
			}

			builds := imgDelivNewBuilds(t, gh, p.root, "checks", targets, "", "")
			imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

			receiptHost := imgDelivPeerHost
			if tc == "wrong stage authority in receipt" {
				receiptHost = imgDelivHarbor
			}
			receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, commit, imgDelivPeerStage, entries)
			if tc == "wrong stage authority in receipt" {
				for _, e := range entries {
					recipeSHA := receiptDoc["images"].(map[string]any)[e.target].(map[string]any)["recipe_sha256"].(string)
					receiptDoc["export"].(map[string]any)["staged"].(map[string]any)[e.target].(map[string]any)["ref"] =
						fmt.Sprintf("%s/%s/%s/%s:build-v2-%s", receiptHost, imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target, recipeSHA)
				}
			}
			receiptBytes := imgDelivCompactJSONBytes(t, receiptDoc)

			builds.addRun(102, commit, imgDelivBuild, 20, map[string]any{"event": "push"})
			if tc != "missing checks run" {
				builds.addRun(202, commit, imgDelivChecks, 30, map[string]any{"event": "push"})
			}
			builds.addArtifact(102, 1021, commit, "images-receipt.json", receiptBytes, nil)
			if tc == "non-main commit" {
				builds.serve(imgDelivC1)
			} else {
				builds.serve(imgDelivC2, imgDelivC1)
			}
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			recOpts := imgDelivPeerRecordOpts{
				commit:      commit,
				buildRun:    102,
				checksRun:   202,
				entries:     entries,
				receiptID:   1021,
				receiptData: receiptBytes,
			}
			switch tc {
			case "delivery names local harbor":
				recOpts.harborHost = imgDelivHarbor
				recOpts.stageHost = imgDelivPeerHost
			case "delivery missing receipt layer":
				recOpts.omitReceipt = true
			}
			rec, recDoc := imgDelivPeerDeliveryRecord(t, recOpts)
			if tc == "tampered delivery digest" {
				recDoc["images"].([]any)[1].(map[string]any)["digest"] = imgDelivAnother
				rec = imgDelivRecordImage(t, []imgDelivLayerSpec{
					{imgDelivDelivery, imgDelivCompactJSONBytes(t, recDoc)},
					{imgDelivReceipt, receiptBytes},
				}, nil)
			}

			if tc == "unaccepted non-commit tag holds" {
				p.seed("ghcr.io", "v1.0.0", workerImg, false, imgDelivWorker)
			} else {
				p.seed("ghcr.io", commit, primaryImg, false, imgDelivName)
				if tc == "wrong image digest" {
					spoofed := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("SPOOFED MALICIOUS PAYLOAD")})
					p.seed("ghcr.io", commit, spoofed, false, imgDelivWorker)
				} else if tc != "missing sibling image with delivery present" {
					p.seed("ghcr.io", commit, workerImg, false, imgDelivWorker)
				}
				p.seed("ghcr.io", commit+".delivery", rec, false, imgDelivName)
				if tc == "mismatched sibling delivery records" {
					altDoc := imgDelivDeepCloneJSON(t, recDoc).(map[string]any)
					altDoc["publisher"].(map[string]any)["cluster"] = strings.Repeat("b", 40)
					altRec := imgDelivRecordImage(t, []imgDelivLayerSpec{
						{imgDelivDelivery, imgDelivCompactJSONBytes(t, altDoc)},
						{imgDelivReceipt, receiptBytes},
					}, nil)
					p.seed("ghcr.io", commit+".delivery", altRec, false, imgDelivWorker)
				} else {
					p.seed("ghcr.io", commit+".delivery", rec, false, imgDelivWorker)
				}
			}

			start := len(p.calls())
			if tc == "import fails closed without verified_restores" {
				if res := p.survey(nil); res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				if got := len(p.document("survey")["restores"].([]any)); got != 4 {
					t.Fatalf("expected 4 staged restores from peer-follower survey, got %d", got)
				}
				infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"),
					imgDelivCompactJSONBytes(t, map[string]any{"schema": 1, "sets": []any{}, "words": []any{}}), 0o644)
				if res := p.importCmd(nil); res.ExitCode != 0 {
					t.Fatalf("import failed: %s", res.Stderr)
				}
				if len(p.writes(start)) != 0 {
					t.Fatalf("import wrote unverified peer restores without fetch allowlist: %v", p.writes(start))
				}
				for _, n := range names {
					if _, ok := p.tag(imgDelivHarbor, commit, n); ok {
						t.Fatalf("harbor unexpectedly received %s:%s", n, commit)
					}
					if _, ok := p.tag(imgDelivHarbor, commit+".delivery", n); ok {
						t.Fatalf("harbor unexpectedly received %s:%s.delivery", n, commit)
					}
				}
				return
			}

			res, _ := p.fullPass(gh)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1 for %q, got %d:\nstdout=%s\nstderr=%s", tc, res.ExitCode, res.Stdout, res.Stderr)
			}
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected ZERO writes for %q, got %v", tc, p.writes(start))
			}
			for _, n := range names {
				if _, ok := p.tag(imgDelivHarbor, commit, n); ok {
					t.Fatalf("spoofed/unverified %s:%s entered Harbor", n, commit)
				}
				if _, ok := p.tag(imgDelivHarbor, commit+".delivery", n); ok {
					t.Fatalf("spoofed/unverified %s:%s.delivery entered Harbor", n, commit)
				}
			}
			if tc == "unaccepted non-commit tag holds" {
				if got := len(imgDelivWords(p.document("survey"), "held")); got != 1 {
					t.Fatalf("expected 1 held word in survey, got %d: %v", got, p.document("survey")["words"])
				}
				if _, ok := p.tag(imgDelivHarbor, "v1.0.0", imgDelivWorker); ok {
					t.Fatalf("non-commit tag entered Harbor")
				}
			} else if got := len(imgDelivWords(p.document("fetch"), "refused")); got == 0 {
				t.Fatalf("expected fetch refused word for %q, got words=%v", tc, p.document("fetch")["words"])
			}
		})
	}
}

// Pre-mirror and mid-mirror races exit 0 with a waiting notice (never refused), while still
// syncing older mirrored commits and refusing genuinely invalid staged receipts.
func TestHeavyPeerFollowerHandlesPreMirrorRaceWithoutRefusal(t *testing.T) {
	t.Parallel()
	cases := []string{
		"staged on source-registry not yet in mirror",
		"mid-mirror images present before delivery records",
		"mid-mirror partial delivery records while newer commit landed on main",
		"syncs mirrored C2 while waiting for newer staged C3",
		"invalid staged receipt on newer commit still refuses",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			primaryImg := imgDelivDualIndex(t, "complete")
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("worker race " + tc)})
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", true},
				{imgDelivWorker, imgDelivWorker, workerImg, "reused", false},
			}
			targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
			names := []string{imgDelivName, imgDelivWorker}

			imgDelivWritePeerFollowerTable(t, p, names, "checks", true, "profile "+imgDelivName+" dual")

			// C1 already synced in both Harbor and mirror.
			prevImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1 synced")})
			prevRec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c1"}`)}}, nil)
			for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
				for _, n := range names {
					p.seed(host, imgDelivC1, prevImg, false, n)
					p.seed(host, imgDelivC1+".delivery", prevRec, false, n)
				}
			}

			builds := imgDelivNewBuilds(t, gh, p.root, "checks", targets, "", "")
			imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

			if tc == "syncs mirrored C2 while waiting for newer staged C3" ||
				tc == "mid-mirror partial delivery records while newer commit landed on main" {
				// C2 is built and mirrored in GHCR (fully or mid-mirror of .delivery tags), absent in Harbor.
				receiptC2 := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
				receiptC2Bytes := imgDelivCompactJSONBytes(t, receiptC2)
				builds.addRun(102, imgDelivC2, imgDelivBuild, 40, map[string]any{"event": "push"})
				builds.addRun(202, imgDelivC2, imgDelivChecks, 50, map[string]any{"event": "push"})
				builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptC2Bytes, nil)
				recC2, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:      imgDelivC2,
					buildRun:    102,
					checksRun:   202,
					entries:     entries,
					receiptID:   1021,
					receiptData: receiptC2Bytes,
				})
				p.seed("ghcr.io", imgDelivC2, primaryImg, false, imgDelivName)
				p.seed("ghcr.io", imgDelivC2, workerImg, false, imgDelivWorker)
				p.seed("ghcr.io", imgDelivC2+".delivery", recC2, false, imgDelivName)
				if tc == "syncs mirrored C2 while waiting for newer staged C3" {
					p.seed("ghcr.io", imgDelivC2+".delivery", recC2, false, imgDelivWorker)
				}

				// C3 is newer on main, staged on peer, NOT yet mirrored in GHCR.
				receiptC3 := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC3, imgDelivPeerStage, entries)
				builds.addRun(103, imgDelivC3, imgDelivBuild, 10, map[string]any{"event": "push"})
				builds.addRun(203, imgDelivC3, imgDelivChecks, 15, map[string]any{"event": "push"})
				builds.addArtifact(103, 1031, imgDelivC3, "images-receipt.json", imgDelivCompactJSONBytes(t, receiptC3), nil)
				builds.serve(imgDelivC3, imgDelivC2, imgDelivC1)
			} else {
				receiptHost := imgDelivPeerHost
				if tc == "invalid staged receipt on newer commit still refuses" {
					receiptHost = "rogue.example.test:18443"
				}
				receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
				if receiptHost != imgDelivPeerHost {
					for _, e := range entries {
						recipeSHA := receiptDoc["images"].(map[string]any)[e.target].(map[string]any)["recipe_sha256"].(string)
						receiptDoc["export"].(map[string]any)["staged"].(map[string]any)[e.target].(map[string]any)["ref"] =
							fmt.Sprintf("%s/%s/%s/%s:build-v2-%s", receiptHost, imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target, recipeSHA)
					}
				}
				builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
				builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
				builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", imgDelivCompactJSONBytes(t, receiptDoc), nil)
				if tc == "mid-mirror images present before delivery records" {
					p.seed("ghcr.io", imgDelivC2, primaryImg, false, imgDelivName)
					p.seed("ghcr.io", imgDelivC2, workerImg, false, imgDelivWorker)
				}
				builds.serve(imgDelivC2, imgDelivC1)
			}
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			start := len(p.calls())
			res, _ := p.fullPass(gh)

			if tc == "invalid staged receipt on newer commit still refuses" {
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1 for invalid receipt, got %d:\n%s", res.ExitCode, res.Stderr)
				}
				if got := len(imgDelivWords(p.document("fetch"), "refused")); got == 0 {
					t.Fatalf("expected refused word in fetch, got %v", p.document("fetch")["words"])
				}
				return
			}

			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0 for %q, got %d:\nstdout=%s\nstderr=%s", tc, res.ExitCode, res.Stdout, res.Stderr)
			}
			notices := strings.Join(imgDelivWords(p.document("fetch"), "notice"), "\n")
			if !strings.Contains(notices, "waiting for peer publication") {
				t.Fatalf("expected waiting notice in fetch words, got %v", p.document("fetch")["words"])
			}
			if got := len(imgDelivWords(p.document("fetch"), "refused")); got != 0 {
				t.Fatalf("unexpected refused words: %v", p.document("fetch")["words"])
			}
			if tc == "syncs mirrored C2 while waiting for newer staged C3" {
				for _, n := range names {
					if _, ok := p.tag(imgDelivHarbor, imgDelivC2, n); !ok {
						t.Fatalf("expected C2 image %s imported into Harbor", n)
					}
					if _, ok := p.tag(imgDelivHarbor, imgDelivC2+".delivery", n); !ok {
						t.Fatalf("expected C2 delivery record %s imported into Harbor", n)
					}
					if _, ok := p.tag(imgDelivHarbor, imgDelivC3, n); ok {
						t.Fatalf("unmirrored C3 unexpectedly entered Harbor")
					}
				}
			} else if len(p.writes(start)) != 0 {
				t.Fatalf("expected zero writes during pre/mid-mirror wait, got %v", p.writes(start))
			}
		})
	}
}

// Accept rows stay accepted (unwritten) on a peer-follower while unaccepted peer commits sync,
// and an accept row whose mirror digest drifted still holds.
func TestHeavyPeerFollowerPreservesAcceptRows(t *testing.T) {
	t.Parallel()
	for _, drifted := range []bool{false, true} {
		name := "exact accept rows preserved while new commit syncs"
		if drifted {
			name = "drifted accept row still holds"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			legacyImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("legacy c0")})
			legacyRec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c0"}`)}}, nil)
			legacyAlias := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("legacy v0")})
			c0Dig := p.seed("ghcr.io", imgDelivC0, legacyImg, false)
			c0RecDig := p.seed("ghcr.io", imgDelivC0+".delivery", legacyRec, false)
			v0Dig := p.seed("ghcr.io", "legacy-v0", legacyAlias, false)

			acceptC0 := c0Dig
			if drifted {
				acceptC0 = imgDelivAnother
			}
			imgDelivWritePeerFollowerTable(t, p, []string{imgDelivName}, "checks", true,
				imgDelivAcceptRow(imgDelivName, imgDelivC0, acceptC0),
				imgDelivAcceptRow(imgDelivName, imgDelivC0+".delivery", c0RecDig),
				imgDelivAcceptRow(imgDelivName, "legacy-v0", v0Dig),
			)

			newImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("new peer commit c2")})
			entries := []imgDelivStagedEntry{{imgDelivName, imgDelivName, newImg, "built", false}}
			builds := imgDelivNewBuilds(t, gh, p.root, "checks", nil, "", "")
			imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

			receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
			receiptBytes := imgDelivCompactJSONBytes(t, receiptDoc)
			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
			builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
			builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptBytes, nil)
			builds.serve(imgDelivC2, imgDelivC0)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			rec, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
				commit:      imgDelivC2,
				buildRun:    102,
				checksRun:   202,
				entries:     entries,
				receiptID:   1021,
				receiptData: receiptBytes,
			})
			wantNew := p.seed("ghcr.io", imgDelivC2, newImg, false)
			wantNewRec := p.seed("ghcr.io", imgDelivC2+".delivery", rec, false)

			res, _ := p.fullPass(gh)
			if drifted {
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1 on drifted accept row, got %d:\n%s", res.ExitCode, res.Stderr)
				}
				if got := len(imgDelivWords(p.document("survey"), "held")); got != 1 {
					t.Fatalf("expected 1 held word on drifted accept row, got %d: %v", got, p.document("survey")["words"])
				}
				if _, ok := p.tag(imgDelivHarbor, imgDelivC0); ok {
					t.Fatalf("drifted legacy tag was imported")
				}
				return
			}

			if res.ExitCode != 0 {
				t.Fatalf("fullPass failed (exit %d):\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			wantStdout := fmt.Sprintf("delivery of %s: 3 accepted by the delivery table\ndelivery of %s: 0 delivered, 0 refused, 0 held, 0 stale\n",
				imgDelivProject, imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			if got := len(imgDelivWords(p.document("survey"), "accepted")); got != 3 {
				t.Fatalf("expected 3 accepted words, got %d: %v", got, p.document("survey")["words"])
			}
			for _, legacyTag := range []string{imgDelivC0, imgDelivC0 + ".delivery", "legacy-v0"} {
				if _, ok := p.tag(imgDelivHarbor, legacyTag); ok {
					t.Fatalf("accepted legacy tag %s was unexpectedly imported into Harbor", legacyTag)
				}
			}
			if got, ok := p.tag(imgDelivHarbor, imgDelivC2); !ok || got != wantNew {
				t.Fatalf("new peer image = %q (%v), want %q", got, ok, wantNew)
			}
			if got, ok := p.tag(imgDelivHarbor, imgDelivC2+".delivery"); !ok || got != wantNewRec {
				t.Fatalf("new peer record = %q (%v), want %q", got, ok, wantNewRec)
			}
		})
	}
}

// Non-peer and primary regions MUST keep holding pass absent served unchanged.
func TestHeavyNonPeerRegionStillHoldsPassAbsentServed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra []string
	}{
		{"primary default", nil},
		{"primary with restore-peer-registry only", []string{"restore-peer-registry " + imgDelivPeerHost}},
		{"primary with local source-registry and peer restore", []string{"source-registry " + imgDelivHarbor, "restore-peer-registry " + imgDelivPeerHost}},
		{"source-registry only without restore-peer-registry", []string{"source-registry " + imgDelivPeerHost}},
		{"mismatched source-registry and restore-peer-registry", []string{"source-registry " + imgDelivPeerHost, "restore-peer-registry other.example.test:18482"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			lines := append(p.tableLines(imgDelivTableOpts{form: "checks"}), tc.extra...)
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("mirror only primary " + tc.name)})
			rec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c2"}`)}}, nil)
			p.seed("ghcr.io", imgDelivC2, img, false)
			p.seed("ghcr.io", imgDelivC2+".delivery", rec, false)

			builds := imgDelivNewBuilds(t, gh, p.root, "checks", nil, "", "")
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			start := len(p.calls())
			res, _ := p.fullPass(gh)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1 on non-peer region, got %d:\n%s", res.ExitCode, res.Stderr)
			}
			survey := p.document("survey")
			if got := len(imgDelivWords(survey, "held")); got != 2 {
				t.Fatalf("expected 2 held words in survey, got %d: %v", got, survey["words"])
			}
			imgDelivAssertJSONEqual(t, survey["restores"], []any{})
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected zero writes on held non-peer pass, got %v", p.writes(start))
			}
		})
	}
}

// Harbor's deletion of an old image first gives the image's delivery record a second tag, .retired: only
// that says the image left on purpose, and a missing image without it is held or brought back as ever.
func TestHeavyAnImageRetiredFromHarborStaysAway(t *testing.T) {
	t.Parallel()
	record := func(commit string) imgDelivImage {
		return imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"` + commit + `"}`)}}, nil)
	}
	for _, tc := range []struct {
		name              string
		follower          bool
		harbor, retired   string
		held, broughtBack int
		// meanwhile is whether the region deletes the image between the pass's list and its reads.
		meanwhile bool
	}{
		{"where images are built", false, "c0", "c0", 0, 0, false},
		{"where images are copied from the mirror", true, "c0", "c0", 0, 0, false},
		{"lost where images are built", false, "c0", "", 1, 0, false},
		{"lost where images are copied from the mirror", true, "c0", "", 0, 1, false},
		{"retired by another record", false, "c0", "c1", 1, 0, false},
		{"retired by a record the mirror does not hold", false, "c1", "c1", 2, 0, false},
		{"deleted meanwhile where images are built", false, "c0", "", 0, 0, true},
		{"deleted meanwhile where images are copied from the mirror", true, "c0", "", 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)
			if tc.follower {
				imgDelivWritePeerFollowerTable(t, p, []string{imgDelivName}, "checks", true)
			} else {
				infratest.WriteText(t, p.table, strings.Join(p.tableLines(imgDelivTableOpts{form: "checks"}), "\n")+"\n")
			}
			p.seed("ghcr.io", imgDelivC0, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("an old image")}), false)
			p.seed("ghcr.io", imgDelivC0+".delivery", record("c0"), false)
			p.seed(imgDelivHarbor, imgDelivC0+".delivery", record(tc.harbor), false)
			if tc.retired != "" {
				p.seed(imgDelivHarbor, imgDelivC0+".retired", record(tc.retired), false)
			}
			if tc.meanwhile {
				p.seed(imgDelivHarbor, imgDelivC0, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("an old image")}), false)
				p.skopeoControl(map[string]any{"retired_once_listed": imgDelivC0})
			}
			builds := imgDelivNewBuilds(t, gh, p.root, "checks", nil, "", "")
			builds.serve(imgDelivC0)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			start := len(p.calls())
			res, _ := p.fullPass(gh)
			survey := p.document("survey")
			if got := imgDelivWords(survey, "held"); len(got) != tc.held {
				t.Errorf("held %q, want %d", got, tc.held)
			}
			if got := survey["restores"].([]any); len(got) != tc.broughtBack {
				t.Errorf("brings back %v, want %d", got, tc.broughtBack)
			}
			if tc.held+tc.broughtBack == 0 && res.ExitCode != 0 {
				t.Errorf("exit %d:\n%s", res.ExitCode, res.Stderr)
			}
			if writes := p.writes(start); tc.broughtBack == 0 && len(writes) != 0 {
				t.Errorf("wrote %v", writes)
			}
		})
	}
}

// Peer-follower import refuses (never misclassifies as held with an empty digest) when Harbor
// copy or post-copy readback fails, fencing sibling members and delivery records for that set,
// while preserving held classification for a genuine conflicting digest on readback.
func TestHeavyPeerFollowerRefusesAndFencesImportCopyOrReadbackFailure(t *testing.T) {
	t.Parallel()
	cases := []string{
		"initial read refused fences siblings",
		"readback missing after copy",
		"copy refused fences siblings and records",
		"readback digest conflict still holds",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			primaryImg := imgDelivDualIndex(t, "complete")
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("worker " + tc)})
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", true},
				{imgDelivWorker, imgDelivWorker, workerImg, "built", false},
			}
			targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
			names := []string{imgDelivName, imgDelivWorker}

			imgDelivWritePeerFollowerTable(t, p, names, "checks", true, "profile "+imgDelivName+" dual")
			builds := imgDelivNewBuilds(t, gh, p.root, "checks", targets, "", "")
			imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

			receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
			receiptBytes := imgDelivCompactJSONBytes(t, receiptDoc)
			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
			builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
			builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptBytes, nil)
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			rec, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
				commit:      imgDelivC2,
				buildRun:    102,
				checksRun:   202,
				entries:     entries,
				receiptID:   1021,
				receiptData: receiptBytes,
			})
			primaryDig := p.seed("ghcr.io", imgDelivC2, primaryImg, false, imgDelivName)
			p.seed("ghcr.io", imgDelivC2, workerImg, false, imgDelivWorker)
			p.seed("ghcr.io", imgDelivC2+".delivery", rec, false, imgDelivName)
			p.seed("ghcr.io", imgDelivC2+".delivery", rec, false, imgDelivWorker)

			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			p.fetched(gh)

			otherImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("raced conflict")})
			otherDig := p.seed(imgDelivHarbor, "raced-other", otherImg, false, imgDelivName)
			appDest := fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, imgDelivName, imgDelivC2)
			switch tc {
			case "initial read refused fences siblings":
				p.skopeoControl(map[string]any{
					"inspect_failure": appDest,
				})
			case "readback missing after copy":
				p.skopeoControl(map[string]any{
					"omit_registry_blob": map[string]string{imgDelivHarbor: primaryDig},
				})
			case "copy refused fences siblings and records":
				p.skopeoControl(map[string]any{
					"copy_failure_destination": appDest,
				})
			case "readback digest conflict still holds":
				p.skopeoControl(map[string]any{
					"after_copy": map[string]string{appDest: otherDig},
				})
			}

			res := p.importCmd(nil)
			if res.ExitCode != 0 {
				t.Fatalf("import step exited %d: %s", res.ExitCode, res.Stderr)
			}
			imp := p.document("import")
			refused := imgDelivWords(imp, "refused")
			held := imgDelivWords(imp, "held")

			// Neither sibling worker nor delivery records may enter Harbor after app fails or conflicts.
			if _, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivWorker); ok {
				t.Fatalf("sibling %s:%s was unexpectedly written after %s", imgDelivWorker, imgDelivC2, tc)
			}
			for _, n := range names {
				if _, ok := p.tag(imgDelivHarbor, imgDelivC2+".delivery", n); ok {
					t.Fatalf("record %s:%s.delivery was unexpectedly written after %s", n, imgDelivC2, tc)
				}
			}

			switch tc {
			case "initial read refused fences siblings", "readback missing after copy", "copy refused fences siblings and records":
				if len(held) != 0 {
					t.Fatalf("expected zero held words for %s, got %v", tc, held)
				}
				if len(refused) != 1 {
					t.Fatalf("expected exactly 1 refused word for %s (fenced before siblings/records), got %d: %v", tc, len(refused), refused)
				}
			case "readback digest conflict still holds":
				if len(refused) != 0 {
					t.Fatalf("expected zero refused words for conflict, got %v", refused)
				}
				if len(held) != 1 || !strings.Contains(held[0], " is "+otherDig+" in Harbor ") {
					t.Fatalf("held = %v, want single conflict naming %s", held, otherDig)
				}
			}
		})
	}
}

// Peer-follower never runs local-publisher bind() on Harbor pending records: it holds them
// without a refusal so explicit accept rows remain honored, and never publishes locally
// authored pending records to the mirror.
func TestHeavyPeerFollowerPendingHarborRecordHoldsHonorsAcceptAndNeverMirrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		withStage  bool
		withAccept bool
		wantExit   int
		wantKind   string
	}{
		{"staged pending record honors accept row", true, true, 0, "accepted"},
		{"staged pending record without accept holds", true, false, 1, "held"},
		{"archive pending record never mirrors to GHCR", false, false, 1, "held"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("pending " + tc.name)})
			entries := []imgDelivStagedEntry{{imgDelivName, imgDelivName, img, "built", false}}

			// C1 already synced in both Harbor and mirror.
			prevImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1 synced")})
			prevRec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c1"}`)}}, nil)
			for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
				p.seed(host, imgDelivC1, prevImg, false)
				p.seed(host, imgDelivC1+".delivery", prevRec, false)
			}

			builds := imgDelivNewBuilds(t, gh, p.root, "checks", nil, "", "")
			imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

			var pendingRec imgDelivImage
			if tc.withStage {
				receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
				receiptBytes := imgDelivCompactJSONBytes(t, receiptDoc)
				builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
				builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
				builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptBytes, nil)
				pendingRec, _ = imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:      imgDelivC2,
					harborHost:  imgDelivHarbor,
					buildRun:    102,
					checksRun:   202,
					entries:     entries,
					receiptID:   1021,
					receiptData: receiptBytes,
				})
			} else {
				archivePath := filepath.Join(t.TempDir(), imgDelivName+".oci.tar")
				imgDelivOCIArchive(t, archivePath, imgDelivOCIArchiveOpts{image: imgDelivOCIImageOpts{layer: []byte("pending " + tc.name)}})
				archiveBytes, err := os.ReadFile(archivePath)
				if err != nil {
					t.Fatalf("read archive: %v", err)
				}
				builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
				builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
				builds.addArtifact(102, 1020, imgDelivC2, imgDelivName+".oci.tar", archiveBytes, nil)
				pendingRec, _ = imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:     imgDelivC2,
					harborHost: imgDelivHarbor,
					buildRun:   102,
					checksRun:  202,
					entries:    entries,
					archives: map[string]map[string]any{
						imgDelivName: {"id": 1020, "name": imgDelivName + ".oci.tar", "digest": imgDelivDigest(archiveBytes), "bytes": len(archiveBytes)},
					},
				})
			}
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			// Seed Harbor-only pending C2 image and C2.delivery record (absent from ghcr.io).
			p.seed(imgDelivHarbor, imgDelivC2, img, false)
			pendingDig := p.seed(imgDelivHarbor, imgDelivC2+".delivery", pendingRec, false)

			var extra []string
			if tc.withAccept {
				extra = append(extra, imgDelivAcceptRow(imgDelivName, imgDelivC2+".delivery", pendingDig))
			}
			imgDelivWritePeerFollowerTable(t, p, []string{imgDelivName}, "checks", tc.withStage, extra...)

			start := len(p.calls())
			res, _ := p.fullPass(gh)
			if res.ExitCode != tc.wantExit {
				t.Fatalf("exit = %d, want %d:\nstdout=%s\nstderr=%s", res.ExitCode, tc.wantExit, res.Stdout, res.Stderr)
			}
			fetchDoc := p.document("fetch")
			imgDelivAssertJSONEqual(t, fetchDoc["sets"], []any{})
			if got := imgDelivWords(fetchDoc, tc.wantKind); len(got) != 1 || !strings.Contains(got[0], "peer-follower does not publish Harbor pending records") {
				t.Fatalf("expected 1 %s word explaining peer-follower pending hold, got words=%v", tc.wantKind, fetchDoc["words"])
			}
			if len(p.writes(start)) != 0 {
				t.Fatalf("peer-follower must not write on Harbor pending record, got %v", p.writes(start))
			}
			if _, ok := p.tag("ghcr.io", imgDelivC2); ok {
				t.Fatalf("peer-follower unexpectedly mirrored Harbor pending image to ghcr.io")
			}
			if _, ok := p.tag("ghcr.io", imgDelivC2+".delivery"); ok {
				t.Fatalf("peer-follower unexpectedly mirrored Harbor pending record to ghcr.io")
			}
		})
	}
}

// An older commit missing a sibling delivery record behind an already-mirrored newer commit
// must still be refused (not treated as an in-flight mid-mirror race).
func TestHeavyPeerFollowerRefusesOlderPartialDeliveryBehindMirroredNewerCommit(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewOfflineGitHub(t)

	primaryImg := imgDelivDualIndex(t, "complete")
	workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("worker older partial")})
	entries := []imgDelivStagedEntry{
		{imgDelivName, imgDelivName, primaryImg, "built", true},
		{imgDelivWorker, imgDelivWorker, workerImg, "reused", false},
	}
	targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
	names := []string{imgDelivName, imgDelivWorker}

	imgDelivWritePeerFollowerTable(t, p, names, "checks", true, "profile "+imgDelivName+" dual")

	builds := imgDelivNewBuilds(t, gh, p.root, "checks", targets, "", "")
	imgDelivSetDescriptorPeer(builds, imgDelivPeerHost, entries)

	// C3 is already fully mirrored and synced in both registries.
	receiptC3 := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC3, imgDelivPeerStage, entries)
	receiptC3Bytes := imgDelivCompactJSONBytes(t, receiptC3)
	builds.addRun(103, imgDelivC3, imgDelivBuild, 10, map[string]any{"event": "push"})
	builds.addRun(203, imgDelivC3, imgDelivChecks, 15, map[string]any{"event": "push"})
	builds.addArtifact(103, 1031, imgDelivC3, "images-receipt.json", receiptC3Bytes, nil)
	recC3, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
		commit:      imgDelivC3,
		buildRun:    103,
		checksRun:   203,
		entries:     entries,
		receiptID:   1031,
		receiptData: receiptC3Bytes,
	})
	for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
		p.seed(host, imgDelivC3, primaryImg, false, imgDelivName)
		p.seed(host, imgDelivC3, workerImg, false, imgDelivWorker)
		p.seed(host, imgDelivC3+".delivery", recC3, false, imgDelivName)
		p.seed(host, imgDelivC3+".delivery", recC3, false, imgDelivWorker)
	}

	// Older C2 has images and only ONE member's .delivery record in ghcr.io (absent in Harbor).
	receiptC2 := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
	receiptC2Bytes := imgDelivCompactJSONBytes(t, receiptC2)
	builds.addRun(102, imgDelivC2, imgDelivBuild, 40, map[string]any{"event": "push"})
	builds.addRun(202, imgDelivC2, imgDelivChecks, 50, map[string]any{"event": "push"})
	builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptC2Bytes, nil)
	recC2, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
		commit:      imgDelivC2,
		buildRun:    102,
		checksRun:   202,
		entries:     entries,
		receiptID:   1021,
		receiptData: receiptC2Bytes,
	})
	p.seed("ghcr.io", imgDelivC2, primaryImg, false, imgDelivName)
	p.seed("ghcr.io", imgDelivC2, workerImg, false, imgDelivWorker)
	p.seed("ghcr.io", imgDelivC2+".delivery", recC2, false, imgDelivName)
	builds.serve(imgDelivC3, imgDelivC2, imgDelivC1)
	imgDelivOfflineDeliveryRoutes(t, p, gh)

	start := len(p.calls())
	res, _ := p.fullPass(gh)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1 refusing older partial C2 behind mirrored C3, got %d:\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if got := imgDelivWords(p.document("fetch"), "refused"); len(got) == 0 || !strings.Contains(got[0], "missing one or more declared delivery records") {
		t.Fatalf("expected refused word for older partial C2, got words=%v", p.document("fetch")["words"])
	}
	if len(p.writes(start)) != 0 {
		t.Fatalf("expected zero writes, got %v", p.writes(start))
	}
}

// A record that stands in Harbor does not say why its image is gone.
func TestHeavyAnImageMissingFromHarborIsNeverPassedOver(t *testing.T) {
	t.Parallel()
	record := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"commit":"c0"}`)}}, nil)
	for name, tc := range map[string]struct {
		follower       bool
		held, restored int
	}{
		"held where images are built":               {false, 1, 0},
		"brought back where the mirror is followed": {true, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			if tc.follower {
				imgDelivWritePeerFollowerTable(t, p, []string{imgDelivName}, "checks", true)
			} else {
				infratest.WriteText(t, p.table, strings.Join(p.tableLines(imgDelivTableOpts{form: "checks"}), "\n")+"\n")
			}
			p.seed("ghcr.io", imgDelivC0, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("an image")}), false)
			for _, host := range []string{"ghcr.io", imgDelivHarbor} {
				p.seed(host, imgDelivC0+".delivery", record, false)
			}
			p.survey(nil)
			survey := p.document("survey")
			if held, restores := imgDelivWords(survey, "held"), survey["restores"].([]any); len(held) != tc.held || len(restores) != tc.restored {
				t.Fatalf("held %q, restores %v", held, restores)
			}
		})
	}
}
