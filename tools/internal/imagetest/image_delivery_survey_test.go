package imagetest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// 1. test_the_copy_tool_is_pinned_by_its_immutable_tag_and_digest (Light, 1i)
func TestTheCopyToolIsPinnedByItsImmutableTagAndDigest(t *testing.T) {
	t.Parallel()
	tc := imgDelivToolchain(t)
	re := regexp.MustCompile(`^quay\.io/containers/skopeo:v[0-9]+\.[0-9]+\.[0-9]+-immutable@sha256:[0-9a-f]{64}$`)
	if !re.MatchString(tc["skopeo"]) {
		t.Fatalf("unexpected skopeo pin: %q", tc["skopeo"])
	}
}

// 2. test_jq_is_the_catalogs_jq_by_digest (Light, 1i)
func TestJQIsTheCatalogsJQByDigest(t *testing.T) {
	t.Parallel()
	tc := imgDelivToolchain(t)
	cat := infratest.LoadCatalog(t)
	jqPkg := cat.Package(t, "jq")
	if jqPkg.Pin == nil {
		t.Fatalf("catalog jq package has nil pin")
	}
	re := regexp.MustCompile(`^ghcr\.io/jqlang/jq:` + regexp.QuoteMeta(*jqPkg.Pin) + `@sha256:[0-9a-f]{64}$`)
	if !re.MatchString(tc["jq"]) {
		t.Fatalf("unexpected jq pin %q for catalog jq %q", tc["jq"], *jqPkg.Pin)
	}
}

// 3. test_the_publisher_refuses_a_table_it_cannot_read (Heavy, 14i)
func TestHeavyThePublisherRefusesATableItCannotRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		change  func([]string) []string
		refusal string
	}{
		{
			name:    "unknown key",
			change:  func(lines []string) []string { return append(slices.Clone(lines), "colour blue") },
			refusal: imgDelivUnreadableLine(8),
		},
		{
			name:    "no harbor line",
			change:  func(lines []string) []string { return lines[1:] },
			refusal: "has no harbor line: nothing read",
		},
		{
			name: "a name under two builders",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), fmt.Sprintf("builder keroack/other %s none workflow_dispatch %s", imgDelivBuild, imgDelivName))
			},
			refusal: fmt.Sprintf("names %s twice: nothing read", imgDelivName),
		},
		{
			name: "a cluster that is not 40 hex",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[4] = "cluster c0ffee"
				return out
			},
			refusal: imgDelivUnreadableLine(5),
		},
		{
			name: "a workflow outside .github/workflows",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[6] = fmt.Sprintf("builder %s build-image.yaml none push %s", imgDelivBuilder, imgDelivName)
				return out
			},
			refusal: imgDelivUnreadableLine(7),
		},
		{
			name: "a checks field that is neither a workflow nor none",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[6] = fmt.Sprintf("builder %s %s quality.yaml push %s", imgDelivBuilder, imgDelivBuild, imgDelivName)
				return out
			},
			refusal: imgDelivUnreadableLine(7),
		},
		{
			name: "a blank line",
			change: func(lines []string) []string {
				out := make([]string, 0, len(lines)+1)
				out = append(out, lines[:3]...)
				out = append(out, "")
				out = append(out, lines[3:]...)
				return out
			},
			refusal: imgDelivUnreadableLine(4),
		},
		{
			name: "an event outside push, workflow_dispatch, and workflow_run",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[6] = fmt.Sprintf("builder %s %s none pull_request %s", imgDelivBuilder, imgDelivBuild, imgDelivName)
				return out
			},
			refusal: imgDelivUnreadableLine(7),
		},
		{
			name: "duplicate event in builder row",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[6] = fmt.Sprintf("builder %s %s none push,push %s", imgDelivBuilder, imgDelivBuild, imgDelivName)
				return out
			},
			refusal: "names event push twice: nothing read",
		},
		{
			name: "duplicate workflow_run event in three-event builder row",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[6] = fmt.Sprintf("builder %s %s none workflow_run,workflow_dispatch,workflow_run %s", imgDelivBuilder, imgDelivBuild, imgDelivName)
				return out
			},
			refusal: "names event workflow_run twice: nothing read",
		},
		{
			name: "four events in builder row",
			change: func(lines []string) []string {
				out := slices.Clone(lines)
				out[6] = fmt.Sprintf("builder %s %s none push,workflow_dispatch,workflow_run,push %s", imgDelivBuilder, imgDelivBuild, imgDelivName)
				return out
			},
			refusal: imgDelivUnreadableLine(7),
		},
		{
			name: "duplicate stage row",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "stage core-build-cache/stage", "stage other-stage")
			},
			refusal: "names stage twice: nothing read",
		},
		{
			name: "invalid stage prefix with uppercase",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "stage Core-Stage")
			},
			refusal: imgDelivUnreadableLine(8),
		},
		{
			name: "invalid stage prefix with traversal",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "stage ../escape")
			},
			refusal: imgDelivUnreadableLine(8),
		},
		{
			name: "duplicate source-registry row",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "source-registry a.example.test:18443", "source-registry b.example.test:18443")
			},
			refusal: "names source-registry twice: nothing read",
		},
		{
			name: "duplicate restore-peer-registry row",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "restore-peer-registry a.example.test:18443", "restore-peer-registry b.example.test:18443")
			},
			refusal: "names restore-peer-registry twice: nothing read",
		},
		{
			name: "invalid source-registry with path",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "source-registry producer.example.test/core")
			},
			refusal: imgDelivUnreadableLine(8),
		},
		{
			name: "invalid restore-peer-registry with scheme",
			change: func(lines []string) []string {
				return append(slices.Clone(lines), "restore-peer-registry https://peer.example.test:18443")
			},
			refusal: imgDelivUnreadableLine(8),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			lines := tc.change(p.tableLines(imgDelivTableOpts{}))
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
			res := p.survey(nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := fmt.Sprintf("the delivery table %s %s", p.table, tc.refusal)
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected stderr to contain %q, got:\n%s", want, res.Stderr)
			}
			if imgDelivPathExists(p.log) {
				t.Fatalf("expected no skopeo log")
			}
			if imgDelivPathExists(filepath.Join(p.work, "survey.json")) {
				t.Fatalf("expected no survey.json")
			}
		})
	}
}

