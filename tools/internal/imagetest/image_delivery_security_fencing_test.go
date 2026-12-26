package imagetest_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// 102. test_a_first_delivery_creates_an_absent_repository (Heavy, 3i)
func TestHeavyAFirstDeliveryCreatesAnAbsentRepository(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{"harbor", "mirror", "both"} {
		t.Run(absent, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			gh := imgDelivNewGitHub(t)
			for _, pair := range []struct{ side, host, repo string }{
				{"harbor", imgDelivHarbor, imgDelivProject + "/" + imgDelivName},
				{"mirror", "ghcr.io", "keroack/" + imgDelivProject + "/" + imgDelivName},
			} {
				if absent != pair.side && absent != "both" {
					dir := filepath.Join(p.registries, pair.host, "tags", strings.ReplaceAll(pair.repo, "/", "%2F"))
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", dir, err)
					}
				}
			}
			imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
			bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
			imgDelivAssertJSONEqual(t, p.imported()["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
			res, doc := p.mirrored()
			if res.ExitCode != 0 {
				t.Fatalf("mirror failed: %s", res.Stderr)
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
			m0Digest := bound["members"].([]any)[0].(map[string]any)["digest"].(string)
			recDigest := bound["record"].(map[string]any)["digest"].(string)
			wantDeliv := []string{fmt.Sprintf("%s@%s: delivered, %s@%s and its record %s at both registries",
				imgDelivBuilder, imgDelivC3, imgDelivHarborImage, m0Digest, recDigest)}
			if !slices.Equal(imgDelivWords(doc, "delivered"), wantDeliv) {
				t.Fatalf("delivered = %v, want %v", imgDelivWords(doc, "delivered"), wantDeliv)
			}
			wantStdout := fmt.Sprintf("delivery of %s: 1 delivered, 0 refused, 0 held, 0 stale\n", imgDelivProject)
			if res.Stdout != wantStdout {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantStdout)
			}
			for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
				if got, _ := p.tag(host, imgDelivC3); got != m0Digest {
					t.Fatalf("%s C3 mismatch", host)
				}
				if got, _ := p.tag(host, imgDelivC3+".delivery"); got != recDigest {
					t.Fatalf("%s C3.delivery mismatch", host)
				}
			}
		})
	}
}

// 103. test_survey_sets_aside_authorization_words_in_an_absent_name (Heavy, 6i)
func TestHeavySurveySetsAsideAuthorizationWordsInAnAbsentName(t *testing.T) {
	t.Parallel()
	for _, word := range imgDelivDenialWords {
		for _, side := range []string{"harbor", "mirror"} {
			t.Run(word+"/"+side, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				name := word + "-api"
				p.writeTable(imgDelivTableOpts{names: []string{name}})
				otherHost, otherPath := imgDelivHarbor, imgDelivProject+"/"+name
				if side == "harbor" {
					otherHost, otherPath = "ghcr.io", "keroack/"+imgDelivProject+"/"+name
				}
				dir := filepath.Join(p.registries, otherHost, "tags", strings.ReplaceAll(otherPath, "/", "%2F"))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", dir, err)
				}
				res := p.survey(nil)
				if res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				imgDelivAssertJSONEqual(t, p.document("survey")["repositories"], map[string]any{
					name: map[string]any{"harbor": map[string]any{}, "mirror": map[string]any{}},
				})
				if len(p.writes(0)) != 0 {
					t.Fatalf("expected no writes")
				}
			})
		}
	}
}

// 104. test_survey_sets_aside_authorization_words_in_an_absent_project_or_owner (Heavy, 6i)
func TestHeavySurveySetsAsideAuthorizationWordsInAnAbsentProjectOrOwner(t *testing.T) {
	t.Parallel()
	for _, word := range imgDelivDenialWords {
		for _, component := range []string{"project", "owner"} {
			t.Run(word+"/"+component, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				orig, repl := " "+imgDelivProject+"\n", " "+word+"\n"
				if component == "owner" {
					orig, repl = fmt.Sprintf("mirror %s ", imgDelivMirror), fmt.Sprintf("mirror ghcr.io/%s ", word)
				}
				infratest.WriteText(t, p.table, strings.ReplaceAll(infratest.ReadText(t, p.table), orig, repl))
				res := p.survey(nil)
				if res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				imgDelivAssertJSONEqual(t, p.document("survey")["repositories"], map[string]any{
					imgDelivName: map[string]any{"harbor": map[string]any{}, "mirror": map[string]any{}},
				})
				if len(p.writes(0)) != 0 {
					t.Fatalf("expected no writes")
				}
			})
		}
	}
}

// 105. test_first_delivery_sets_aside_authorization_words_in_an_absent_name (Heavy, 6i)
func TestHeavyFirstDeliverySetsAsideAuthorizationWordsInAnAbsentName(t *testing.T) {
	t.Parallel()
	for _, word := range imgDelivDenialWords {
		name := word + "-api"
		for _, side := range []string{"harbor", "mirror"} {
			t.Run(name+"/"+side, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				namedImport := imgDelivNamedImport(t, p, gh, name)
				m0 := namedImport["members"].([]any)[0].(map[string]any)
				rec := namedImport["record"].(map[string]any)
				if side == "mirror" {
					p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, m0["layout"].(string)), false, name)
					p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivLayoutImage(t, rec["layout"].(string)), false, name)
				}
				imgDelivAssertJSONEqual(t, p.imported()["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
				res, doc := p.mirrored()
				if res.ExitCode != 0 {
					t.Fatalf("mirror failed: %s", res.Stderr)
				}
				imgDelivAssertJSONEqual(t, doc["delivered"], []string{imgDelivBuilder + "@" + imgDelivC3})
				for _, host := range []string{imgDelivHarbor, "ghcr.io"} {
					if got, _ := p.tag(host, imgDelivC3, name); got != m0["digest"] {
						t.Fatalf("%s C3 tag mismatch", host)
					}
					if got, _ := p.tag(host, imgDelivC3+".delivery", name); got != rec["digest"] {
						t.Fatalf("%s C3.delivery tag mismatch", host)
					}
				}
			})
		}
	}
}

// 106. test_mirror_sets_aside_authorization_words_in_a_harbor_tag (Heavy, 1i)
func TestHeavyMirrorSetsAsideAuthorizationWordsInAHarborTag(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	gh := imgDelivNewGitHub(t)
	root := p.seed(imgDelivHarbor, "Denied-1", imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic")}), false)
	imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "").serve(imgDelivC3)
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	p.fetched(gh)
	p.imported()
	res, doc := p.mirrored()
	if res.ExitCode != 0 {
		t.Fatalf("mirror failed: %s", res.Stderr)
	}
	if got, _ := p.tag(imgDelivHarbor, "Denied-1"); got != root {
		t.Fatalf("harbor tag mismatch")
	}
	if got, _ := p.tag("ghcr.io", "Denied-1"); got != root {
		t.Fatalf("mirror tag mismatch")
	}
	imgDelivAssertJSONEqual(t, doc["words"], []any{})
}

