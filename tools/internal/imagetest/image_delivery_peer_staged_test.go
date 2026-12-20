package imagetest_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func imgDelivConfigurePeerStageRegistry(t testing.TB, p *imgDelivPublisher, host string, private, includePeerAuth bool) {
	t.Helper()
	hostDir := filepath.Join(p.registries, host)
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", hostDir, err)
	}
	sum := sha256.Sum256([]byte(host))
	peerKey := hex.EncodeToString(sum[:])
	infratest.WriteText(t, filepath.Join(hostDir, "authfile-key"), peerKey)
	infratest.WriteText(t, filepath.Join(hostDir, "absent"), "name unknown")
	if private {
		infratest.WriteText(t, filepath.Join(hostDir, "private"), "")
	}
	if includePeerAuth {
		localKeyBytes, err := os.ReadFile(filepath.Join(p.registries, imgDelivHarbor, "authfile-key"))
		if err != nil {
			t.Fatalf("read local harbor authfile-key: %v", err)
		}
		infratest.WriteFile(t, p.authfiles[imgDelivHarbor], imgDelivCompactJSONBytes(t, map[string]any{
			"auths": map[string]any{
				imgDelivHarbor: map[string]any{"auth": strings.TrimSpace(string(localKeyBytes))},
				host:           map[string]any{"auth": peerKey},
			},
		}), 0o644)
	}
}

func imgDelivSeedStagedBlobsOnHost(t testing.TB, p *imgDelivPublisher, host string, img imgDelivImage, repoPath, tag string) string {
	t.Helper()
	blobsDir := filepath.Join(p.registries, host, "blobs")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	for d, data := range img.blobs {
		infratest.WriteFile(t, filepath.Join(blobsDir, strings.TrimPrefix(d, "sha256:")), data, 0o644)
	}
	listed := filepath.Join(p.registries, host, "tags", strings.ReplaceAll(repoPath, "/", "%2F"))
	if err := os.MkdirAll(listed, 0o755); err != nil {
		t.Fatalf("mkdir tags: %v", err)
	}
	root := imgDelivDigest(img.manifest)
	infratest.WriteText(t, filepath.Join(listed, tag), root)
	return root
}

func imgDelivAuthoritativeStagedReceipt(t testing.TB, stageHost, commit, stagePrefix string, entries []imgDelivStagedEntry) map[string]any {
	t.Helper()
	receipt := imgDelivStagedReceiptDoc(t, commit, stagePrefix, entries, "v0.34.2")
	imgs := receipt["images"].(map[string]any)
	staged := receipt["export"].(map[string]any)["staged"].(map[string]any)
	for _, e := range entries {
		recipeSHA := imgs[e.target].(map[string]any)["recipe_sha256"].(string)
		staged[e.target].(map[string]any)["ref"] = fmt.Sprintf(
			"%s/%s/%s/%s:build-v2-%s", stageHost, stagePrefix, strings.ToLower(imgDelivBuilder), e.target, recipeSHA,
		)
	}
	return receipt
}