// 4. test_each_command_holds_its_own_credential_alone (Heavy, 8i)
func TestHeavyEachCommandHoldsItsOwnCredentialAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		step string
		flag string
	}{
		{"survey given the GitHub token", "survey", "--github-token-file"},
		{"survey given the Harbor robot", "survey", "--harbor-authfile"},
		{"fetch given the mirror's credential", "fetch", "--mirror-authfile"},
		{"fetch given the Harbor robot", "fetch", "--harbor-authfile"},
		{"import given the mirror's credential", "import", "--mirror-authfile"},
		{"import given the GitHub token", "import", "--github-token-file"},
		{"mirror given the Harbor robot", "mirror", "--harbor-authfile"},
		{"mirror given the GitHub token", "mirror", "--github-token-file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			ownMap := map[string][2]string{
				"survey": {"--mirror-authfile", p.authfiles["ghcr.io"]},
				"fetch":  {"--github-token-file", p.token},
				"import": {"--harbor-authfile", p.authfiles[imgDelivHarbor]},
				"mirror": {"--mirror-authfile", p.authfiles["ghcr.io"]},
			}
			own := ownMap[tc.step]
			res := p.run(nil, tc.step, "--table", p.table, "--work", p.work, own[0], own[1], tc.flag, p.authfiles[imgDelivHarbor])
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := fmt.Sprintf("%s is not %s's: each command holds its own credential alone", tc.flag, tc.step)
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected stderr to contain %q, got:\n%s", want, res.Stderr)
			}
			if imgDelivPathExists(p.log) {
				t.Fatalf("expected no skopeo log")
			}
			entries, err := os.ReadDir(p.work)
			if err != nil {
				t.Fatalf("readdir work: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("expected empty work dir, got %d entries", len(entries))
			}
		})
	}
}

// 5. test_survey_records_both_registries_and_holds_what_differs (Heavy, 1i)
func TestHeavySurveyRecordsBothRegistriesAndHoldsWhatDiffers(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	images := map[string]imgDelivImage{
		imgDelivC1: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(imgDelivC1)}),
		imgDelivC2: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(imgDelivC2)}),
		imgDelivC3: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(imgDelivC3)}),
	}
	record := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"schema":1}`)}}, nil)
	harbor := map[string]any{
		imgDelivC1:               p.seed(imgDelivHarbor, imgDelivC1, images[imgDelivC1], false),
		imgDelivC1 + ".delivery": p.seed(imgDelivHarbor, imgDelivC1+".delivery", record, false),
		imgDelivC2:               p.seed(imgDelivHarbor, imgDelivC2, images[imgDelivC2], false),
	}
	mirror := map[string]any{
		imgDelivC1:               p.seed("ghcr.io", imgDelivC1, images[imgDelivC1], false),
		imgDelivC1 + ".delivery": p.seed("ghcr.io", imgDelivC1+".delivery", record, false),
		imgDelivC2:               p.seed("ghcr.io", imgDelivC2, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("another")}), false),
		imgDelivC3:               p.seed("ghcr.io", imgDelivC3, images[imgDelivC3], false),
	}
	res := p.survey(nil)
	if res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	imgDelivAssertJSONEqual(t, survey["repositories"], map[string]any{
		imgDelivName: map[string]any{"harbor": harbor, "mirror": mirror},
	})
	rawWords := survey["words"].([]any)
	gotKindSet := make([][2]string, len(rawWords))
	for i, item := range rawWords {
		m := item.(map[string]any)
		gotKindSet[i] = [2]string{m["kind"].(string), m["set"].(string)}
	}
	wantKindSet := [][2]string{
		{"held", imgDelivBuilder + "@" + imgDelivC2},
		{"held", imgDelivBuilder + "@" + imgDelivC3},
	}
	if !slices.Equal(gotKindSet, wantKindSet) {
		t.Fatalf("words (kind, set) = %v, want %v", gotKindSet, wantKindSet)
	}
	wantTexts := []string{
		fmt.Sprintf("%s:%s is %s in Harbor and %s in the mirror: held, nothing written; an operator decides which digest stands and deletes the tag at the other registry",
			imgDelivHarborImage, imgDelivC2, harbor[imgDelivC2], mirror[imgDelivC2]),
		fmt.Sprintf("%s:%s is %s in the mirror and Harbor does not list it: held, nothing written; an operator restores it into Harbor, because the mirror may hold the last copy",
			imgDelivHarborImage, imgDelivC3, mirror[imgDelivC3]),
	}
	if !slices.Equal(imgDelivWords(survey, ""), wantTexts) {
		t.Fatalf("words = %v, want %v", imgDelivWords(survey, ""), wantTexts)
	}
	imgDelivAssertJSONEqual(t, survey["restores"], []any{})
	imgDelivAssertJSONEqual(t, survey["records"], []any{})
	calls := p.calls()
	for _, c := range calls {
		if c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "docker://") {
			t.Fatalf("unexpected docker copy in survey: %v", c)
		}
	}
	var harborCalls [][]string
	for _, c := range calls {
		for _, a := range c {
			if strings.HasPrefix(a, "docker://"+imgDelivHarbor+"/") {
				harborCalls = append(harborCalls, c)
				break
			}
		}
	}
	if len(harborCalls) == 0 {
		t.Fatalf("expected harbor calls")
	}
	for _, c := range harborCalls {
		if slices.Contains(c, "--authfile") || slices.Contains(c, "--src-authfile") {
			t.Fatalf("harbor call carried authfile: %v", c)
		}
	}
}

// 6. test_survey_writes_more_tags_than_one_argument_holds (Heavy, 1i)
func TestHeavySurveyWritesMoreTagsThanOneArgumentHolds(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("one image")})
	for n := range 330 {
		tag := fmt.Sprintf("%03d%s", n, strings.Repeat("t", 125))
		for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
			p.seed(host, tag, img, false)
		}
	}
	res := p.survey(map[string]string{"REPOSITORIES": "fixture-inherited-document"})
	if res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	harborMap := survey["repositories"].(map[string]any)[imgDelivName].(map[string]any)["harbor"].(map[string]any)
	if len(harborMap) != 330 {
		t.Fatalf("expected 330 tags, got %d", len(harborMap))
	}
	imgDelivAssertJSONEqual(t, survey["words"], []any{})
}

// 7. test_survey_reads_without_tls_verification_only_for_an_http_harbor (Heavy, 2i)
func TestHeavySurveyReadsWithoutTLSVerificationOnlyForAnHTTPHarbor(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			lines := p.tableLines(imgDelivTableOpts{})
			lines[0] = fmt.Sprintf("harbor %s://%s %s", scheme, imgDelivHarbor, imgDelivProject)
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
			p.seed(imgDelivHarbor, imgDelivC1, img, true)
			p.seed("ghcr.io", imgDelivC1, img, false)
			p.seed(imgDelivHarbor, imgDelivC2+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"schema":1}`)}}, nil), false)
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			calls := p.calls()
			ops := map[string]bool{}
			hosts := map[string]bool{}
			for _, c := range calls {
				ops[c[0]] = true
				for _, a := range c {
					if strings.Contains(a, "docker://") {
						h := strings.Split(strings.TrimPrefix(a, "docker://"), "/")[0]
						hosts[h] = true
					}
				}
			}
			if !reflect.DeepEqual(ops, map[string]bool{"list-tags": true, "inspect": true, "copy": true}) {
				t.Fatalf("unexpected ops: %v", ops)
			}
			if !reflect.DeepEqual(hosts, map[string]bool{imgDelivHarbor: true, "ghcr.io": true}) {
				t.Fatalf("unexpected hosts: %v", hosts)
			}
			if scheme == "https" {
				for _, c := range calls {
					for _, a := range c {
						if strings.Contains(a, "tls-verify") {
							t.Fatalf("https call had tls-verify: %v", c)
						}
					}
				}
				return
			}
			for _, c := range calls {
				expected := []string{"--tls-verify=false"}
				if c[0] == "copy" {
					expected = []string{"--src-tls-verify=false", "--dest-tls-verify=false"}
				}
				if len(c) < 1+len(expected) || !slices.Equal(c[1:1+len(expected)], expected) {
					t.Fatalf("http call missing expected tls flags %v: %v", expected, c)
				}
			}
		})
	}
}