// 107. test_a_named_tag_list_keeps_authorization_refusals (Heavy, 10i)
func TestHeavyANamedTagListKeepsAuthorizationRefusals(t *testing.T) {
	t.Parallel()
	refusals := imgDelivReferenceRefusals()
	for i, rr := range refusals {
		for _, side := range []string{"harbor", "mirror"} {
			t.Run(fmt.Sprintf("%02d_%s_%s", i, rr.name, side), func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				p.writeTable(imgDelivTableOpts{names: []string{rr.name}})
				for _, pair := range []struct{ host, repo string }{
					{imgDelivHarbor, imgDelivProject + "/" + rr.name},
					{"ghcr.io", "keroack/" + imgDelivProject + "/" + rr.name},
				} {
					dir := filepath.Join(p.registries, pair.host, "tags", strings.ReplaceAll(pair.repo, "/", "%2F"))
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", dir, err)
					}
				}
				host, path := imgDelivHarbor, imgDelivProject+"/"+rr.name
				if side == "mirror" {
					host, path = "ghcr.io", "keroack/"+imgDelivProject+"/"+rr.name
				}
				r := strings.NewReplacer("{path}", path, "{tag}", imgDelivC3)
				message := "Error listing repository tags: fetching tags list: " + r.Replace(rr.refusal)
				p.skopeoControl(map[string]any{"fail": fmt.Sprintf("list-tags:%s:%s", host, message)})
				res := p.survey(nil)
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				if !strings.Contains(res.Stderr, message) {
					t.Fatalf("expected %q in stderr, got:\n%s", message, res.Stderr)
				}
				if imgDelivPathExists(filepath.Join(p.work, "survey.json")) {
					t.Fatalf("expected no survey.json")
				}
				if len(p.writes(0)) != 0 {
					t.Fatalf("expected no writes")
				}
			})
		}
	}
}

// 108. test_a_named_tag_read_keeps_authorization_refusals (Heavy, 10i)
func TestHeavyANamedTagReadKeepsAuthorizationRefusals(t *testing.T) {
	t.Parallel()
	refusals := imgDelivReferenceRefusals()
	for i, rr := range refusals {
		for _, side := range []string{"harbor", "mirror"} {
			t.Run(fmt.Sprintf("%02d_%s_%s", i, rr.name, side), func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				namedImport := imgDelivNamedImport(t, p, gh, rr.name)
				if side == "mirror" {
					m0 := namedImport["members"].([]any)[0].(map[string]any)
					rec := namedImport["record"].(map[string]any)
					p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, m0["layout"].(string)), false, rr.name)
					p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivLayoutImage(t, rec["layout"].(string)), false, rr.name)
					imgDelivAssertJSONEqual(t, p.imported()["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
				}
				host, path := imgDelivHarbor, imgDelivProject+"/"+rr.name
				if side == "mirror" {
					host, path = "ghcr.io", "keroack/"+imgDelivProject+"/"+rr.name
				}
				r := strings.NewReplacer("{path}", path, "{tag}", imgDelivC3)
				p.skopeoControl(map[string]any{"fail": fmt.Sprintf("inspect:%s:%s", host, r.Replace(rr.refusal))})
				start := len(p.calls())
				var doc map[string]any
				if side == "harbor" {
					doc = p.imported()
					imgDelivAssertJSONEqual(t, doc["imported"], []any{})
				} else {
					var res infratest.CmdResult
					res, doc = p.mirrored()
					if res.ExitCode != 1 {
						t.Fatalf("expected exit 1, got %d", res.ExitCode)
					}
					imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
				}
				refused := imgDelivWords(doc, "refused")
				if len(refused) == 0 || !strings.Contains(refused[0], `msg="Error parsing image name`) {
					t.Fatalf("unexpected refused words: %v", refused)
				}
				if len(p.writes(start)) != 0 {
					t.Fatalf("expected no writes")
				}
			})
		}
	}
}

// 109. test_a_tag_read_keeps_other_failures_as_refusals (Heavy, 18i)
func TestHeavyATagReadKeepsOtherFailuresAsRefusals(t *testing.T) {
	t.Parallel()
	messages := append([]string{
		"fixture inspect refused",
		"404 page not found",
		"project rehearsal not found",
		"unauthorized: fixture not found",
		"unauthorized: username unknown",
	}, imgDelivAuthorizationRefusals...)
	for i, msg := range messages {
		for _, side := range []string{"harbor", "mirror"} {
			t.Run(fmt.Sprintf("%02d_%s_%s", i, side, msg), func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				gh := imgDelivNewGitHub(t)
				imgDelivPrepareImport(t, p, gh, imgDelivPrepareImportOpts{})
				if side == "mirror" {
					bound := p.document("fetch")["sets"].([]any)[0].(map[string]any)
					p.seed(imgDelivHarbor, imgDelivC3, imgDelivLayoutImage(t, bound["members"].([]any)[0].(map[string]any)["layout"].(string)), false)
					p.seed(imgDelivHarbor, imgDelivC3+".delivery", imgDelivLayoutImage(t, bound["record"].(map[string]any)["layout"].(string)), false)
					imgDelivAssertJSONEqual(t, p.imported()["imported"], []string{imgDelivBuilder + "@" + imgDelivC3})
				}
				image, host := imgDelivHarborImage, imgDelivHarbor
				if side == "mirror" {
					image, host = imgDelivMirrorImage, "ghcr.io"
				}
				p.skopeoControl(map[string]any{"fail": fmt.Sprintf("inspect:%s:%s", host, msg)})
				formatted := imgDelivFormatManifestFailure(fmt.Sprintf("docker://%s:%s", image, imgDelivC3), imgDelivC3, image, msg)
				start := len(p.calls())
				var res infratest.CmdResult
				var finalDoc map[string]any
				if side == "harbor" {
					doc := p.imported()
					want := []string{fmt.Sprintf("Harbor refused %s:%s (%s): the set is not imported", image, imgDelivC3, formatted)}
					if !slices.Equal(imgDelivWords(doc, "refused"), want) {
						t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
					}
					imgDelivAssertJSONEqual(t, doc["imported"], []any{})
					res, finalDoc = p.mirrored()
				} else {
					res, finalDoc = p.mirrored()
					want := []string{fmt.Sprintf("the mirror refused %s (%s): Harbor holds it, the set is not delivered", image, formatted)}
					if !slices.Equal(imgDelivWords(finalDoc, "refused"), want) {
						t.Fatalf("refused = %v, want %v", imgDelivWords(finalDoc, "refused"), want)
					}
				}
				if res.ExitCode != 1 {
					t.Fatalf("expected exit 1, got %d", res.ExitCode)
				}
				imgDelivAssertJSONEqual(t, finalDoc["delivered"], []any{})
				if len(p.writes(start)) != 0 {
					t.Fatalf("expected no writes")
				}
			})
		}
	}
}