// Authoritative publisher (PEER_FOLLOWER == false) with restore-peer-registry configured accepts
// staged receipts pointing to either local HARBOR_AUTHORITY or RESTORE_PEER_REGISTRY, verifies
// exact SHA-256 digests and OCI closures (single and dual), honors private/public peer auth via
// --harbor-authfile, and publishes cleanly to local Harbor + GHCR mirror.
func TestHeavyAuthoritativePublisherPromotesPeerStagedBuild(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		stageHost       string
		peerPrivate     bool
		includePeerAuth bool
		tamper          string // "", "digest", "dual-children"
		wantDeliver     bool
		wantImportErr   string
	}{
		{
			name:            "staged at local harbor still delivers",
			stageHost:       imgDelivHarbor,
			peerPrivate:     true,
			includePeerAuth: true,
			wantDeliver:     true,
		},
		{
			name:            "staged at private restore-peer-registry with peer auth delivers",
			stageHost:       imgDelivPeerHost,
			peerPrivate:     true,
			includePeerAuth: true,
			wantDeliver:     true,
		},
		{
			name:            "staged at public restore-peer-registry without peer auth delivers",
			stageHost:       imgDelivPeerHost,
			peerPrivate:     false,
			includePeerAuth: false,
			wantDeliver:     true,
		},
		{
			name:            "staged at private restore-peer-registry without peer auth refuses atomically",
			stageHost:       imgDelivPeerHost,
			peerPrivate:     true,
			includePeerAuth: false,
			wantImportErr:   "unauthorized",
		},
		{
			name:            "peer-staged tampered manifest digest refuses atomically",
			stageHost:       imgDelivPeerHost,
			peerPrivate:     true,
			includePeerAuth: true,
			tamper:          "digest",
			wantImportErr:   "staged manifest does not hash to",
		},
		{
			name:            "peer-staged dual child mismatch refuses atomically",
			stageHost:       imgDelivPeerHost,
			peerPrivate:     true,
			includePeerAuth: true,
			tamper:          "dual-children",
			wantImportErr:   "staged dual index children do not match receipt children",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			imgDelivConfigurePeerStageRegistry(t, p, imgDelivPeerHost, tc.peerPrivate, tc.includePeerAuth)

			names := []string{imgDelivName, imgDelivWorker}
			targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
			lines := append(p.tableLines(imgDelivTableOpts{form: "checks", names: names}),
				"restore-peer-registry "+imgDelivPeerHost,
				"stage "+imgDelivPeerStage,
				"profile "+imgDelivName+" dual",
			)
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			primaryImg := imgDelivDualIndex(t, "complete")
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("peer staged worker " + tc.name)})
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", true},
				{imgDelivWorker, imgDelivWorker, workerImg, "reused", false},
			}
			receiptDoc := imgDelivAuthoritativeStagedReceipt(t, tc.stageHost, imgDelivC2, imgDelivPeerStage, entries)
			for _, e := range entries {
				recipeSHA := receiptDoc["images"].(map[string]any)[e.target].(map[string]any)["recipe_sha256"].(string)
				imgDelivSeedStagedBlobsOnHost(t, p, tc.stageHost, e.image,
					fmt.Sprintf("%s/%s/%s", imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target),
					"build-v2-"+recipeSHA,
				)
			}

			builds := imgDelivNewBuilds(t, gh, p.root, "checks", targets, "", "")
			builds.descriptor.(map[string]any)["images"].(map[string]any)[imgDelivName].(map[string]any)["platforms"] = []string{"linux/amd64", "linux/arm64"}
			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
			builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
			builds.addArtifact(102, 1029, imgDelivC2, "images-receipt.json", imgDelivCompactJSONBytes(t, receiptDoc), nil)
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			if tc.wantDeliver {
				res, doc := p.fullPass(gh)
				if res.ExitCode != 0 {
					t.Fatalf("fullPass failed (exit %d):\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
				}
				wantStdout := fmt.Sprintf("delivery of %s: 1 delivered, 0 refused, 0 held, 0 stale\n", imgDelivProject)
				if res.Stdout != wantStdout {
					t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
				}
				imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC2})

				for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
					if got, ok := p.tag(host, imgDelivC2, imgDelivName); !ok || got != imgDelivDigest(primaryImg.manifest) {
						t.Fatalf("%s %s:%s = %q (%v), want %q", host, imgDelivName, imgDelivC2, got, ok, imgDelivDigest(primaryImg.manifest))
					}
					if got, ok := p.tag(host, imgDelivC2, imgDelivWorker); !ok || got != imgDelivDigest(workerImg.manifest) {
						t.Fatalf("%s %s:%s = %q (%v), want %q", host, imgDelivWorker, imgDelivC2, got, ok, imgDelivDigest(workerImg.manifest))
					}
				}

				// Verify delivery.json binds local Harbor destination and exact stage host.
				rec := p.document("fetch")["sets"].([]any)[0].(map[string]any)["record"].(map[string]any)
				recLayout := rec["layout"].(string)
				recIdx := infratest.ReadJSONMap(t, filepath.Join(recLayout, "index.json"))
				recManifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, recIdx["manifests"].([]any)[0].(map[string]any)))
				deliveryDoc := imgDelivParseJSONMap(t, imgDelivBlobOf(t, recLayout, recManifest["layers"].([]any)[0].(map[string]any)))
				for _, item := range deliveryDoc["images"].([]any) {
					imgDoc := item.(map[string]any)
					if !strings.HasPrefix(imgDoc["harbor"].(string), imgDelivHarbor+"/"+imgDelivProject+"/") {
						t.Fatalf("delivery.json harbor = %v, want prefix %s/%s/", imgDoc["harbor"], imgDelivHarbor, imgDelivProject)
					}
					if !strings.HasPrefix(imgDoc["staged"].(string), tc.stageHost+"/"+imgDelivPeerStage+"/") {
						t.Fatalf("delivery.json staged = %v, want prefix %s/%s/", imgDoc["staged"], tc.stageHost, imgDelivPeerStage)
					}
				}

				var importCopies [][]string
				for _, c := range p.calls() {
					if c[0] == "copy" &&
						strings.HasPrefix(c[len(c)-2], fmt.Sprintf("docker://%s/%s/", tc.stageHost, imgDelivPeerStage)) &&
						strings.HasPrefix(c[len(c)-1], fmt.Sprintf("docker://%s/%s/", imgDelivHarbor, imgDelivProject)) {
						importCopies = append(importCopies, c)
					}
					if tc.stageHost == imgDelivHarbor && strings.Contains(strings.Join(c, " "), imgDelivPeerHost) {
						t.Fatalf("local staged pass unexpectedly contacted peer registry: %v", c)
					}
					if c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "docker://"+imgDelivPeerHost+"/") {
						t.Fatalf("authoritative publisher unexpectedly wrote to peer registry: %v", c)
					}
				}
				if len(importCopies) != 2 {
					t.Fatalf("expected 2 staged import copies from %s, got %d", tc.stageHost, len(importCopies))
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
				return
			}

			// Negative import checks: fetch must bind the peer-staged set first, then import refuses atomically.
			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			fetched := p.fetched(gh)
			sets := fetched["sets"].([]any)
			if len(sets) != 1 {
				t.Fatalf("expected fetch to bind 1 peer-staged set before import check, got %d (words=%v)", len(sets), fetched["words"])
			}

			fetchPath := filepath.Join(p.work, "fetch.json")
			fetchDoc := infratest.ReadJSONMap(t, fetchPath)
			switch tc.tamper {
			case "digest":
				workerDig := imgDelivDigest(workerImg.manifest)
				blobPath := filepath.Join(p.registries, imgDelivPeerHost, "blobs", strings.TrimPrefix(workerDig, "sha256:"))
				infratest.WriteFile(t, blobPath, []byte(`{"tampered":true}`), 0o644)
			case "dual-children":
				for _, item := range fetchDoc["sets"].([]any)[0].(map[string]any)["members"].([]any) {
					m := item.(map[string]any)
					if m["target"] == imgDelivName {
						m["children"].(map[string]any)["linux/arm64"] = "sha256:" + strings.Repeat("0", 64)
					}
				}
				infratest.WriteFile(t, fetchPath, imgDelivCompactJSONBytes(t, fetchDoc), 0o644)
			}

			start := len(p.calls())
			if res := p.importCmd(nil); res.ExitCode != 0 {
				t.Fatalf("import exited %d: %s", res.ExitCode, res.Stderr)
			}
			importDoc := p.document("import")
			imgDelivAssertJSONEqual(t, importDoc["imported"], []any{})
			refused := strings.Join(imgDelivWords(importDoc, "refused"), "\n")
			if !strings.Contains(refused, tc.wantImportErr) {
				t.Fatalf("import refused = %q, want %q", refused, tc.wantImportErr)
			}
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected zero Harbor writes after %s refusal, got %v", tc.name, p.writes(start))
			}
			for _, n := range names {
				if _, ok := p.tag(imgDelivHarbor, imgDelivC2, n); ok {
					t.Fatalf("%s:%s was unexpectedly written despite %s", n, imgDelivC2, tc.name)
				}
			}
		})
	}
}