// 8. test_survey_pulls_what_harbor_lists_and_no_longer_serves (Heavy, 2i)
func TestHeavySurveyPullsWhatHarborListsAndNoLongerServes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		mirrored bool
	}{
		{"the mirror holds it", true},
		{"lost", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
			lost := p.seed(imgDelivHarbor, imgDelivC1, img, true)
			if tc.mirrored {
				p.seed("ghcr.io", imgDelivC1, img, false)
			}
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			imgDelivAssertJSONEqual(t, survey["repositories"].(map[string]any)[imgDelivName].(map[string]any)["harbor"], map[string]any{imgDelivC1: nil})
			stderrLines := imgDelivSplitLines(res.Stderr)
			if len(stderrLines) == 0 || !strings.HasSuffix(stderrLines[0], `manifest unknown"`) {
				t.Fatalf("unexpected stderr first line: %q", res.Stderr)
			}
			if tc.mirrored {
				restores := survey["restores"].([]any)
				if len(restores) != 1 {
					t.Fatalf("expected 1 restore, got %v", restores)
				}
				restore := restores[0].(map[string]any)
				if restore["name"] != imgDelivName || restore["tag"] != imgDelivC1 || restore["digest"] != lost {
					t.Fatalf("unexpected restore: %v", restore)
				}
				layout := restore["layout"].(string)
				wantLayout := filepath.Join(p.work, "survey", "pull", imgDelivName, imgDelivC1)
				if layout != wantLayout {
					t.Fatalf("layout = %q, want %q", layout, wantLayout)
				}
				idx := infratest.ReadJSONMap(t, filepath.Join(layout, "index.json"))
				manifests := idx["manifests"].([]any)
				if len(manifests) != 1 || manifests[0].(map[string]any)["digest"] != lost {
					t.Fatalf("unexpected index manifests: %v", manifests)
				}
				imgDelivAssertJSONEqual(t, survey["words"], []any{})
			} else {
				imgDelivAssertJSONEqual(t, survey["restores"], []any{})
				imgDelivAssertJSONEqual(t, survey["words"], []any{
					map[string]any{
						"kind": "refused",
						"set":  imgDelivBuilder + "@" + imgDelivC1,
						"text": fmt.Sprintf("%s:%s: Harbor lists it and neither Harbor nor the mirror serves it: lost", imgDelivHarborImage, imgDelivC1),
					},
				})
			}
		})
	}
}

// 9. test_survey_pulls_the_records_harbor_holds_and_the_mirror_lacks (Heavy, 1i)
func TestHeavySurveyPullsTheRecordsHarborHoldsAndTheMirrorLacks(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
	p.seed(imgDelivHarbor, imgDelivC1, img, false)
	p.seed("ghcr.io", imgDelivC1, img, false)
	record := p.seed(imgDelivHarbor, imgDelivC1+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{
		{imgDelivDelivery, []byte(`{"schema":1}`)},
		{imgDelivReceipt, []byte("receipt")},
	}, nil), false)
	res := p.survey(nil)
	if res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	layout := filepath.Join(p.work, "survey", "pull", imgDelivName, imgDelivC1+".delivery")
	imgDelivAssertJSONEqual(t, survey["records"], []any{
		map[string]any{"name": imgDelivName, "commit": imgDelivC1, "digest": record, "layout": layout},
	})
	calls := p.calls()
	var copies [][]string
	for _, c := range calls {
		if c[0] == "copy" {
			copies = append(copies, c)
		}
	}
	if len(copies) != 1 {
		t.Fatalf("expected 1 copy call, got %v", copies)
	}
	wantInspect := []string{"inspect", "--raw", "--config", "--no-creds", fmt.Sprintf("docker://%s@%s", imgDelivHarborImage, record)}
	if imgDelivSliceIndexOf(calls, wantInspect) < 0 {
		t.Fatalf("expected inspect call %v in %v", wantInspect, calls)
	}
	copyCall := copies[0]
	if !slices.Contains(copyCall, "--src-no-creds") {
		t.Fatalf("expected --src-no-creds in %v", copyCall)
	}
	if !slices.Equal(copyCall[len(copyCall)-2:], []string{fmt.Sprintf("docker://%s@%s", imgDelivHarborImage, record), "oci:" + layout}) {
		t.Fatalf("unexpected copy tail: %v", copyCall)
	}
	imgDelivAssertJSONEqual(t, survey["words"], []any{})
}