// 110. test_a_step_refuses_a_fetch_binding_that_is_not_a_whole_set (Heavy, 40i)
func TestHeavyAStepRefusesAFetchBindingThatIsNotAWholeSet(t *testing.T) {
	t.Parallel()
	type wholeSetCase struct {
		name         string
		change       func(map[string]any) any
		reason       string
		attributable bool
	}
	incompleteMember := func(field string) func(map[string]any) any {
		return func(b map[string]any) any {
			ms := b["members"].([]map[string]any)
			m1 := imgDelivMapMerge(ms[1], map[string]any{field: ""})
			return imgDelivMapMerge(b, map[string]any{"members": []any{ms[0], m1}})
		}
	}
	incompleteRecord := func(field string, val any, missing bool) func(map[string]any) any {
		return func(b map[string]any) any {
			rec := imgDelivMapMerge(b["record"].(map[string]any), nil)
			if missing {
				delete(rec, field)
			} else {
				rec[field] = val
			}
			return imgDelivMapMerge(b, map[string]any{"record": rec})
		}
	}
	cases := []wholeSetCase{
		{"non-object", func(map[string]any) any { return []any{} }, "the binding is not an object", false},
		{"empty builder", func(b map[string]any) any { return imgDelivMapMerge(b, map[string]any{"builder": ""}) }, "builder is not a non-empty string", true},
		{"missing builder", func(b map[string]any) any {
			out := imgDelivMapMerge(b, nil)
			delete(out, "builder")
			return out
		}, "builder is not a non-empty string", true},
		{"unknown builder", func(b map[string]any) any { return imgDelivMapMerge(b, map[string]any{"builder": "unlisted/builder"}) }, "builder unlisted/builder owns no name of the table", true},
		{"short commit", func(b map[string]any) any {
			return imgDelivMapMerge(b, map[string]any{"commit": imgDelivC3[:len(imgDelivC3)-1]})
		}, "commit is not forty lowercase hex", false},
		{"record suffix", func(b map[string]any) any {
			return imgDelivMapMerge(b, map[string]any{"commit": imgDelivC3 + ".delivery"})
		}, "commit is not forty lowercase hex", false},
		{"empty members", func(b map[string]any) any { return imgDelivMapMerge(b, map[string]any{"members": []any{}}) }, "members is not a non-empty array", true},
		{"missing members", func(b map[string]any) any {
			out := imgDelivMapMerge(b, nil)
			delete(out, "members")
			return out
		}, "members is not a non-empty array", true},
		{"first member", func(b map[string]any) any {
			ms := b["members"].([]map[string]any)
			return imgDelivMapMerge(b, map[string]any{"members": []any{"broken", ms[1]}})
		}, "members[0] is not an object with non-empty name, digest and layout strings", true},
	}
	for _, field := range []string{"name", "digest", "layout"} {
		cases = append(cases, wholeSetCase{
			"later member " + field,
			incompleteMember(field),
			"members[1] is not an object with non-empty name, digest and layout strings",
			true,
		})
	}
	for _, field := range []string{"digest", "layout"} {
		cases = append(cases, wholeSetCase{
			"missing record " + field,
			incompleteRecord(field, nil, true),
			"record is not an object with non-empty digest and layout strings",
			true,
		})
	}
	cases = append(cases, wholeSetCase{
		"missing record",
		func(b map[string]any) any {
			out := imgDelivMapMerge(b, nil)
			delete(out, "record")
			return out
		},
		"record is not an object with non-empty digest and layout strings",
		true,
	})
	for _, field := range []string{"digest", "layout"} {
		for _, pair := range []struct {
			label string
			val   any
		}{{"", ""}, {"None", nil}} {
			cases = append(cases, wholeSetCase{
				fmt.Sprintf("record %s %s", field, pair.label),
				incompleteRecord(field, pair.val, false),
				"record is not an object with non-empty digest and layout strings",
				true,
			})
		}
	}
	cases = append(cases, wholeSetCase{
		"unattributable",
		func(b map[string]any) any {
			ms := b["members"].([]map[string]any)
			return imgDelivMapMerge(b, map[string]any{
				"builder": "",
				"members": []any{imgDelivMapMerge(ms[0], map[string]any{"name": "alien"})},
			})
		},
		"builder is not a non-empty string",
		false,
	})

	for _, tc := range cases {
		for _, step := range []string{"import", "mirror"} {
			t.Run(tc.name+"/"+step, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
				var members []map[string]any
				for _, name := range []string{imgDelivName, imgDelivWorker} {
					layout := filepath.Join(p.root, name)
					root := imgDelivWriteLayout(t, layout, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name)}))
					members = append(members, map[string]any{"name": name, "digest": root, "layout": layout})
				}
				recDir := filepath.Join(p.root, "record")
				bound := map[string]any{
					"builder": imgDelivBuilder,
					"commit":  imgDelivC3,
					"set":     "forged@identity",
					"members": members,
					"record": map[string]any{
						"digest": imgDelivWriteLayout(t, recDir, imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, nil)),
						"layout": recDir,
					},
				}
				malformed := tc.change(bound)
				harbor := map[string]map[string]any{imgDelivName: {}, imgDelivWorker: {}}
				if mMap, ok := malformed.(map[string]any); ok {
					commitStr, _ := mMap["commit"].(string)
					if rawMembers, ok := mMap["members"].([]map[string]any); ok {
						for _, m := range rawMembers {
							nm, _ := m["name"].(string)
							if nm == imgDelivName || nm == imgDelivWorker {
								harbor[nm] = map[string]any{commitStr: m["digest"]}
							}
						}
					} else if rawAny, ok := mMap["members"].([]any); ok {
						for _, item := range rawAny {
							if m, ok := item.(map[string]any); ok {
								nm, _ := m["name"].(string)
								if nm == imgDelivName || nm == imgDelivWorker {
									harbor[nm] = map[string]any{commitStr: m["digest"]}
								}
							}
						}
					}
				}
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
					harbor: harbor,
					mirror: map[string]map[string]any{imgDelivName: {}, imgDelivWorker: {}},
				})
				infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, map[string]any{
					"sets": []any{malformed}, "words": []any{},
				}), 0o644)
				if step == "mirror" {
					ident := "null@null"
					if mMap, ok := malformed.(map[string]any); ok {
						bVal, okB := mMap["builder"]
						if !okB || bVal == nil {
							bVal = "null"
						}
						cVal, okC := mMap["commit"]
						if !okC || cVal == nil {
							cVal = "null"
						}
						ident = fmt.Sprintf("%v@%v", bVal, cVal)
					}
					infratest.WriteFile(t, filepath.Join(p.work, "import.json"), imgDelivCompactJSONBytes(t, map[string]any{
						"mode": "pass", "imported": []string{ident, imgDelivBuilder + "@" + imgDelivC3}, "words": []any{},
					}), 0o644)
				}
				start := len(p.calls())
				var res infratest.CmdResult
				if step == "import" {
					res = p.importCmd(nil)
				} else {
					res = p.mirror(nil)
				}
				if !imgDelivPathExists(filepath.Join(p.work, step+".json")) {
					t.Fatalf("missing %s.json: %s", step, res.Stderr)
				}
				doc := p.document(step)
				identity := "fetch.json"
				if tc.attributable {
					identity = imgDelivBuilder + "@" + imgDelivC3
				}
				action := "mirrored"
				if step == "import" {
					action = "imported"
				}
				imgDelivAssertJSONEqual(t, doc["words"], []any{
					map[string]any{
						"kind": "refused",
						"set":  identity,
						"text": fmt.Sprintf("%s refused %s: its binding in fetch.json is not a whole set (%s): the set is not %s",
							step, identity, tc.reason, action),
					},
				})
				if len(p.calls()[start:]) != 0 {
					t.Fatalf("expected no skopeo calls, got %v", p.calls()[start:])
				}
				key := "delivered"
				wantExit := 1
				if step == "import" {
					key = "imported"
					wantExit = 0
				}
				imgDelivAssertJSONEqual(t, doc[key], []any{})
				if res.ExitCode != wantExit {
					t.Fatalf("exit code = %d, want %d: %s", res.ExitCode, wantExit, res.Stderr)
				}
			})
		}
	}
}