// Untrusted third-party stage hosts, mixed local+peer receipts, and peer stage hosts without
// restore-peer-registry configured are strictly refused in both fetch and import.
func TestHeavyAuthoritativePublisherRefusesUntrustedOrMixedStageHost(t *testing.T) {
	t.Parallel()
	const rogueHost = "rogue.example.test:18443"
	cases := []struct {
		name         string
		declarePeer  bool
		stageHosts   map[string]string // target -> stage host in receipt
		tamperImport bool
		wantErr      string
	}{
		{
			name:        "fetch refuses untrusted third-party stage host",
			declarePeer: true,
			stageHosts:  map[string]string{imgDelivName: rogueHost, imgDelivWorker: rogueHost},
			wantErr:     "its staged producer receipt is invalid or does not match the declared targets",
		},
		{
			name:        "fetch refuses mixed local and peer stage hosts in one receipt",
			declarePeer: true,
			stageHosts:  map[string]string{imgDelivName: imgDelivHarbor, imgDelivWorker: imgDelivPeerHost},
			wantErr:     "its staged producer receipt is invalid or does not match the declared targets",
		},
		{
			name:        "fetch refuses peer stage host when restore-peer-registry is omitted",
			declarePeer: false,
			stageHosts:  map[string]string{imgDelivName: imgDelivPeerHost, imgDelivWorker: imgDelivPeerHost},
			wantErr:     "its staged producer receipt is invalid or does not match the declared targets",
		},
		{
			name:         "import refuses tampered fetch.json with untrusted third-party stage host",
			declarePeer:  true,
			stageHosts:   map[string]string{imgDelivName: imgDelivHarbor, imgDelivWorker: imgDelivHarbor},
			tamperImport: true,
			wantErr:      "or " + imgDelivPeerHost + "/" + imgDelivPeerStage + "/",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)
			imgDelivConfigurePeerStageRegistry(t, p, imgDelivPeerHost, false, false)

			names := []string{imgDelivName, imgDelivWorker}
			targets := []imgDelivTargetPair{{imgDelivName, imgDelivName}, {imgDelivWorker, imgDelivWorker}}
			lines := append(p.tableLines(imgDelivTableOpts{form: "none", names: names}), "stage "+imgDelivPeerStage)
			if tc.declarePeer {
				lines = append(lines, "restore-peer-registry "+imgDelivPeerHost)
			}
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")

			primaryImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("untrusted test primary " + tc.name)})
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("untrusted test worker " + tc.name)})
			entries := []imgDelivStagedEntry{
				{imgDelivName, imgDelivName, primaryImg, "built", false},
				{imgDelivWorker, imgDelivWorker, workerImg, "built", false},
			}
			receiptDoc := imgDelivStagedReceiptDoc(t, imgDelivC2, imgDelivPeerStage, entries, "v0.34.2")
			imgs := receiptDoc["images"].(map[string]any)
			staged := receiptDoc["export"].(map[string]any)["staged"].(map[string]any)
			for _, e := range entries {
				recipeSHA := imgs[e.target].(map[string]any)["recipe_sha256"].(string)
				host := tc.stageHosts[e.target]
				staged[e.target].(map[string]any)["ref"] = fmt.Sprintf(
					"%s/%s/%s/%s:build-v2-%s", host, imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target, recipeSHA,
				)
				imgDelivSeedStagedBlobsOnHost(t, p, host, e.image,
					fmt.Sprintf("%s/%s/%s", imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target),
					"build-v2-"+recipeSHA,
				)
			}

			builds := imgDelivNewBuilds(t, gh, p.root, "none", targets, "", "")
			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, nil)
			builds.addArtifact(102, 1029, imgDelivC2, "images-receipt.json", imgDelivCompactJSONBytes(t, receiptDoc), nil)
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			if res := p.survey(nil); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			fetched := p.fetched(gh)

			if !tc.tamperImport {
				imgDelivAssertJSONEqual(t, fetched["sets"], []any{})
				refused := strings.Join(imgDelivWords(fetched, "refused"), "\n")
				if !strings.Contains(refused, tc.wantErr) {
					t.Fatalf("fetch refused = %q, want %q", refused, tc.wantErr)
				}
				for _, call := range p.calls() {
					joined := strings.Join(call, " ")
					if strings.Contains(joined, rogueHost) || strings.Contains(joined, imgDelivPeerHost) {
						t.Fatalf("refused fetch unexpectedly contacted non-local registry: %v", call)
					}
				}
				return
			}

			// Tamper fetch.json member staged host to rogueHost and verify import refuses without contacting rogueHost.
			fetchPath := filepath.Join(p.work, "fetch.json")
			fetchDoc := infratest.ReadJSONMap(t, fetchPath)
			for _, item := range fetchDoc["sets"].([]any)[0].(map[string]any)["members"].([]any) {
				m := item.(map[string]any)
				if m["target"] == imgDelivWorker {
					m["staged"] = fmt.Sprintf("%s/%s/%s/%s@%s", rogueHost, imgDelivPeerStage, strings.ToLower(imgDelivBuilder), imgDelivWorker, m["digest"])
				}
			}
			infratest.WriteFile(t, fetchPath, imgDelivCompactJSONBytes(t, fetchDoc), 0o644)

			start := len(p.calls())
			if res := p.importCmd(nil); res.ExitCode != 0 {
				t.Fatalf("import exited %d: %s", res.ExitCode, res.Stderr)
			}
			importDoc := p.document("import")
			imgDelivAssertJSONEqual(t, importDoc["imported"], []any{})
			refused := strings.Join(imgDelivWords(importDoc, "refused"), "\n")
			if !strings.Contains(refused, tc.wantErr) {
				t.Fatalf("import refused = %q, want %q", refused, tc.wantErr)
			}
			if len(p.writes(start)) != 0 {
				t.Fatalf("expected zero Harbor writes, got %v", p.writes(start))
			}
			for _, call := range p.calls() {
				if strings.Contains(strings.Join(call, " "), rogueHost) {
					t.Fatalf("import contacted untrusted rogue registry: %v", call)
				}
			}
		})
	}
}