// 10. test_survey_reads_an_absent_repository_as_empty_and_stops_on_any_other_refusal (Heavy, 11i)
func TestHeavySurveyReadsAnAbsentRepositoryAsEmptyAndStopsOnAnyOtherRefusal(t *testing.T) {
	t.Parallel()
	type tcSpec struct {
		side    string
		refusal string
	}
	cases := []tcSpec{
		{"mirror", "Error listing repository tags: fetching tags list: unauthorized: authentication required"},
		{"harbor", "unauthorized: username unknown"},
		{"mirror", "unauthorized: username unknown"},
	}
	for _, side := range []string{"harbor", "mirror"} {
		for _, r := range imgDelivAuthorizationRefusals {
			cases = append(cases, tcSpec{side, r})
		}
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%02d_%s_%s", i, tc.side, tc.refusal), func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			infratest.WriteText(t, filepath.Join(p.registries, "ghcr.io", "absent"), "name unknown: repository name not known to registry")
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("initial survey failed: %s", res.Stderr)
			}
			imgDelivAssertJSONEqual(t, p.document("survey")["repositories"], map[string]any{
				imgDelivName: map[string]any{"harbor": map[string]any{}, "mirror": map[string]any{}},
			})
			if err := os.Remove(filepath.Join(p.work, "survey.json")); err != nil {
				t.Fatalf("remove survey.json: %v", err)
			}
			host, who, image := imgDelivHarbor, "Harbor", imgDelivHarborImage
			if tc.side == "mirror" {
				host, who, image = "ghcr.io", "the mirror", imgDelivMirrorImage
			}
			p.skopeoControl(map[string]any{"fail": fmt.Sprintf("list-tags:%s:%s", host, tc.refusal)})
			res = p.survey(nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := fmt.Sprintf("%s refused %s (%s): nothing more is read this pass", who, image, tc.refusal)
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected stderr to contain %q, got:\n%s", want, res.Stderr)
			}
			if imgDelivPathExists(filepath.Join(p.work, "survey.json")) {
				t.Fatalf("expected no survey.json after refusal")
			}
			if len(p.writes(0)) != 0 {
				t.Fatalf("expected no writes")
			}
		})
	}
}