// 111. test_a_pass_destination_requires_its_builder (Heavy, 1i)
func TestHeavyAPassDestinationRequiresItsBuilder(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	full := infratest.ReadText(t, imgDelivDeliverPath(t))
	idx := strings.LastIndex(full, "\nmain \"$@\"")
	if idx < 0 {
		t.Fatalf("could not find main invocation in deliver.sh")
	}
	source := full[:idx]
	harness := filepath.Join(p.root, "destination.sh")
	infratest.WriteExecutable(t, harness, source+`
ARG[--table]="$1"
read_table "$1"
SET_ID=fetch.json
if destination_check pass core-service bad-commit "" bad-commit; then exit 0; fi
printf '%s\n' "$WORDS"
exit 19
`)
	res := infratest.TryCmd(t, infratest.CmdOptions{Dir: p.root}, harness, p.table)
	if res.ExitCode != 19 {
		t.Fatalf("expected exit 19, got %d: %s", res.ExitCode, res.Stderr)
	}
	doc := imgDelivParseJSONMap(t, []byte(`{"words":`+strings.TrimSpace(res.Stdout)+`}`))
	want := []string{fmt.Sprintf("import refused %s:bad-commit (core-service is not a name of an empty builder): the set is not imported", imgDelivHarborImage)}
	if !slices.Equal(imgDelivWords(doc, "refused"), want) {
		t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), want)
	}
}

// 112. test_restore_requires_every_records_members_before_any_record (Heavy, 12i)
func TestHeavyRestoreRequiresEveryRecordsMembersBeforeAnyRecord(t *testing.T) {
	t.Parallel()
	cases := []string{
		"absent", "pull refused", "outside", "other builder", "different", "lost",
		"unreadable", "missing images", "empty images", "bad member", "empty harbor", "empty digest",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			other, otherBuilder := "other-service", "keroack/other"
			p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
			infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("builder %s %s none workflow_dispatch %s\n", otherBuilder, imgDelivBuild, other))
			images := map[string]imgDelivImage{}
			roots := map[string]string{}
			for _, name := range []string{imgDelivName, imgDelivWorker, other} {
				img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name)})
				images[name] = img
				roots[name] = imgDelivDigest(img.manifest)
				if tc != "absent" || name != imgDelivWorker {
					p.seed("ghcr.io", imgDelivC3, img, false, name)
				}
			}
			members := []map[string]any{
				{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, imgDelivName, imgDelivC3), "digest": roots[imgDelivName]},
				{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3), "digest": roots[imgDelivWorker]},
			}
			doc := map[string]any{"builder": "forged/authority", "images": members}
			switch tc {
			case "outside", "other builder":
				target := "alien"
				if tc == "other builder" {
					target = other
				}
				members[1]["harbor"] = fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, target, imgDelivC3)
			case "missing images":
				delete(doc, "images")
			case "empty images":
				doc["images"] = []any{}
			case "bad member":
				doc["images"] = []any{"not a member"}
			case "empty harbor":
				members[1]["harbor"] = ""
			case "empty digest":
				members[1]["digest"] = ""
			}
			raw := imgDelivCompactJSONBytes(t, doc)
			if tc == "unreadable" {
				raw = append(raw, ' ')
			}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, raw}}, nil), false, name)
			}
			indepRecord := p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{
				imgDelivDelivery,
				imgDelivCompactJSONBytes(t, map[string]any{
					"images": []any{map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, other, imgDelivC3), "digest": roots[other]}},
				}),
			}}, nil), false, other)
			p.freshPass()
			if tc == "pull refused" {
				p.skopeoControl(map[string]any{"copy_failure_destination": fmt.Sprintf("oci:%s/survey/pull/%s/%s", p.work, imgDelivWorker, imgDelivC3)})
			}
			if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			switch tc {
			case "different":
				p.seed(imgDelivHarbor, imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("wrong")}), false, imgDelivWorker)
			case "lost":
				p.seed(imgDelivHarbor, imgDelivC3, images[imgDelivWorker], true, imgDelivWorker)
				p.skopeoControl(map[string]any{"copy_failure_destination": fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3)})
			}
			start := len(p.calls())
			res := p.importCmd(nil, "--restore")
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			prefix := fmt.Sprintf("%s:%s.delivery: ", imgDelivHarborImage, imgDelivC3)
			var finding string
			switch tc {
			case "unreadable":
				finding = "its record is unreadable"
			case "missing images", "empty images", "bad member", "empty harbor", "empty digest":
				finding = "its record has no non-empty images array of members with harbor and digest"
			case "outside", "other builder":
				finding = fmt.Sprintf("its record names %s, which is not a member of %s@%s in the table", members[1]["harbor"], imgDelivBuilder, imgDelivC3)
			default:
				finding = fmt.Sprintf("its record names %s/%s/%s@%s, which Harbor does not serve at %s/%s/%s:%s after this restore",
					imgDelivHarbor, imgDelivProject, imgDelivWorker, roots[imgDelivWorker], imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3)
			}
			wantWord := map[string]any{"kind": "refused", "set": imgDelivBuilder + "@" + imgDelivC3, "text": prefix + finding + ": the record is not restored"}
			found := false
			for _, item := range p.document("import")["words"].([]any) {
				m := item.(map[string]any)
				if m["kind"] == wantWord["kind"] && m["set"] == wantWord["set"] && m["text"] == wantWord["text"] {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected %v in import words %v", wantWord, p.document("import")["words"])
			}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", name); ok {
					t.Fatalf("expected no .delivery tag for %s", name)
				}
			}
			if got, _ := p.tag(imgDelivHarbor, imgDelivC3+".delivery", other); got != indepRecord {
				t.Fatalf("other record = %q, want %q", got, indepRecord)
			}
			for _, c := range p.writes(start) {
				dest := c[len(c)-1]
				if dest == fmt.Sprintf("docker://%s/%s/%s:%s.delivery", imgDelivHarbor, imgDelivProject, imgDelivName, imgDelivC3) ||
					dest == fmt.Sprintf("docker://%s/%s/%s:%s.delivery", imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3) {
					t.Fatalf("unexpected record write: %v", c)
				}
			}
			if tc == "outside" || tc == "other builder" {
				var inspections []string
				for _, c := range p.calls()[start:] {
					if c[0] == "inspect" {
						inspections = append(inspections, c[len(c)-1])
					}
				}
				cntName, cntOther := 0, 0
				for _, ins := range inspections {
					if ins == fmt.Sprintf("docker://%s:%s", imgDelivHarborImage, imgDelivC3) {
						cntName++
					}
					if ins == fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, other, imgDelivC3) {
						cntOther++
					}
					if strings.Contains(ins, "/alien:") {
						t.Fatalf("unexpected alien inspect: %s", ins)
					}
				}
				if cntName != 2 || cntOther != 3 {
					t.Fatalf("inspect counts name=%d other=%d, want 2/3 (%v)", cntName, cntOther, inspections)
				}
			}
		})
	}
}