// Peer-follower (PEER_FOLLOWER == true) preserves fencing invariants even when a build was staged
// locally on the peer-follower's own Harbor: it waits pre-mirror without direct promotion, syncs
// from the mirror after the authoritative publisher promotes and mirrors it, refuses rogue stage
// hosts, and refuses any forged direct build set in import.
func TestHeavyPeerFollowerPreservesFencingForLocallyStagedBuilds(t *testing.T) {
	t.Parallel()
	const rogueHost = "rogue.example.test:18443"
	cases := []string{
		"waits without direct promotion when build staged locally on peer-follower",
		"syncs from mirror after authoritative peer promotes locally-staged build",
		"refuses rogue third-party stage host on peer-follower",
		"import refuses forged direct staged set on peer-follower",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewOfflineGitHub(t)

			primaryImg := imgDelivDualIndex(t, "complete")
			workerImg := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("follower local stage " + tc)})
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

			stageHost := imgDelivHarbor
			if tc == "refuses rogue third-party stage host on peer-follower" {
				stageHost = rogueHost
			}
			receiptDoc := imgDelivPeerStagedReceipt(t, imgDelivPeerHost, imgDelivC2, imgDelivPeerStage, entries)
			for _, e := range entries {
				recipeSHA := receiptDoc["images"].(map[string]any)[e.target].(map[string]any)["recipe_sha256"].(string)
				receiptDoc["export"].(map[string]any)["staged"].(map[string]any)[e.target].(map[string]any)["ref"] = fmt.Sprintf(
					"%s/%s/%s/%s:build-v2-%s", stageHost, imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target, recipeSHA,
				)
				// Seed the locally-staged blobs on peer-follower Harbor to prove it NEVER directly promotes them.
				imgDelivSeedStagedBlobsOnHost(t, p, imgDelivHarbor, e.image,
					fmt.Sprintf("%s/%s/%s", imgDelivPeerStage, strings.ToLower(imgDelivBuilder), e.target),
					"build-v2-"+recipeSHA,
				)
			}
			receiptBytes := imgDelivCompactJSONBytes(t, receiptDoc)

			builds.addRun(102, imgDelivC2, imgDelivBuild, 20, map[string]any{"event": "push"})
			builds.addRun(202, imgDelivC2, imgDelivChecks, 30, map[string]any{"event": "push"})
			builds.addArtifact(102, 1021, imgDelivC2, "images-receipt.json", receiptBytes, nil)
			builds.serve(imgDelivC2, imgDelivC1)
			imgDelivOfflineDeliveryRoutes(t, p, gh)

			if tc == "import refuses forged direct staged set on peer-follower" {
				if res := p.survey(nil); res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				// Forge a fetch.json containing a direct staged set pointing at local Harbor stage.
				recImg, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:      imgDelivC2,
					harborHost:  imgDelivHarbor,
					stageHost:   imgDelivHarbor,
					buildRun:    102,
					checksRun:   202,
					entries:     entries,
					receiptID:   1021,
					receiptData: receiptBytes,
				})
				recLayout := filepath.Join(p.work, "forged-rec")
				imgDelivWriteLayout(t, recLayout, recImg)
				forgedFetch := map[string]any{
					"schema": 1,
					"sets": []any{
						map[string]any{
							"set":     imgDelivBuilder + "@" + imgDelivC2,
							"builder": imgDelivBuilder,
							"commit":  imgDelivC2,
							"run":     102,
							"members": []any{
								map[string]any{
									"target": imgDelivWorker,
									"name":   imgDelivWorker,
									"digest": imgDelivDigest(workerImg.manifest),
									"staged": fmt.Sprintf("%s/%s/%s/%s@%s", imgDelivHarbor, imgDelivPeerStage, strings.ToLower(imgDelivBuilder), imgDelivWorker, imgDelivDigest(workerImg.manifest)),
									"dual":   false,
								},
							},
							"record": map[string]any{
								"digest": imgDelivDigest(recImg.manifest),
								"layout": recLayout,
							},
						},
					},
					"words": []any{},
				}
				infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, forgedFetch), 0o644)

				start := len(p.calls())
				if res := p.importCmd(nil); res.ExitCode != 0 {
					t.Fatalf("import exited %d: %s", res.ExitCode, res.Stderr)
				}
				importDoc := p.document("import")
				imgDelivAssertJSONEqual(t, importDoc["imported"], []any{})
				refused := strings.Join(imgDelivWords(importDoc, "refused"), "\n")
				if !strings.Contains(refused, "peer-follower does not import direct build sets") {
					t.Fatalf("import refused = %q, want peer-follower direct-set refusal", refused)
				}
				if len(p.writes(start)) != 0 {
					t.Fatalf("peer-follower wrote on forged direct staged set: %v", p.writes(start))
				}
				if _, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivWorker); ok {
					t.Fatalf("forged direct staged set entered peer-follower Harbor")
				}
				return
			}

			if tc == "syncs from mirror after authoritative peer promotes locally-staged build" ||
				tc == "refuses rogue third-party stage host on peer-follower" {
				rec, _ := imgDelivPeerDeliveryRecord(t, imgDelivPeerRecordOpts{
					commit:      imgDelivC2,
					harborHost:  imgDelivPeerHost,
					stageHost:   stageHost,
					buildRun:    102,
					checksRun:   202,
					entries:     entries,
					receiptID:   1021,
					receiptData: receiptBytes,
				})
				p.seed("ghcr.io", imgDelivC2, primaryImg, false, imgDelivName)
				p.seed("ghcr.io", imgDelivC2, workerImg, false, imgDelivWorker)
				p.seed("ghcr.io", imgDelivC2+".delivery", rec, false, imgDelivName)
				p.seed("ghcr.io", imgDelivC2+".delivery", rec, false, imgDelivWorker)
			}

			start := len(p.calls())
			res, doc := p.fullPass(gh)

			switch tc {
			case "waits without direct promotion when build staged locally on peer-follower":
				if res.ExitCode != 0 {
					t.Fatalf("expected exit 0 waiting on locally-staged build, got %d:\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
				}
				imgDelivAssertJSONEqual(t, p.document("fetch")["sets"], []any{})
				notices := strings.Join(imgDelivWords(p.document("fetch"), "notice"), "\n")
				if !strings.Contains(notices, fmt.Sprintf("staged at %s and not yet in the mirror: waiting for peer publication", imgDelivHarbor)) {
					t.Fatalf("expected waiting notice naming %s, got words=%v", imgDelivHarbor, p.document("fetch")["words"])
				}
				if len(p.writes(start)) != 0 {
					t.Fatalf("peer-follower must not write while waiting, got %v", p.writes(start))
				}
				for _, n := range names {
					if _, ok := p.tag(imgDelivHarbor, imgDelivC2, n); ok {
						t.Fatalf("peer-follower directly promoted %s:%s before authoritative publication", n, imgDelivC2)
					}
				}
			case "syncs from mirror after authoritative peer promotes locally-staged build":
				if res.ExitCode != 0 {
					t.Fatalf("expected exit 0 syncing promoted build, got %d:\nstdout=%s\nstderr=%s", res.ExitCode, res.Stdout, res.Stderr)
				}
				imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
				if got, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivName); !ok || got != imgDelivDigest(primaryImg.manifest) {
					t.Fatalf("harbor %s:%s = %q (%v), want %q", imgDelivName, imgDelivC2, got, ok, imgDelivDigest(primaryImg.manifest))
				}
				if got, ok := p.tag(imgDelivHarbor, imgDelivC2, imgDelivWorker); !ok || got != imgDelivDigest(workerImg.manifest) {
					t.Fatalf("harbor %s:%s = %q (%v), want %q", imgDelivWorker, imgDelivC2, got, ok, imgDelivDigest(workerImg.manifest))
				}
				for _, call := range p.calls() {
					joined := strings.Join(call, " ")
					if strings.Contains(joined, imgDelivPeerHost) {
						t.Fatalf("peer-follower contacted peer Harbor directly: %v", call)
					}
					if call[0] == "copy" && strings.HasPrefix(call[len(call)-1], "docker://ghcr.io/") {
						t.Fatalf("peer-follower unexpectedly wrote to mirror: %v", call)
					}
				}
			case "refuses rogue third-party stage host on peer-follower":
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1 refusing rogue stage host, got %d:\n%s", res.ExitCode, res.Stderr)
				}
				if got := len(imgDelivWords(p.document("fetch"), "refused")); got == 0 {
					t.Fatalf("expected fetch refused word for rogue stage host, got words=%v", p.document("fetch")["words"])
				}
				if len(p.writes(start)) != 0 {
					t.Fatalf("expected zero writes on rogue stage host, got %v", p.writes(start))
				}
			}
		})
	}
}