// 11. test_the_restore_survey_pulls_the_mirrors_tags_within_its_bounds (Heavy, 1i)
func TestHeavyTheRestoreSurveyPullsTheMirrorsTagsWithinItsBounds(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	images := map[string]imgDelivImage{
		imgDelivC1:               imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")}),
		imgDelivC1 + ".delivery": imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"schema":1}`)}}, nil),
		"latest":                 imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")}),
		imgDelivC2:               imgDelivOCIImage(t, imgDelivOCIImageOpts{os: "linux", arch: "arm64", layer: []byte("c2")}),
		imgDelivC3:               imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: bytes.Repeat([]byte("c"), 1048577)}),
		imgDelivC8:               imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c8"), layerExtra: map[string]any{"urls": []string{"https://example.test/layer"}}}),
	}
	seeded := map[string]string{}
	for tag, img := range images {
		seeded[tag] = p.seed("ghcr.io", tag, img, false)
	}
	res := p.survey(nil, "--restore")
	if res.ExitCode != 0 {
		t.Fatalf("restore survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	if survey["mode"] != "restore" {
		t.Fatalf("mode = %v, want restore", survey["mode"])
	}
	restores := survey["restores"].([]any)
	gotRestores := make([][2]string, len(restores))
	for i, item := range restores {
		m := item.(map[string]any)
		gotRestores[i] = [2]string{m["tag"].(string), m["digest"].(string)}
	}
	wantRestores := [][2]string{
		{imgDelivC1, seeded[imgDelivC1]},
		{imgDelivC1 + ".delivery", seeded[imgDelivC1+".delivery"]},
	}
	if !slices.Equal(gotRestores, wantRestores) {
		t.Fatalf("restores = %v, want %v", gotRestores, wantRestores)
	}
	refused := map[string]string{}
	for _, item := range survey["words"].([]any) {
		m := item.(map[string]any)
		if m["kind"] != "refused" {
			t.Fatalf("expected kind refused, got %v", m)
		}
		refused[m["set"].(string)] = m["text"].(string)
	}
	wantKeys := map[string]bool{
		imgDelivBuilder + "@" + imgDelivC2: true,
		imgDelivBuilder + "@" + imgDelivC3: true,
		imgDelivBuilder + "@" + imgDelivC8: true,
		imgDelivName + ":latest":           true,
	}
	if len(refused) != len(wantKeys) {
		t.Fatalf("refused sets = %v, want keys %v", refused, wantKeys)
	}
	for k, text := range refused {
		if !wantKeys[k] {
			t.Fatalf("unexpected refused set %q", k)
		}
		if !strings.HasSuffix(text, ", outside the bounds a restore may copy: refused") {
			t.Fatalf("unexpected refusal suffix for %q: %q", k, text)
		}
	}
	if !strings.HasPrefix(refused[imgDelivBuilder+"@"+imgDelivC2], fmt.Sprintf("%s:%s: its platform is linux/arm64", imgDelivMirrorImage, imgDelivC2)) {
		t.Fatalf("unexpected C2 refusal: %q", refused[imgDelivBuilder+"@"+imgDelivC2])
	}
	if !strings.HasPrefix(refused[imgDelivBuilder+"@"+imgDelivC8], fmt.Sprintf("%s:%s: a descriptor names external URLs", imgDelivMirrorImage, imgDelivC8)) {
		t.Fatalf("unexpected C8 refusal: %q", refused[imgDelivBuilder+"@"+imgDelivC8])
	}
	imgDelivAssertJSONEqual(t, survey["records"], []any{})
}

// 12. test_a_pull_reads_its_manifest_and_config_as_one_object_with_exact_keys (Heavy, 10i)
func TestHeavyAPullReadsItsManifestAndConfigAsOneObjectWithExactKeys(t *testing.T) {
	t.Parallel()
	repeated := imgDelivRepeatedConfigs()
	var identicalScalars func([]byte) []byte
	for _, r := range repeated {
		if r.name == "identical scalar labels" {
			identicalScalars = r.transform
		}
	}
	cases := []struct {
		id    string
		tag   string
		build func(testing.TB) imgDelivImage
		fault string
	}{
		{
			id:  "c4",
			tag: imgDelivC4,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c4"), layerExtra: map[string]any{"size": -1}})
			},
			fault: "a descriptor's size is not a non-negative integer",
		},
		{
			id:  "c5",
			tag: imgDelivC5,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c5"), layerExtra: map[string]any{"URLs": []string{"https://example.test/layer"}}})
			},
			fault: `its manifest has the key "URLs", an OCI field in another case`,
		},
		{
			id:  "c6",
			tag: imgDelivC6,
			build: func(t testing.TB) imgDelivImage {
				tail := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c6")}).manifest
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c6"), manifestTail: tail})
			},
			fault: "its manifest is not one JSON object",
		},
		{
			id:  "c7",
			tag: imgDelivC7,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c7"), configExtra: map[string]any{"OS": "windows"}})
			},
			fault: `its config has the key "OS", an OCI field in another case`,
		},
		{
			id:  "c8",
			tag: imgDelivC8,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c8"), manifestExtra: map[string]any{"layers": "x"}})
			},
			fault: "its manifest is not an OCI image manifest",
		},
		{
			id:  "c9",
			tag: imgDelivC9,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{
					layer: []byte("c9"),
					manifestExtra: map[string]any{
						"config": map[string]any{
							"mediaType": "application/vnd.example+json",
							"digest":    imgDelivAnother,
							"size":      2,
						},
					},
				})
			},
			fault: "its config is application/vnd.example+json",
		},
		{
			id:  "c0",
			tag: imgDelivC0,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c0"), configTail: []byte("{}")})
			},
			fault: "its config is not one JSON object",
		},
		{
			id:  "c1",
			tag: imgDelivC1,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{
					layer:             []byte("c1"),
					manifestTransform: func(d []byte) []byte { return append([]byte(`{"layers":[],`), d[1:]...) },
				})
			},
			fault: "its manifest is not one JSON object",
		},
		{
			id:  "c2",
			tag: imgDelivC2,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c2"), configTransform: imgDelivRepeatedConfiguration})
			},
			fault: "its config is not one JSON object",
		},
		{
			id:  "c3",
			tag: imgDelivC3,
			build: func(t testing.TB) imgDelivImage {
				return imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c3"), configTransform: identicalScalars})
			},
			fault: "its config is not one JSON object",
		},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			p.seed("ghcr.io", tc.tag, tc.build(t), false)
			res := p.survey(nil, "--restore")
			if res.ExitCode != 0 {
				t.Fatalf("restore survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			text := fmt.Sprintf("%s:%s: %s, outside the bounds a restore may copy: refused", imgDelivMirrorImage, tc.tag, tc.fault)
			imgDelivAssertJSONEqual(t, survey["words"], []any{
				map[string]any{"kind": "refused", "set": imgDelivBuilder + "@" + tc.tag, "text": text},
			})
			imgDelivAssertJSONEqual(t, survey["restores"], []any{})
		})
	}
}

// 13. test_survey_refuses_a_tag_whose_pull_fails_and_reads_on (Heavy, 2i)
func TestHeavySurveyRefusesATagWhosePullFailsAndReadsOn(t *testing.T) {
	t.Parallel()
	for _, failing := range []string{"the copy", "the configuration's read"} {
		t.Run(failing, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
			p.seed(imgDelivHarbor, imgDelivC1, img, true)
			p.seed("ghcr.io", imgDelivC1, img, false)
			p.seed(imgDelivHarbor, imgDelivC2+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte(`{"schema":1}`)}}, nil), false)
			line := fmt.Sprintf("Error copying blob sha256:%s: blob unknown to registry", strings.Repeat("a", 64))
			p.skopeoControl(map[string]any{"fail": "copy:ghcr.io:" + line})
			if failing == "the configuration's read" {
				cfg := imgDelivParseJSONMap(t, img.manifest)["config"].(map[string]any)["digest"].(string)
				lostDir := filepath.Join(p.registries, "ghcr.io", "lost")
				if err := os.MkdirAll(lostDir, 0o755); err != nil {
					t.Fatalf("mkdir lost: %v", err)
				}
				infratest.WriteText(t, filepath.Join(lostDir, strings.TrimPrefix(cfg, "sha256:")), "")
				line = imgDelivFormatManifestFailure(
					fmt.Sprintf("docker://%s@%s", imgDelivMirrorImage, imgDelivDigest(img.manifest)),
					imgDelivDigest(img.manifest),
					imgDelivMirrorImage,
					fmt.Sprintf("Error reading blob %s: blob unknown to registry", cfg),
				)
				p.skopeoControl(map[string]any{"fail": ""})
			}
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			imgDelivAssertJSONEqual(t, survey["words"], []any{
				map[string]any{
					"kind": "refused",
					"set":  imgDelivBuilder + "@" + imgDelivC1,
					"text": fmt.Sprintf("%s:%s: the copy tool could not pull it (%s), outside the bounds a restore may copy: refused",
						imgDelivMirrorImage, imgDelivC1, line),
				},
			})
			imgDelivAssertJSONEqual(t, survey["restores"], []any{})
			records := survey["records"].([]any)
			if len(records) != 1 || records[0].(map[string]any)["commit"] != imgDelivC2 {
				t.Fatalf("expected C2 record, got %v", records)
			}
			if imgDelivPathExists(filepath.Join(p.work, "survey", "pull", imgDelivName, imgDelivC1)) {
				t.Fatalf("expected failed pull dir cleaned up")
			}
		})
	}
}

// 14. test_survey_stops_when_a_registry_refuses_a_read (Heavy, 2i)
func TestHeavySurveyStopsWhenARegistryRefusesARead(t *testing.T) {
	t.Parallel()
	for _, side := range []string{"Harbor", "the mirror"} {
		t.Run(side, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
			p.seed(imgDelivHarbor, imgDelivC1, img, false)
			var refusal string
			if side == "Harbor" {
				reply := "Error reading manifest: received unexpected HTTP status: 500 Internal Server Error"
				p.skopeoControl(map[string]any{"fail": fmt.Sprintf("inspect:%s:%s", imgDelivHarbor, reply)})
				line := imgDelivFormatManifestFailure(fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC1), imgDelivC1, imgDelivHarborImage, reply)
				refusal = fmt.Sprintf("Harbor refused %s:%s (%s)", imgDelivHarborImage, imgDelivC1, line)
			} else {
				p.seed("ghcr.io", imgDelivC1, img, true)
				line := imgDelivFormatManifestFailure(fmt.Sprintf("docker://%s:%s", imgDelivMirrorImage, imgDelivC1), imgDelivC1, imgDelivMirrorImage, "manifest unknown")
				refusal = fmt.Sprintf("the mirror refused %s:%s (%s)", imgDelivMirrorImage, imgDelivC1, line)
			}
			res := p.survey(nil)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			want := refusal + ": nothing more is read this pass"
			if !strings.Contains(res.Stderr, want) {
				t.Fatalf("expected stderr to contain %q, got:\n%s", want, res.Stderr)
			}
			if imgDelivPathExists(filepath.Join(p.work, "survey.json")) {
				t.Fatalf("expected no survey.json")
			}
		})
	}
}

// GHCR hands out a layer at an address whose query is its signature.
func TestHeavyARefusalNamesAnAddressWithoutItsSignature(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	p.skopeoControl(map[string]any{"fail": "list-tags:ghcr.io:" + `Get "https://files.test/blob?se=2026&sig=c2lnbmVk%2F": EOF`})
	res := p.survey(nil)
	if want := `(Get "https://files.test/blob": EOF): nothing more is read this pass`; res.ExitCode != 1 || !strings.Contains(res.Stderr, want) {
		t.Fatalf("exit %d, expected stderr to contain %q, got:\n%s", res.ExitCode, want, res.Stderr)
	}
}

// 15. test_survey_pulls_a_record_only_of_the_records_shape (Heavy, 5i)
func TestHeavySurveyPullsARecordOnlyOfTheRecordsShape(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func(testing.TB) imgDelivImage
		fault string
	}{
		{
			name: "another artifact type",
			build: func(t testing.TB) imgDelivImage {
				return imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, map[string]any{"artifactType": "application/vnd.example.other+json"})
			},
			fault: "its artifact type is application/vnd.example.other+json",
		},
		{
			name: "a config that is not the empty one",
			build: func(t testing.TB) imgDelivImage {
				return imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, map[string]any{
					"config": imgDelivDescriptor("application/vnd.oci.image.config.v1+json", []byte("{}")),
				})
			},
			fault: "its config is not the empty descriptor",
		},
		{
			name: "three layers",
			build: func(t testing.TB) imgDelivImage {
				return imgDelivRecordImage(t, []imgDelivLayerSpec{
					{imgDelivDelivery, []byte("{}")},
					{imgDelivReceipt, []byte("1")},
					{imgDelivReceipt, []byte("2")},
				}, nil)
			},
			fault: "it has 3 layers",
		},
		{
			name: "a layer of another media type",
			build: func(t testing.TB) imgDelivImage {
				return imgDelivRecordImage(t, []imgDelivLayerSpec{
					{imgDelivDelivery, []byte("{}")},
					{"application/octet-stream", []byte("other")},
				}, nil)
			},
			fault: fmt.Sprintf("layer %s is outside a delivery record", imgDelivDigest([]byte("other"))),
		},
		{
			name: "a layer over 1048576 bytes",
			build: func(t testing.TB) imgDelivImage {
				return imgDelivRecordImage(t, []imgDelivLayerSpec{
					{imgDelivDelivery, bytes.Repeat([]byte(" "), 1048577)},
				}, nil)
			},
			fault: fmt.Sprintf("layer %s is outside a delivery record", imgDelivDigest(bytes.Repeat([]byte(" "), 1048577))),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			p.writeTable(imgDelivTableOpts{maxArchiveBytes: 8388608})
			img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
			p.seed(imgDelivHarbor, imgDelivC1, img, false)
			p.seed("ghcr.io", imgDelivC1, img, false)
			p.seed(imgDelivHarbor, imgDelivC1+".delivery", tc.build(t), false)
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			text := fmt.Sprintf("%s:%s.delivery: %s, outside the bounds a restore may copy: refused", imgDelivHarborImage, imgDelivC1, tc.fault)
			imgDelivAssertJSONEqual(t, survey["words"], []any{
				map[string]any{"kind": "refused", "set": imgDelivBuilder + "@" + imgDelivC1, "text": text, "fence": true},
			})
			imgDelivAssertJSONEqual(t, survey["records"], []any{})
		})
	}
}

// 16. test_survey_refuses_a_pull_whose_copy_changes_its_digest (Heavy, 1i)
func TestHeavySurveyRefusesAPullWhoseCopyChangesItsDigest(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("c1")})
	p.seed(imgDelivHarbor, imgDelivC1, img, true)
	p.seed("ghcr.io", imgDelivC1, img, false)
	p.skopeoControl(map[string]any{"redigest": true})
	res := p.survey(nil)
	if res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	text := fmt.Sprintf("%s:%s: the copy changed its digest, outside the bounds a restore may copy: refused", imgDelivMirrorImage, imgDelivC1)
	imgDelivAssertJSONEqual(t, survey["words"], []any{
		map[string]any{"kind": "refused", "set": imgDelivBuilder + "@" + imgDelivC1, "text": text},
	})
	imgDelivAssertJSONEqual(t, survey["restores"], []any{})
}

// 17. test_each_step_refuses_a_work_directory_it_cannot_use (Heavy, 3i)
func TestHeavyEachStepRefusesAWorkDirectoryItCannotUse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		work func(testing.TB, string) string
	}{
		{"a relative path", func(_ testing.TB, _ string) string { return "work" }},
		{"a symlink to the work directory", func(t testing.TB, root string) string {
			link := filepath.Join(root, "link")
			if err := os.Symlink(filepath.Join(root, "work"), link); err != nil {
				t.Fatalf("symlink: %v", err)
			}
			return link
		}},
		{"an absent directory", func(_ testing.TB, root string) string { return filepath.Join(root, "absent") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			work := tc.work(t, p.root)
			creds := []struct {
				step, flag, val string
			}{
				{"survey", "--mirror-authfile", p.authfiles["ghcr.io"]},
				{"fetch", "--github-token-file", p.token},
				{"import", "--harbor-authfile", p.authfiles[imgDelivHarbor]},
				{"mirror", "--mirror-authfile", p.authfiles["ghcr.io"]},
			}
			for _, c := range creds {
				res := p.run(nil, c.step, "--table", p.table, "--work", work, c.flag, c.val)
				if res.ExitCode != 1 {
					t.Fatalf("step %s: expected exit 1, got %d: %s", c.step, res.ExitCode, res.Stderr)
				}
				want := "--work must be an existing directory the caller owns, named by its canonical absolute path"
				if !strings.Contains(res.Stderr, want) {
					t.Fatalf("step %s: expected %q in stderr, got:\n%s", c.step, want, res.Stderr)
				}
			}
			if imgDelivPathExists(p.log) {
				t.Fatalf("expected no skopeo log")
			}
			if imgDelivPathExists(p.curlLog) {
				t.Fatalf("expected no curl log")
			}
		})
	}
}

// 18. test_a_step_runs_once_and_after_what_it_needs (Heavy, 11i)
func TestHeavyAStepRunsOnceAndAfterWhatItNeeds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id     string
		step   string
		survey string
	}{
		{"survey again", "survey", "pass"},
		{"fetch before survey", "fetch", ""},
		{"fetch after a restore survey", "fetch", "restore"},
		{"import before survey", "import", ""},
		{"import after restore survey", "import", "restore"},
		{"import before fetch", "import", "pass"},
		{"import again", "import", "import"},
		{"mirror before survey", "mirror", ""},
		{"mirror after restore survey", "mirror", "restore"},
		{"mirror before fetch", "mirror", "pass"},
		{"mirror again", "mirror", "mirror"},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			if tc.survey != "" {
				infratest.WriteFile(t, filepath.Join(p.work, "survey.json"), imgDelivCompactJSONBytes(t, map[string]any{
					"schema": 1, "mode": tc.survey, "words": []any{}, "records": []any{}, "restores": []any{},
				}), 0o644)
			}
			if tc.survey == "import" || tc.survey == "mirror" {
				infratest.WriteText(t, filepath.Join(p.work, tc.survey+".json"), "{}")
			}
			var res infratest.CmdResult
			var refusal string
			switch tc.step {
			case "survey":
				res = p.survey(nil)
				refusal = fmt.Sprintf("survey has already run in %s: one pass runs each step once", p.work)
			case "fetch":
				res = p.fetch("http://127.0.0.1:9", nil)
				refusal = fmt.Sprintf("fetch needs survey.json from survey, which has not run in %s: nothing read", p.work)
			case "import":
				res = p.importCmd(nil)
				if tc.survey == "import" {
					refusal = fmt.Sprintf("import has already run in %s: one pass runs each step once", p.work)
				} else {
					needed := "survey"
					if tc.survey == "pass" {
						needed = "fetch"
					}
					refusal = fmt.Sprintf("import needs %s.json from %s, which has not run in %s: nothing read", needed, needed, p.work)
				}
			default:
				res = p.mirror(nil)
				if tc.survey == "mirror" {
					refusal = fmt.Sprintf("mirror has already run in %s: one pass runs each step once", p.work)
				} else {
					needed := "survey"
					if tc.survey == "pass" {
						needed = "fetch"
					}
					refusal = fmt.Sprintf("mirror needs %s.json from %s, which has not run in %s: nothing read", needed, needed, p.work)
				}
			}
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stderr, refusal) {
				t.Fatalf("expected %q in stderr, got:\n%s", refusal, res.Stderr)
			}
			if imgDelivPathExists(p.log) {
				t.Fatalf("expected no skopeo log")
			}
			if imgDelivPathExists(p.curlLog) {
				t.Fatalf("expected no curl log")
			}
		})
	}
}

// 43. test_survey_writes_large_output_arrays (Heavy, 3i)
func TestHeavySurveyWritesLargeOutputArrays(t *testing.T) {
	t.Parallel()
	for _, array := range []string{"restores", "records", "words"} {
		t.Run(array, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			var img imgDelivImage
			if array == "records" {
				img = imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, nil)
			} else {
				img = imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("one")})
			}
			expected := make([]map[string]any, 0, 512)
			for n := range 512 {
				var tag string
				if array == "records" {
					tag = fmt.Sprintf("%040x.delivery", n)
				} else {
					tag = fmt.Sprintf("%03d%s", n, strings.Repeat("t", 125))
				}
				host := "ghcr.io"
				if array == "records" {
					host = imgDelivHarbor
				}
				root := p.seed(host, tag, img, false)
				if array == "restores" {
					p.seed(imgDelivHarbor, tag, img, true)
				}
				if array == "words" {
					expected = append(expected, map[string]any{
						"kind": "held",
						"set":  fmt.Sprintf("%s:%s", imgDelivName, tag),
						"text": fmt.Sprintf("%s:%s is %s in the mirror and Harbor does not list it: held, nothing written; an operator restores it into Harbor, because the mirror may hold the last copy",
							imgDelivHarborImage, tag, root),
					})
				} else {
					entry := map[string]any{
						"name":   imgDelivName,
						"digest": root,
						"layout": filepath.Join(p.work, "survey", "pull", imgDelivName, tag),
					}
					if array == "records" {
						entry["commit"] = tag[:40]
					} else {
						entry["tag"] = tag
					}
					expected = append(expected, entry)
				}
			}
			if len(imgDelivCompactJSONBytes(t, expected)) <= 131072 {
				t.Fatalf("expected payload > 131072 bytes")
			}
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			imgDelivAssertJSONEqual(t, survey[array], expected)
			if len(imgDelivCompactJSONBytes(t, survey[array])) <= 131072 {
				t.Fatalf("actual payload <= 131072 bytes")
			}
			for _, other := range []string{"restores", "records", "words"} {
				if other != array {
					imgDelivAssertJSONEqual(t, survey[other], []any{})
				}
			}
		})
	}
}

// 50. test_survey_reads_a_generic_configuration_before_copy (Heavy, 4i)
func TestHeavySurveyReadsAGenericConfigurationBeforeCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range imgDelivGenericConfigs(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			root := p.seed(imgDelivHarbor, "latest", tc.image, true)
			p.seed("ghcr.io", "latest", tc.image, false)
			cfgDigest := imgDelivParseJSONMap(t, tc.image.manifest)["config"].(map[string]any)["digest"].(string)
			config := tc.image.blobs[cfgDigest]
			if tc.name == "a repeated key" {
				if bytes.Count(config, []byte(`"config"`)) != 2 {
					t.Fatalf("expected 2 occurrences of \"config\" in %s", string(config))
				}
				var parsed map[string]any
				if err := json.Unmarshal(config, &parsed); err != nil {
					t.Fatalf("unmarshal config: %v", err)
				}
				imgDelivAssertJSONEqual(t, parsed["config"], map[string]any{"User": "1002"})
				if !bytes.Contains(config, []byte(`"User":"0"`)) || !bytes.Contains(config, []byte(`"org.opencontainers.image.source"`)) {
					t.Fatalf("missing expected earlier config bytes in %s", string(config))
				}
			}
			if tc.fault == "" {
				if !bytes.Contains(config, []byte("1e2")) {
					t.Fatalf("expected 1e2 in config")
				}
				rewritten := infratest.TryCmd(t, infratest.CmdOptions{StdinBytes: config}, "jq", "-c", ".")
				if rewritten.ExitCode != 0 {
					t.Fatalf("jq failed: %s", rewritten.Stderr)
				}
				if strings.Contains(rewritten.Stdout, "1e2") {
					t.Fatalf("expected jq to rewrite 1e2: %s", rewritten.Stdout)
				}
				if imgDelivParseJSONMap(t, []byte(rewritten.Stdout))["number"] != float64(100) {
					t.Fatalf("expected number 100 in %s", rewritten.Stdout)
				}
			}
			res := p.survey(nil)
			if res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			calls := p.calls()
			if tc.fault == "" {
				imgDelivAssertJSONEqual(t, survey["restores"], []any{
					map[string]any{
						"name":   imgDelivName,
						"tag":    "latest",
						"digest": root,
						"layout": filepath.Join(p.work, "survey", "pull", imgDelivName, "latest"),
					},
				})
				imgDelivAssertJSONEqual(t, survey["words"], []any{})
				var configReads, copies []int
				for i, c := range calls {
					if slices.Contains(c, "--config") {
						configReads = append(configReads, i)
					}
					if c[0] == "copy" {
						copies = append(copies, i)
					}
				}
				if len(configReads) != 1 || len(copies) == 0 || configReads[0] >= copies[0] {
					t.Fatalf("expected config read before copy, configReads=%v copies=%v", configReads, copies)
				}
			} else {
				imgDelivAssertJSONEqual(t, survey["restores"], []any{})
				imgDelivAssertJSONEqual(t, survey["words"], []any{
					map[string]any{
						"kind": "refused",
						"set":  imgDelivName + ":latest",
						"text": fmt.Sprintf("%s:latest: %s, outside the bounds a restore may copy: refused", imgDelivMirrorImage, tc.fault),
					},
				})
				for _, c := range calls {
					if c[0] == "copy" {
						t.Fatalf("unexpected copy call: %v", c)
					}
				}
			}
		})
	}
}

// 51. test_survey_refuses_a_repeated_key_in_the_copied_index (Heavy, 1i)
func TestHeavySurveyRefusesARepeatedKeyInTheCopiedIndex(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("copied")})
	p.seed(imgDelivHarbor, imgDelivC1, img, true)
	p.seed("ghcr.io", imgDelivC1, img, false)
	infratest.WriteFile(t, filepath.Join(p.registries, "copy-index-prefix"), []byte(`{"schemaVersion":2,`), 0o644)
	res := p.survey(nil)
	if res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	survey := p.document("survey")
	imgDelivAssertJSONEqual(t, survey["restores"], []any{})
	imgDelivAssertJSONEqual(t, survey["words"], []any{
		map[string]any{
			"kind": "refused",
			"set":  imgDelivBuilder + "@" + imgDelivC1,
			"text": fmt.Sprintf("%s:%s: index.json is not one JSON object, outside the bounds a restore may copy: refused", imgDelivMirrorImage, imgDelivC1),
		},
	})
}