// 113. test_restore_validates_all_records_before_writing_any_of_the_set (Heavy, 2i)
func TestHeavyRestoreValidatesAllRecordsBeforeWritingAnyOfTheSet(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("%v", reverse), func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
			roots := map[string]string{}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				roots[name] = p.seed("ghcr.io", imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name)}), false, name)
			}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				dig := imgDelivAnother
				if name == imgDelivName {
					dig = roots[name]
				}
				doc := map[string]any{"images": []any{map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, name, imgDelivC3), "digest": dig}}}
				p.seed("ghcr.io", imgDelivC3+".delivery", imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, imgDelivCompactJSONBytes(t, doc)}}, nil), false, name)
			}
			p.freshPass()
			if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
				t.Fatalf("survey failed: %s", res.Stderr)
			}
			survey := p.document("survey")
			var commits, records []any
			for _, item := range survey["restores"].([]any) {
				if strings.HasSuffix(item.(map[string]any)["tag"].(string), ".delivery") {
					records = append(records, item)
				} else {
					commits = append(commits, item)
				}
			}
			if reverse {
				slices.Reverse(records)
			}
			survey["restores"] = append(commits, records...)
			infratest.WriteFile(t, filepath.Join(p.work, "survey.json"), imgDelivCompactJSONBytes(t, survey), 0o644)
			start := len(p.calls())
			res := p.importCmd(nil, "--restore")
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
			found := false
			for _, item := range p.document("import")["words"].([]any) {
				m := item.(map[string]any)
				if m["kind"] == "refused" && m["set"] == imgDelivBuilder+"@"+imgDelivC3 && strings.Contains(m["text"].(string), "after this restore: the record is not restored") {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected restore refusal word")
			}
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", name); ok {
					t.Fatalf("expected no .delivery tag for %s", name)
				}
			}
			for _, c := range p.writes(start) {
				if strings.HasSuffix(c[len(c)-1], ".delivery") {
					t.Fatalf("unexpected .delivery write: %v", c)
				}
			}
		})
	}
}

// 114. test_a_refused_binding_fences_its_set (Heavy, 6i)
func TestHeavyARefusedBindingFencesItsSet(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"malformed only", "valid first", "malformed first"} {
		for _, step := range []string{"import", "mirror"} {
			t.Run(order+"/"+step, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				var bindings []map[string]any
				for _, commit := range []string{imgDelivC3, imgDelivC2} {
					img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(commit)})
					layout := filepath.Join(p.root, commit)
					root := imgDelivWriteLayout(t, layout, img)
					recDir := filepath.Join(p.root, commit+".record")
					binding := map[string]any{
						"builder": imgDelivBuilder,
						"commit":  commit,
						"set":     "forged@identity",
						"run":     103,
						"members": []any{map[string]any{"name": imgDelivName, "digest": root, "layout": layout}},
						"record": map[string]any{
							"digest": imgDelivWriteLayout(t, recDir, imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, []byte("{}")}}, nil)),
							"layout": recDir,
						},
					}
					bindings = append(bindings, binding)
					if step == "mirror" || commit == imgDelivC3 {
						p.seed(imgDelivHarbor, commit, img, step == "import")
					}
					if step == "mirror" {
						p.seed(imgDelivHarbor, commit+".delivery", imgDelivLayoutImage(t, recDir), false)
					}
				}
				valid, independent := bindings[0], bindings[1]
				malformed := imgDelivMapMerge(valid, map[string]any{"members": []any{}})
				var entries []any
				switch order {
				case "malformed only":
					entries = []any{malformed}
				case "valid first":
					entries = []any{valid, malformed}
				case "malformed first":
					entries = []any{malformed, valid}
				}
				fencedDigest := valid["members"].([]any)[0].(map[string]any)["digest"].(string)
				imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
					harbor: map[string]map[string]any{imgDelivName: {imgDelivC3: fencedDigest}},
					mirror: map[string]map[string]any{imgDelivName: {}},
				})
				survey := p.document("survey")
				if step == "import" {
					survey["repositories"].(map[string]any)[imgDelivName].(map[string]any)["harbor"].(map[string]any)[imgDelivC3] = nil
					survey["restores"] = []any{imgDelivMapMerge(valid["members"].([]any)[0].(map[string]any), map[string]any{"tag": imgDelivC3})}
				}
				infratest.WriteFile(t, filepath.Join(p.work, "survey.json"), imgDelivCompactJSONBytes(t, survey), 0o644)
				infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, map[string]any{
					"sets": append(entries, independent), "words": []any{},
				}), 0o644)
				if step == "mirror" {
					infratest.WriteFile(t, filepath.Join(p.work, "import.json"), imgDelivCompactJSONBytes(t, map[string]any{
						"mode": "pass", "imported": []string{imgDelivBuilder + "@" + imgDelivC3, imgDelivBuilder + "@" + imgDelivC2}, "words": []any{},
					}), 0o644)
				}
				start := len(p.calls())
				var res infratest.CmdResult
				if step == "import" {
					res = p.importCmd(nil)
				} else {
					res = p.mirror(nil)
				}
				doc := p.document(step)
				for _, c := range p.calls()[start:] {
					for _, a := range c {
						if strings.Contains(a, imgDelivC3) || strings.Contains(a, fencedDigest) {
							t.Fatalf("a refused set reached registry work: %v", c)
						}
					}
				}
				key := "delivered"
				wantExit := 1
				if step == "import" {
					key = "imported"
					wantExit = 0
				}
				imgDelivAssertJSONEqual(t, doc[key], []string{imgDelivBuilder + "@" + imgDelivC2})
				wantRefused := []string{fmt.Sprintf("%s refused %s@%s: its binding in fetch.json is not a whole set (members is not a non-empty array): the set is not %sed",
					step, imgDelivBuilder, imgDelivC3, step)}
				if !slices.Equal(imgDelivWords(doc, "refused"), wantRefused) {
					t.Fatalf("refused = %v, want %v", imgDelivWords(doc, "refused"), wantRefused)
				}
				if len(imgDelivWords(doc, "held")) != 0 {
					t.Fatalf("unexpected held words: %v", imgDelivWords(doc, "held"))
				}
				for _, item := range doc["words"].([]any) {
					k := item.(map[string]any)["kind"].(string)
					if k != "refused" && k != "delivered" {
						t.Fatalf("unexpected word kind %q", k)
					}
				}
				if res.ExitCode != wantExit {
					t.Fatalf("exit = %d, want %d: %s", res.ExitCode, wantExit, res.Stderr)
				}
			})
		}
	}
}

// 115. test_a_refused_binding_claims_only_its_builders_names (Heavy, 7i)
func TestHeavyARefusedBindingClaimsOnlyItsBuildersNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id      string
		builder any
	}{
		{"builder", imgDelivBuilder},
		{"unknown", "keroack/unknown"},
		{"empty", ""},
		{"null", nil},
		{"int", 7},
		{"array", []any{}},
		{"object", map[string]any{}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			p := imgDelivNewPublisher(t)
			lines := append(p.tableLines(imgDelivTableOpts{}), fmt.Sprintf("builder keroack/other %s none workflow_dispatch %s", imgDelivBuild, imgDelivWorker))
			infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
			digests := map[string]string{}
			harbor := map[string]map[string]any{}
			var members []map[string]any
			for _, name := range []string{imgDelivName, imgDelivWorker} {
				digests[name] = p.seed(imgDelivHarbor, imgDelivC3, imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name)}), false, name)
				harbor[name] = map[string]any{imgDelivC3: digests[name]}
				members = append(members, map[string]any{"name": name})
			}
			imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{
				harbor: harbor,
				mirror: map[string]map[string]any{imgDelivName: {}, imgDelivWorker: {}},
			})
			infratest.WriteFile(t, filepath.Join(p.work, "fetch.json"), imgDelivCompactJSONBytes(t, map[string]any{
				"sets": []any{map[string]any{"builder": tc.builder, "commit": imgDelivC3, "members": members}}, "words": []any{},
			}), 0o644)
			infratest.WriteFile(t, filepath.Join(p.work, "import.json"), imgDelivCompactJSONBytes(t, map[string]any{
				"mode": "pass", "imported": []any{}, "words": []any{},
			}), 0o644)
			res := p.mirror(nil)
			if got, _ := p.tag("ghcr.io", imgDelivC3, imgDelivWorker); got != digests[imgDelivWorker] {
				t.Fatalf("worker mirror tag = %q, want %q", got, digests[imgDelivWorker])
			}
			expected := []string{imgDelivName, imgDelivWorker}
			if tc.builder == imgDelivBuilder {
				expected = []string{imgDelivWorker}
			}
			gotDests := map[string]bool{}
			for _, c := range p.writes(0) {
				gotDests[c[len(c)-1]] = true
			}
			wantDests := map[string]bool{}
			for _, n := range expected {
				wantDests[fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivMirror, imgDelivProject, n, imgDelivC3)] = true
			}
			if len(gotDests) != len(wantDests) {
				t.Fatalf("writes = %v, want %v", gotDests, wantDests)
			}
			for k := range wantDests {
				if !gotDests[k] {
					t.Fatalf("missing write %s in %v", k, gotDests)
				}
			}
			for name, root := range digests {
				if got, _ := p.tag(imgDelivHarbor, imgDelivC3, name); got != root {
					t.Fatalf("harbor %s tag changed", name)
				}
			}
			if tc.builder == imgDelivBuilder {
				if _, ok := p.tag("ghcr.io", imgDelivC3, imgDelivName); ok {
					t.Fatalf("fenced name reached mirror")
				}
				for _, c := range p.calls() {
					for _, a := range c {
						if strings.Contains(a, fmt.Sprintf("/%s/%s", imgDelivProject, imgDelivName)) {
							t.Fatalf("fenced builder reached registry work: %v", c)
						}
					}
				}
			}
			doc := p.document("mirror")
			if len(imgDelivWords(doc, "refused")) != 1 {
				t.Fatalf("expected 1 refused word, got %v", imgDelivWords(doc, "refused"))
			}
			if len(imgDelivWords(doc, "held")) != 0 {
				t.Fatalf("expected no held words")
			}
			imgDelivAssertJSONEqual(t, doc["delivered"], []any{})
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
			}
		})
	}
}

// 116. test_a_step_requires_whole_predecessor_documents (Heavy, 65i)
func TestHeavyAStepRequiresWholePredecessorDocuments(t *testing.T) {
	t.Parallel()
	type predSpec struct {
		step, mode, predecessor, field string
	}
	specs := []predSpec{
		{"fetch", "pass", "survey", "words"},
		{"fetch", "pass", "survey", "records"},
		{"fetch", "pass", "survey", "restores"},
		{"import", "pass", "survey", "words"},
		{"import", "pass", "survey", "restores"},
		{"import", "pass", "fetch", "words"},
		{"import", "pass", "fetch", "sets"},
		{"import", "restore", "survey", "words"},
		{"import", "restore", "survey", "restores"},
		{"mirror", "pass", "survey", "words"},
		{"mirror", "pass", "fetch", "words"},
		{"mirror", "pass", "fetch", "sets"},
		{"mirror", "pass", "import", "words"},
		{"mirror", "pass", "import", "imported"},
	}
	faults := []string{"missing", "null", "string", "object", "multiple"}
	for _, fault := range faults {
		for _, sp := range specs {
			t.Run(fmt.Sprintf("%s/%s-%s-%s-%s", fault, sp.step, sp.mode, sp.predecessor, sp.field), func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				docs := map[string]map[string]any{
					"survey": {"mode": sp.mode, "words": []any{}, "records": []any{}, "restores": []any{}, "repositories": map[string]any{}},
					"fetch":  {"words": []any{}, "sets": []any{}},
					"import": {"mode": "pass", "words": []any{}, "imported": []any{}},
				}
				switch fault {
				case "missing":
					delete(docs[sp.predecessor], sp.field)
				case "null":
					docs[sp.predecessor][sp.field] = nil
				case "string":
					docs[sp.predecessor][sp.field] = "empty"
				case "object":
					docs[sp.predecessor][sp.field] = map[string]any{}
				}
				for name, doc := range docs {
					if name == sp.step || (sp.mode == "restore" && name != "survey") {
						continue
					}
					raw := imgDelivCompactJSONBytes(t, doc)
					if name == sp.predecessor && fault == "multiple" {
						raw = append(slices.Clone(raw), raw...)
					}
					infratest.WriteFile(t, filepath.Join(p.work, name+".json"), raw, 0o644)
				}
				partial := filepath.Join(p.work, sp.step)
				if err := os.MkdirAll(partial, 0o755); err != nil {
					t.Fatalf("mkdir partial: %v", err)
				}
				marker := filepath.Join(partial, "preserved")
				infratest.WriteText(t, marker, "partial step evidence")
				var res infratest.CmdResult
				switch sp.step {
				case "fetch":
					res = p.fetch("http://127.0.0.1:9", nil)
				case "import":
					if sp.mode == "restore" {
						res = p.importCmd(nil, "--restore")
					} else {
						res = p.importCmd(nil)
					}
				default:
					res = p.mirror(nil)
				}
				if res.ExitCode == 0 {
					t.Fatalf("expected non-zero exit: %s", res.Stderr)
				}
				want := fmt.Sprintf("%s needs %s.json from %s, which has not run in %s: nothing read", sp.step, sp.predecessor, sp.predecessor, p.work)
				if !strings.Contains(res.Stderr, want) {
					t.Fatalf("expected %q in stderr, got:\n%s", want, res.Stderr)
				}
				if imgDelivPathExists(filepath.Join(p.work, sp.step+".json")) {
					t.Fatalf("expected no %s.json", sp.step)
				}
				if len(p.calls()) != 0 {
					t.Fatalf("expected no skopeo calls")
				}
				if imgDelivPathExists(p.curlLog) {
					t.Fatalf("expected no curl calls")
				}
				if infratest.ReadText(t, marker) != "partial step evidence" {
					t.Fatalf("partial marker disturbed")
				}
			})
		}
	}
}

// 117. test_restore_requires_pullable_members (Heavy, 1i)
func TestHeavyRestoreRequiresPullableMembers(t *testing.T) {
	t.Parallel()
	p := imgDelivNewPublisher(t)
	other, otherBuilder := "other-service", "keroack/other"
	p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
	infratest.WriteText(t, p.table, infratest.ReadText(t, p.table)+fmt.Sprintf("builder %s %s none workflow_dispatch %s\n", otherBuilder, imgDelivBuild, other))
	images := map[string]imgDelivImage{}
	roots := map[string]string{}
	records := map[string]string{}
	for _, name := range []string{imgDelivName, imgDelivWorker, other} {
		img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(name)})
		images[name] = img
		roots[name] = p.seed("ghcr.io", imgDelivC3, img, false, name)
		p.seed(imgDelivHarbor, imgDelivC3, img, false, name)
	}
	for _, name := range []string{imgDelivName, imgDelivWorker, other} {
		memberNames := []string{imgDelivName, imgDelivWorker}
		if name == other {
			memberNames = []string{other}
		}
		var imgs []map[string]any
		for _, m := range memberNames {
			imgs = append(imgs, map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, m, imgDelivC3), "digest": roots[m]})
		}
		rec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, imgDelivCompactJSONBytes(t, map[string]any{"images": imgs})}}, nil)
		records[name] = p.seed("ghcr.io", imgDelivC3+".delivery", rec, false, name)
	}
	layer := imgDelivParseJSONMap(t, images[imgDelivWorker].manifest)["layers"].([]any)[0].(map[string]any)["digest"].(string)
	lostDir := filepath.Join(p.registries, imgDelivHarbor, "lost")
	if err := os.MkdirAll(lostDir, 0o755); err != nil {
		t.Fatalf("mkdir lost: %v", err)
	}
	infratest.WriteText(t, filepath.Join(lostDir, strings.TrimPrefix(layer, "sha256:")), "")
	if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	start := len(p.calls())
	res := p.importCmd(nil, "--restore")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
	}
	var expected []string
	for _, name := range []string{imgDelivName, imgDelivWorker} {
		expected = append(expected, fmt.Sprintf("%s/%s/%s:%s.delivery: its record names %s/%s/%s@%s, whose manifest Harbor serves and which an anonymous reader cannot pull (Error copying blob %s: blob unknown to registry): the record is not restored; an operator removes %s/%s/%s:%s before restoring again",
			imgDelivHarbor, imgDelivProject, name, imgDelivC3, imgDelivHarbor, imgDelivProject, imgDelivWorker, roots[imgDelivWorker], layer, imgDelivHarbor, imgDelivProject, imgDelivWorker, imgDelivC3))
	}
	doc := p.document("import")
	if !slices.Equal(imgDelivWords(doc, "refused"), expected) {
		t.Fatalf("refused:\ngot:  %v\nwant: %v", imgDelivWords(doc, "refused"), expected)
	}
	var refusedSets []string
	for _, item := range doc["words"].([]any) {
		m := item.(map[string]any)
		if m["kind"] == "refused" {
			refusedSets = append(refusedSets, m["set"].(string))
		}
	}
	if !slices.Equal(refusedSets, []string{imgDelivBuilder + "@" + imgDelivC3, imgDelivBuilder + "@" + imgDelivC3}) {
		t.Fatalf("refused sets = %v", refusedSets)
	}
	if len(imgDelivWords(doc, "held")) != 0 {
		t.Fatalf("unexpected held words")
	}
	for _, name := range []string{imgDelivName, imgDelivWorker} {
		if _, ok := p.tag(imgDelivHarbor, imgDelivC3+".delivery", name); ok {
			t.Fatalf("expected no .delivery tag for %s", name)
		}
	}
	if got, _ := p.tag(imgDelivHarbor, imgDelivC3+".delivery", other); got != records[other] {
		t.Fatalf("other record mismatch")
	}
	calls := p.calls()[start:]
	copied := p.writes(start)
	if len(copied) != 1 || copied[0][len(copied[0])-1] != fmt.Sprintf("docker://%s/%s/%s:%s.delivery", imgDelivHarbor, imgDelivProject, other, imgDelivC3) {
		t.Fatalf("unexpected writes: %v", copied)
	}
	var pulls [][]string
	for _, c := range calls {
		if c[0] == "validate" || c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "oci:") {
			pulls = append(pulls, c)
		}
	}
	if len(pulls) != 4 {
		t.Fatalf("expected 4 pulls, got %d (%v)", len(pulls), pulls)
	}
	writeIdx := imgDelivSliceIndexOf(calls, copied[0])
	for _, name := range []string{imgDelivName, imgDelivWorker, other} {
		ref := fmt.Sprintf("docker://%s/%s/%s@%s", imgDelivHarbor, imgDelivProject, name, roots[name])
		inspection := []string{"inspect", "--raw", "--no-creds", ref}
		pull := []string{"validate", "keys=", "--fast", "--platform", "linux/amd64", "--remote", strings.TrimPrefix(ref, "docker://")}
		tagCheck := []string{"inspect", "--raw", "--no-creds", fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, name, imgDelivC3)}
		tcIdx := imgDelivSliceIndexOf(calls, tagCheck)
		insIdx := imgDelivSliceIndexOf(calls, inspection)
		pullIdx := imgDelivSliceIndexOf(calls, pull)
		if tcIdx < 0 || insIdx < 0 || pullIdx < 0 || !(tcIdx < insIdx && insIdx < pullIdx && pullIdx < writeIdx) {
			t.Fatalf("ordering failed for %s: tagCheck=%d inspect=%d pull=%d write=%d", name, tcIdx, insIdx, pullIdx, writeIdx)
		}
		if imgDelivPathExists(filepath.Join(p.work, "import", "check", name, "harbor")) {
			t.Fatalf("leftover check dir for %s", name)
		}
	}
	var recPull []string
	for _, pl := range pulls {
		if strings.HasSuffix(pl[len(pl)-2], records[other]) {
			recPull = pl
			break
		}
	}
	if recPull == nil || writeIdx >= imgDelivSliceIndexOf(calls, recPull) {
		t.Fatalf("expected record pull after write")
	}
}

// 118. test_restore_pulls_each_member_once (Heavy, 9i)
func TestHeavyRestorePullsEachMemberOnce(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"same member", "names share digest", "one name changes digest"} {
		for _, outcome := range []string{"success", "lost", "empty diagnostic"} {
			t.Run(variant+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				p := imgDelivNewPublisher(t)
				p.writeTable(imgDelivTableOpts{names: []string{imgDelivName, imgDelivWorker}})
				commits := []string{imgDelivC3}
				if variant == "one name changes digest" {
					commits = []string{imgDelivC3, imgDelivC2}
				}
				var expectedPulls, expectedTagChecks, expectedRecordPulls []string
				for _, commit := range commits {
					img := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte(commit)})
					names := []string{imgDelivName}
					if variant == "names share digest" {
						names = []string{imgDelivName, imgDelivWorker}
					}
					var members []map[string]any
					for _, name := range names {
						root := p.seed(imgDelivHarbor, commit, img, false, name)
						p.seed("ghcr.io", commit, img, false, name)
						members = append(members, map[string]any{"harbor": fmt.Sprintf("%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, name, commit), "digest": root})
						if name == imgDelivName || outcome == "success" {
							expectedPulls = append(expectedPulls, fmt.Sprintf("%s/%s/%s@%s", imgDelivHarbor, imgDelivProject, name, root))
							expectedTagChecks = append(expectedTagChecks, fmt.Sprintf("docker://%s/%s/%s:%s", imgDelivHarbor, imgDelivProject, name, commit))
						}
					}
					rec := imgDelivRecordImage(t, []imgDelivLayerSpec{{imgDelivDelivery, imgDelivCompactJSONBytes(t, map[string]any{"images": members})}}, nil)
					for _, name := range []string{imgDelivName, imgDelivWorker} {
						root := p.seed("ghcr.io", commit+".delivery", rec, false, name)
						expectedRecordPulls = append(expectedRecordPulls, fmt.Sprintf("docker://%s/%s/%s@%s", imgDelivHarbor, imgDelivProject, name, root))
					}
					if outcome == "lost" {
						lostDir := filepath.Join(p.registries, imgDelivHarbor, "lost")
						if err := os.MkdirAll(lostDir, 0o755); err != nil {
							t.Fatalf("mkdir lost: %v", err)
						}
						layer := imgDelivParseJSONMap(t, img.manifest)["layers"].([]any)[0].(map[string]any)["digest"].(string)
						infratest.WriteText(t, filepath.Join(lostDir, strings.TrimPrefix(layer, "sha256:")), "")
					}
				}
				if res := p.survey(nil, "--restore"); res.ExitCode != 0 {
					t.Fatalf("survey failed: %s", res.Stderr)
				}
				if outcome == "empty diagnostic" {
					p.skopeoControl(map[string]any{"fail": fmt.Sprintf("validate:%s:", imgDelivHarbor)})
				}
				start := len(p.calls())
				res := p.importCmd(nil, "--restore")
				wantExit := 1
				if outcome == "success" {
					wantExit = 0
				}
				if res.ExitCode != wantExit {
					t.Fatalf("exit = %d, want %d: %s", res.ExitCode, wantExit, res.Stderr)
				}
				calls := p.calls()[start:]
				var pulls [][]string
				var gotPullSrcs []string
				for _, c := range calls {
					if c[0] == "validate" {
						pulls = append(pulls, c)
						gotPullSrcs = append(gotPullSrcs, c[len(c)-1])
					} else if c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "oci:") {
						pulls = append(pulls, c)
						gotPullSrcs = append(gotPullSrcs, c[len(c)-2])
					}
				}
				wantPullSrcs := slices.Clone(expectedPulls)
				if outcome == "success" {
					wantPullSrcs = append(wantPullSrcs, expectedRecordPulls...)
				}
				sort.Strings(gotPullSrcs)
				sort.Strings(wantPullSrcs)
				if !slices.Equal(gotPullSrcs, wantPullSrcs) {
					t.Fatalf("pull srcs = %v, want %v", gotPullSrcs, wantPullSrcs)
				}
				for i, tag := range expectedTagChecks {
					ref := expectedPulls[i]
					wantInspect := []string{"inspect", "--raw", "--no-creds", tag}
					var checks []int
					for idx, c := range calls {
						if slices.Equal(c, wantInspect) {
							checks = append(checks, idx)
						}
					}
					if len(checks) != 2 {
						t.Fatalf("each record must recheck commit tag %s twice, got %v", tag, checks)
					}
					pullIdx := -1
					for idx, c := range calls {
						if c[0] == "validate" && c[len(c)-1] == ref {
							pullIdx = idx
							break
						}
					}
					if !(checks[0] < pullIdx && pullIdx < checks[1]) {
						t.Fatalf("expected checks[0](%d) < pull(%d) < checks[1](%d)", checks[0], pullIdx, checks[1])
					}
				}
				_ = filepath.WalkDir(filepath.Join(p.work, "import", "check"), func(path string, d fs.DirEntry, err error) error {
					if err == nil && !d.IsDir() && d.Name() == "index.json" {
						t.Errorf("leftover check index.json: %s", path)
					}
					return nil
				})
				if outcome != "success" {
					if len(p.writes(start)) != 0 {
						t.Fatalf("expected no writes")
					}
					refusals := imgDelivWords(p.document("import"), "refused")
					if len(refusals) != len(commits)*2 {
						t.Fatalf("refusal count = %d, want %d (%v)", len(refusals), len(commits)*2, refusals)
					}
					for _, text := range refusals {
						if !strings.Contains(text, "an anonymous reader cannot pull") {
							t.Fatalf("unexpected refusal: %q", text)
						}
						if outcome == "empty diagnostic" && !strings.Contains(text, "cannot pull (): the record is not restored; an operator removes") {
							t.Fatalf("expected empty diagnostic wording: %q", text)
						}
					}
				} else {
					copied := p.writes(start)
					firstWrite := len(calls)
					for _, w := range copied {
						if idx := imgDelivSliceIndexOf(calls, w); idx >= 0 && idx < firstWrite {
							firstWrite = idx
						}
					}
					for _, pl := range pulls {
						idx := imgDelivSliceIndexOf(calls, pl)
						if slices.Contains(expectedPulls, pl[len(pl)-1]) && idx >= firstWrite {
							t.Fatalf("expected member pull %d before firstWrite %d", idx, firstWrite)
						}
						if slices.Contains(expectedRecordPulls, pl[len(pl)-2]) && idx <= firstWrite {
							t.Fatalf("expected record pull %d after firstWrite %d", idx, firstWrite)
						}
					}
				}
			})
		}
	}
}
