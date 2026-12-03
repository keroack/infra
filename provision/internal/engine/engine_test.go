package engine

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"os"
	"path/filepath"
	"runtime"

	"github.com/keroack/infra/provision/internal/catalog"

	_ "github.com/keroack/infra/provision/internal/gittest"
)

func TestRequireReadyRequestRejectsForcedMutationBeforeRuntime(t *testing.T) {
	for name, change := range map[string]func(*Request){
		"verify":  func(r *Request) { r.Action = ActionVerify },
		"plan":    func(r *Request) { r.Action = ActionPlan },
		"version": func(r *Request) { version := "0.19.0"; r.RequestedVersion = &version },
		"repair":  func(r *Request) { r.RepairExtractionMetadata = true },
		"fresh":   func(r *Request) { r.FreshFrozenFlutter = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := &rootResolvingRuntime{RecordingRuntime: NewRecordingRuntime()}
			e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
			request := Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "sccache", RequireReady: true}
			change(&request)
			if _, err := e.Execute(request); err == nil || !strings.Contains(err.Error(), "require-ready") || r.resolutions != 0 {
				t.Fatalf("forced mutation reached runtime: request=%+v error=%v resolutions=%d", request, err, r.resolutions)
			}
		})
	}
}

type metadataRepairRuntime struct {
	*RecordingRuntime
	repaired  []string
	preflight []string
}

func (r *metadataRepairRuntime) Preflight(packages []catalog.Package, _ string, _ map[string]string) error {
	for _, pkg := range packages {
		r.preflight = append(r.preflight, pkg.ID)
	}
	return nil
}

func (r *metadataRepairRuntime) RepairExtractionMetadata(pkg catalog.Package, _ string, _ map[string]string) InstallResult {
	r.repaired = append(r.repaired, pkg.ID)
	return InstallResult{PackageID: pkg.ID, Installed: true}
}

func TestExtractionMetadataRepairDispatchesReadySelectionOnly(t *testing.T) {
	for _, repair := range []bool{false, true} {
		r := &metadataRepairRuntime{RecordingRuntime: NewRecordingRuntime()}
		r.ProbeStates["flutter"], r.ProbeStates["git"] = ProbeReady, ProbeReady
		e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
		result, err := e.Execute(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "flutter", Roots: map[string]string{"flutter": "/owned/sdk"}, RepairExtractionMetadata: repair})
		if err != nil || result.Failures != 0 {
			t.Fatalf("repair=%t: %#v %v", repair, result, err)
		}
		if repair {
			if !reflect.DeepEqual(r.repaired, []string{"flutter"}) || !reflect.DeepEqual(r.preflight, []string{"flutter"}) || !reflect.DeepEqual(r.Publications, []string{"flutter"}) || len(r.Installs) != 0 {
				t.Fatalf("repair dispatch: %#v", r)
			}
		} else if len(r.repaired) != 0 || len(r.Installs) != 0 {
			t.Fatalf("ordinary install repaired ready root: %#v", r)
		}
	}
}

func TestExtractionMetadataRepairRejectsInvalidSelectionBeforeRuntime(t *testing.T) {
	for _, change := range []func(*Request){
		func(r *Request) { r.Action = ActionVerify },
		func(r *Request) { r.Action = ActionPlan },
		func(r *Request) { r.SelectionKind, r.Selection = SelectionAll, "all" },
		func(r *Request) {
			r.SelectionKind, r.Selection, r.Capabilities = SelectionCapabilities, "", []string{"go"}
		},
		func(r *Request) { r.SelectionKind = SelectionPackageID },
		func(r *Request) { r.Selection, r.Roots = "jq", map[string]string{"jq": "/owned/jq"} },
		func(r *Request) { r.RequestedVersion = new("3.47.4") },
		func(r *Request) { r.Roots = nil },
		func(r *Request) { r.Selection = "dart" },
	} {
		r := NewRecordingRuntime()
		e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
		request := Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "flutter", Roots: map[string]string{"flutter": "/owned/sdk"}, RepairExtractionMetadata: true}
		change(&request)
		if _, err := e.ResolveSelection(request); err == nil {
			t.Fatalf("invalid repair selection accepted: %#v", request)
		}
		if len(r.Probes) != 0 {
			t.Fatal("invalid selection probed runtime")
		}
	}
	cat := loadCatalog(t)
	pkg := cat.Packages["flutter"]
	pkg.CompanionRoots = map[string][]string{"linux-x64": {"go"}}
	cat.Packages[pkg.ID] = pkg
	e := Engine{Catalog: cat, Platform: "linux-x64"}
	if _, err := e.ResolveSelection(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "flutter", Roots: map[string]string{"flutter": "/owned/sdk"}, RepairExtractionMetadata: true}); err == nil {
		t.Fatal("repair accepted companion roots")
	}
}

func TestExtractionMetadataRepairRequiresReadyClosure(t *testing.T) {
	for _, absent := range []string{"git", "flutter"} {
		r := &metadataRepairRuntime{RecordingRuntime: NewRecordingRuntime()}
		r.ProbeStates["flutter"], r.ProbeStates["git"] = ProbeReady, ProbeReady
		r.ProbeStates[absent] = ProbeAbsent
		e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
		result, err := e.Execute(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "flutter", Roots: map[string]string{"flutter": "/owned/sdk"}, RepairExtractionMetadata: true})
		if err != nil || result.Failures != 1 || len(r.Installs) != 0 || len(r.repaired) != 0 || len(r.Publications) != 0 || len(r.preflight) != 0 {
			t.Fatalf("repair mutated non-ready closure: %#v %v %#v", result, err, r)
		}
	}
}

func TestRepairOnlyCatalogueRefusesOrdinaryOperationsBeforeRuntime(t *testing.T) {
	r := &metadataRepairRuntime{RecordingRuntime: NewRecordingRuntime()}
	r.ProbeStates["go"] = ProbeReady
	cat := loadCatalog(t)
	cat.CommandRestriction = catalog.CommandsExtractionRepairOnly
	e := Engine{Catalog: cat, Platform: "linux-x64", Runtime: r}
	for _, action := range []Action{ActionInstall, ActionVerify, ActionPlan} {
		request := Request{Action: action, SelectionKind: SelectionPackage, Selection: "go"}
		if _, err := e.ResolveSelection(request); err == nil {
			t.Fatalf("repair-only catalogue allowed %s", action)
		}
	}
	if _, err := e.Environment(); err == nil {
		t.Fatal("repair-only catalogue exposed ordinary environment")
	}
	if len(r.Probes) != 0 || len(r.Installs) != 0 || len(r.Publications) != 0 || len(r.EnvironmentIDs) != 0 {
		t.Fatalf("ordinary legacy operation reached runtime: %#v", r)
	}
}

func TestVerifyDoesNotInstallOrPublish(t *testing.T) {
	t.Parallel()
	cat := loadCatalog(t)
	runtime := NewRecordingRuntime()
	eng := Engine{Catalog: cat, Platform: "linux-x64", Runtime: runtime}
	summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "verify", Selection: "jq"})
	if err != nil {
		t.Fatal(err)
	}
	if len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
		t.Fatalf("verify mutated: installs %v pubs %v", runtime.Installs, runtime.Publications)
	}
	if len(runtime.Probes) == 0 {
		t.Fatal("verify must probe")
	}
	if summary.Failures == 0 {
		t.Fatal("absent jq must fail verify")
	}
}

func TestSelectionRejectsUnselectedRootsBeforeProbing(t *testing.T) {
	runtime := NewRecordingRuntime()
	e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
	_, err := e.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "go", Roots: map[string]string{"jq": "/tmp/unselected root"}})
	if err == nil || len(runtime.Probes) != 0 || len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
		t.Fatalf("unselected root allowed work: %#v %v", runtime, err)
	}
	for _, request := range []Request{
		{Action: "verify", SelectionKind: SelectionPackage, Selection: "python", Roots: map[string]string{"uv": "/tmp/dependency root"}},
		{Action: "verify", SelectionKind: SelectionPackage, Selection: "rust", Roots: map[string]string{"rustup": "/tmp/companion root"}},
	} {
		if _, err := e.ResolveSelection(request); err != nil {
			t.Fatalf("valid dependency or companion rejected: %v", err)
		}
	}
}

func TestInvalidRequestEnumsAreRejectedBeforeRuntimeWork(t *testing.T) {
	for name, request := range map[string]Request{
		"action":         {Action: "remove", SelectionKind: SelectionPackage, Selection: "jq"},
		"empty-action":   {SelectionKind: SelectionPackage, Selection: "jq"},
		"selection-kind": {Action: ActionInstall, SelectionKind: "bundle", Selection: "jq"},
		"empty-kind":     {Action: ActionInstall, Selection: "jq"},
		"empty-name":     {Action: ActionInstall, SelectionKind: SelectionPackage},
		"all-name":       {Action: ActionInstall, SelectionKind: SelectionAll, Selection: "jq"},
	} {
		t.Run(name, func(t *testing.T) {
			runtime := &rootResolvingRuntime{RecordingRuntime: NewRecordingRuntime()}
			eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
			if _, err := eng.Execute(request); err == nil {
				t.Fatal("invalid request was accepted")
			}
			if runtime.resolutions != 0 || len(runtime.Probes) != 0 || len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
				t.Fatalf("invalid request reached runtime: %#v", runtime)
			}
		})
	}
}

type rootResolvingRuntime struct {
	*RecordingRuntime
	resolutions int
}

func (r *rootResolvingRuntime) ResolveRoots([]catalog.Package, string, map[string]string) (map[string]string, error) {
	r.resolutions++
	return nil, fmt.Errorf("saved root state is invalid")
}

func TestRootResolutionFailureStopsBeforeProbeOrMutation(t *testing.T) {
	runtime := &rootResolvingRuntime{RecordingRuntime: NewRecordingRuntime()}
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
	_, err := eng.Execute(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "jq"})
	if err == nil || runtime.resolutions != 1 || len(runtime.Probes) != 0 || len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
		t.Fatalf("root resolution failure allowed work: %#v %v", runtime, err)
	}
}

func TestCapabilitySelectionResolvesSupplierOnce(t *testing.T) {
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64"}
	selection, err := eng.ResolveSelection(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "dart"})
	if err != nil {
		t.Fatal(err)
	}
	if selection.SelectedPackageID != "dart" || len(selection.Packages) != 1 || selection.Packages[0].ID != "dart" {
		t.Fatalf("resolved selection %#v", selection)
	}
}

// all is every package a platform has, but the suppliers of what the machine provides itself.
func TestAllSelectsEveryPackageOfThePlatformButWhatTheMachineProvides(t *testing.T) {
	t.Parallel()
	cat := loadCatalog(t)
	ids := func(selection ResolvedSelection) []string {
		var out []string
		for _, pkg := range selection.Packages {
			out = append(out, pkg.ID)
		}
		sort.Strings(out)
		return out
	}
	for platformID := range cat.Platforms {
		var want []string
		for id, pkg := range cat.Packages {
			if slices.Contains(pkg.Platforms, platformID) {
				want = append(want, id)
			}
		}
		sort.Strings(want)
		eng := Engine{Catalog: cat, Platform: platformID}
		all, err := eng.ResolveSelection(Request{Action: ActionInstall, SelectionKind: SelectionAll, Selection: "all"})
		if err != nil || !slices.Equal(ids(all), want) {
			t.Fatalf("%s all: %v %v, want %v", platformID, ids(all), err, want)
		}
	}
	eng := Engine{Catalog: cat, Platform: "linux-x64"}
	all, _ := eng.ResolveSelection(Request{Action: ActionInstall, SelectionKind: SelectionAll, Selection: "all"})
	for _, id := range []string{"docker", "gitleaks", "helm", "rsync", "sqlite3"} {
		if !slices.Contains(ids(all), id) {
			t.Fatalf("all on linux-x64 lacks %s: %v", id, ids(all))
		}
	}
	hosted, err := eng.ResolveSelection(Request{Action: ActionInstall, SelectionKind: SelectionAll, Selection: "all", Provided: []string{"docker"}})
	if err != nil || !slices.Equal(ids(hosted), slices.DeleteFunc(ids(all), func(id string) bool { return id == "docker" })) {
		t.Fatalf("all with the host's docker: %v %v", ids(hosted), err)
	}
	if hosted.Identity != "all:all;provided:docker" || all.Identity != "all:all" {
		t.Fatalf("identities %q %q", hosted.Identity, all.Identity)
	}
}

func TestInstallProbesThenMutatesThenPublishes(t *testing.T) {
	t.Parallel()
	cat := loadCatalog(t)
	runtime := NewRecordingRuntime()
	eng := Engine{Catalog: cat, Platform: "linux-x64", Runtime: runtime}
	summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "jq"})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Failures != 0 {
		t.Fatalf("failures %d", summary.Failures)
	}
	if len(runtime.Probes) < 2 {
		t.Fatalf("probe-then-mutate requires probe before and after, got %v", runtime.Probes)
	}
	if len(runtime.Installs) != 1 || runtime.Installs[0] != "jq" {
		t.Fatalf("installs %v", runtime.Installs)
	}
	if len(runtime.Publications) != 1 {
		t.Fatalf("publications %v", runtime.Publications)
	}
}

func TestPowerShellSelection(t *testing.T) {
	t.Parallel()
	cat := loadCatalog(t)
	for platformID := range cat.Platforms {
		eng := Engine{Catalog: cat, Platform: platformID}
		for _, request := range []Request{
			{Action: ActionInstall, SelectionKind: SelectionAll, Selection: "all"},
			{Action: ActionInstall, SelectionKind: SelectionCapabilities, Capabilities: []string{"git", "pwsh", "python"}},
		} {
			selection, err := eng.ResolveSelection(request)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, pkg := range selection.Packages {
				if pkg.ID == "powershell" {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("%s on %s selected PowerShell %d times, want 1", selection.Identity, platformID, count)
			}
		}
	}
	pin := *cat.Packages["powershell"].Pin
	for _, platformID := range []string{"linux-x64", "macos-arm64", "windows-x64"} {
		eng := Engine{Catalog: cat, Platform: platformID}
		for _, version := range []string{pin, "7.6.0", pin + "-preview.1", "7.99.0"} {
			selection, err := eng.ResolveSelection(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "pwsh", RequestedVersion: &version})
			if version != pin {
				if err == nil {
					t.Fatalf("%s accepted unpinned PowerShell %s", platformID, version)
				}
				continue
			}
			if err != nil || selection.SelectedPackageID != "powershell" || len(selection.Packages) != 1 || selection.Packages[0].ID != "powershell" {
				t.Fatalf("%s PowerShell selection: %#v %v", platformID, selection, err)
			}
		}
	}
}

func TestInstallRepublishesReadyPackagesWithoutReinstalling(t *testing.T) {
	t.Parallel()
	cat := loadCatalog(t)
	runtime := NewRecordingRuntime()
	runtime.ProbeStates["jq"] = ProbeReady
	eng := Engine{Catalog: cat, Platform: "linux-x64", Runtime: runtime}
	summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "jq"})
	if err != nil {
		t.Fatal(err)
	}
	if len(runtime.Installs) != 0 {
		t.Fatalf("ready package reinstalled: %v", runtime.Installs)
	}
	// A shell hook or PATH entry the user never received, or since lost, is
	// repaired only by publishing again, so readiness must not skip publication.
	if len(runtime.Publications) != 1 || runtime.Publications[0] != "jq" {
		t.Fatalf("ready package must republish, got %v", runtime.Publications)
	}
	if summary.Failures != 0 {
		t.Fatalf("failures %d", summary.Failures)
	}
}

func TestInstallBlockedSelectionDoesNotMutate(t *testing.T) {
	t.Parallel()
	for _, blocked := range []string{"uv", "python"} {
		t.Run(blocked, func(t *testing.T) {
			t.Parallel()
			runtime := NewRecordingRuntime()
			runtime.ProbeStates[blocked] = ProbeBlocked
			eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
			summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "python"})
			if err != nil {
				t.Fatal(err)
			}
			if summary.Failures != 1 {
				t.Fatalf("blocked selection must fail: %#v", summary)
			}
			if len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
				t.Fatalf("blocked selection mutated: installs %v publications %v", runtime.Installs, runtime.Publications)
			}
		})
	}
}

func TestInstallDoesNotContinueAfterDependencyFailure(t *testing.T) {
	t.Parallel()
	runtime := NewRecordingRuntime()
	runtime.InstallBlocked["uv"] = true
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
	summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "python"})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Failures != 1 || len(summary.Installed) != 0 {
		t.Fatalf("failed dependency must prevent dependent installation: %#v", summary)
	}
	if len(runtime.Installs) != 1 || runtime.Installs[0] != "uv" || len(runtime.Publications) != 0 {
		t.Fatalf("continued after dependency failure: installs %v publications %v", runtime.Installs, runtime.Publications)
	}
}

func loadCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	dir := filepath.Dir(file)
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, "provision", "catalog.json")
		if _, err := os.Lstat(candidate); err == nil {
			cat, err := catalog.Load(candidate)
			if err != nil {
				t.Fatal(err)
			}
			return cat
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("catalog.json not found")
	return nil
}

// The registry's and CI's lists resolve their capabilities' suppliers with their dependencies.
func TestCapabilitiesResolveTheirSuppliers(t *testing.T) {
	t.Parallel()
	dart := []string{"bash", "dart", "git", "jq", "pwsh", "python", "uv"}
	flutter := []string{"bash", "flutter", "git", "jq", "python", "uv"}
	native := append(slices.Clone(flutter), "flutter-native")
	infra := []string{"act", "bash", "direnv", "git", "go", "jq", "kubectl", "pwsh", "python", "uv", "yq"}
	cases := map[string]struct {
		capabilities []string
		platform     string
		want         []string
	}{
		"dart-macos":       {dart, "macos-arm64", []string{"dart", "git", "jq", "powershell", "python", "uv"}},
		"flutter-android":  {append(slices.Clone(flutter), "android", "jdk"), "linux-x64", []string{"android", "android-cli", "flutter", "git", "jdk", "jq", "python", "uv"}},
		"flutter-ios":      {native, "macos-arm64", []string{"flutter", "flutter-native", "git", "jq", "python", "uv"}},
		"flutter-linux":    {native, "linux-x64", []string{"flutter", "flutter-native", "git", "jq", "python", "uv"}},
		"infra-linux":      {infra, "linux-x64", []string{"act", "direnv", "git", "go", "jq", "kubectl", "powershell", "python", "uv", "yq"}},
		"infra-macos":      {infra, "macos-arm64", []string{"act", "direnv", "git", "go", "jq", "kubectl", "powershell", "python", "uv", "yq"}},
		"infra-windows":    {infra, "windows-x64", []string{"act", "direnv", "git", "go", "jq", "kubectl", "powershell", "python", "uv", "yq"}},
		"repository-linux": {[]string{"bash", "git", "gitleaks", "pwsh", "python", "uv"}, "linux-x64", []string{"git", "gitleaks", "powershell", "python", "uv"}},
		"flutter-quality":  {append(slices.Clone(flutter), "pwsh"), "linux-x64", []string{"flutter", "git", "jq", "powershell", "python", "uv"}},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng := Engine{Catalog: loadCatalog(t), Platform: test.platform}
			selection, err := eng.ResolveSelection(Request{Action: ActionVerify, SelectionKind: SelectionCapabilities, Capabilities: test.capabilities})
			if err != nil {
				t.Fatal(err)
			}
			packages := selection.Packages
			got := make([]string, 0, len(packages))
			for _, pkg := range packages {
				got = append(got, pkg.ID)
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("resolved %v: got %v want %v", test.capabilities, got, test.want)
			}
		})
	}
}

type rejectingRuntime struct {
	*RecordingRuntime
	preflightCalls int
	mutations      []string
	preflightError bool
	postProbeError bool
	publishError   bool
}

func (r *rejectingRuntime) Preflight(packages []catalog.Package, platformID string, roots map[string]string) error {
	r.preflightCalls++
	for _, pkg := range packages {
		r.mutations = append(r.mutations, pkg.ID)
	}
	if r.preflightError {
		return fmt.Errorf("insufficient disk")
	}
	return nil
}
func (r *rejectingRuntime) Probe(pkg catalog.Package, platformID string, roots map[string]string) ProbeResult {
	result := r.RecordingRuntime.Probe(pkg, platformID, roots)
	if r.postProbeError && len(r.Installs) > 0 {
		result.State = ProbeMismatch
	}
	return result
}
func (r *rejectingRuntime) PublishEnv(pkg catalog.Package, platformID string, roots map[string]string) error {
	if r.publishError {
		return fmt.Errorf("publication rejected")
	}
	return r.RecordingRuntime.PublishEnv(pkg, platformID, roots)
}

func TestPreflightOnlyChecksMutationSetBeforePublication(t *testing.T) {
	t.Parallel()
	for _, action := range []Action{ActionInstall, ActionVerify} {
		t.Run(string(action), func(t *testing.T) {
			r := &rejectingRuntime{RecordingRuntime: NewRecordingRuntime(), preflightError: true}
			r.ProbeStates["uv"] = ProbeReady
			eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
			summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: action, Selection: "python"})
			if err != nil {
				t.Fatal(err)
			}
			if summary.Failures != 1 || len(r.Installs) != 0 || len(r.Publications) != 0 {
				t.Fatalf("rejected preflight mutated: %#v", summary)
			}
			if action == "install" && (r.preflightCalls != 1 || !reflect.DeepEqual(r.mutations, []string{"python"})) {
				t.Fatalf("wrong mutation set: %v", r.mutations)
			}
			if action == "verify" && r.preflightCalls != 0 {
				t.Fatal("verify requested install preflight")
			}
		})
	}
}

func TestReadySelectionNeedsNoInstallPreflight(t *testing.T) {
	t.Parallel()
	r := &rejectingRuntime{RecordingRuntime: NewRecordingRuntime(), preflightError: true}
	r.ProbeStates["jq"] = ProbeReady
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
	summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "jq"})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Failures != 0 || r.preflightCalls != 0 || len(r.Publications) != 1 {
		t.Fatalf("ready publication: %#v", summary)
	}
}

func TestDependentDoesNotRunAfterVerificationOrPublicationFailure(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"probe", "publication"} {
		t.Run(failure, func(t *testing.T) {
			r := &rejectingRuntime{RecordingRuntime: NewRecordingRuntime(), postProbeError: failure == "probe", publishError: failure == "publication"}
			eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
			summary, err := eng.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "python"})
			if err != nil {
				t.Fatal(err)
			}
			if summary.Failures != 1 || !reflect.DeepEqual(r.Installs, []string{"uv"}) || len(r.Publications) != 0 {
				t.Fatalf("continued after %s failure: %#v", failure, summary)
			}
		})
	}
}

type requestedInstallRuntime struct {
	*RecordingRuntime
	versions   map[string]*string
	preflights int
	handoff    string
	detail     string
}

func (r *requestedInstallRuntime) Preflight([]catalog.Package, string, map[string]string) error {
	r.preflights++
	return nil
}

func (r *requestedInstallRuntime) Install(pkg catalog.Package, platformID string, version *string, roots map[string]string) InstallResult {
	r.versions[pkg.ID] = version
	result := r.RecordingRuntime.Install(pkg, platformID, version, roots)
	result.Detail = r.detail
	if r.handoff == "reboot" {
		result.RebootRequired = true
	}
	if r.handoff == "session" {
		result.SessionRefreshRequired = true
	}
	return result
}

func TestExplicitNativeVersionIsNotSkippedForReadyPackage(t *testing.T) {
	r := &requestedInstallRuntime{RecordingRuntime: NewRecordingRuntime(), versions: map[string]*string{}}
	e := Engine{Catalog: loadCatalog(t), Platform: "windows-x64", Runtime: r}
	selection, err := e.ResolveSelection(Request{SelectionKind: SelectionPackage, Action: ActionInstall, Selection: "git-bash"})
	if err != nil {
		t.Fatal(err)
	}
	id := selection.SelectedPackageID
	r.ProbeStates[id] = ProbeReady
	version := "2.50.1"
	summary, err := e.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "git-bash", RequestedVersion: &version})
	if err != nil || summary.Failures != 0 || r.preflights != 1 || !reflect.DeepEqual(r.Installs, []string{id}) || r.versions[id] == nil || *r.versions[id] != version {
		t.Fatalf("native version request ignored: summary=%#v runtime=%#v err=%v", summary, r, err)
	}
}

func TestExplicitVersionDoesNotApplyToDependencies(t *testing.T) {
	r := &requestedInstallRuntime{RecordingRuntime: NewRecordingRuntime(), versions: map[string]*string{}}
	e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
	version := *e.Catalog.Packages["python"].EffectivePin(e.Platform)
	summary, err := e.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "python", RequestedVersion: &version})
	if err != nil || summary.Failures != 0 || r.versions["uv"] != nil || r.versions["python"] == nil || *r.versions["python"] != version {
		t.Fatalf("version leaked to dependency: %#v, %v", r.versions, err)
	}
}

func TestInstallStopsAtRequiredRebootOrSessionRefresh(t *testing.T) {
	for _, handoff := range []string{"reboot", "session"} {
		t.Run(handoff, func(t *testing.T) {
			r := &requestedInstallRuntime{RecordingRuntime: NewRecordingRuntime(), versions: map[string]*string{}, handoff: handoff, detail: "Start the installed application and finish initial setup"}
			var diagnostics bytes.Buffer
			e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r, Stderr: &diagnostics}
			summary, err := e.Execute(Request{SelectionKind: SelectionPackage, Action: "install", Selection: "python"})
			if err != nil || summary.Failures != 0 || !reflect.DeepEqual(r.Installs, []string{"uv"}) || len(r.Publications) != 0 || len(r.Probes) != 2 {
				t.Fatalf("continued across required %s: %#v, %#v, %v", handoff, summary, r, err)
			}
			if (handoff == "reboot" && !summary.RebootRequired) || (handoff == "session" && !summary.SessionRefreshRequired) {
				t.Fatal("required handoff was lost")
			}
			if !strings.Contains(diagnostics.String(), "handoff: uv "+r.detail) {
				t.Fatalf("required handoff detail was lost: %s", &diagnostics)
			}
		})
	}
}

func TestRequiredHandoffDiagnosticIsBounded(t *testing.T) {
	r := &requestedInstallRuntime{RecordingRuntime: NewRecordingRuntime(), versions: map[string]*string{}, handoff: "session", detail: strings.Repeat("x", 8192)}
	var diagnostics bytes.Buffer
	e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r, Stderr: &diagnostics}
	summary, err := e.Execute(Request{SelectionKind: SelectionPackage, Action: ActionInstall, Selection: "python"})
	if err != nil || !summary.SessionRefreshRequired || summary.Failures != 0 {
		t.Fatalf("handoff: %#v %v", summary, err)
	}
	if diagnostics.Len() > 4200 || !strings.HasSuffix(diagnostics.String(), " [truncated]\n") {
		t.Fatalf("handoff diagnostic was not bounded: %d bytes", diagnostics.Len())
	}
}

type compositionRuntime struct {
	*RecordingRuntime
	locks        int
	releases     int
	resolutions  int
	preflightIDs []string
}

func (r *compositionRuntime) BeginInstall(Request) (func() error, error) {
	r.locks++
	return func() error { r.releases++; return nil }, nil
}

func (r *compositionRuntime) ResolveRoots(packages []catalog.Package, platform string, roots map[string]string) (map[string]string, error) {
	r.resolutions++
	return r.RecordingRuntime.ResolveRoots(packages, platform, roots)
}

func (r *compositionRuntime) Preflight(packages []catalog.Package, _ string, _ map[string]string) error {
	for _, pkg := range packages {
		r.preflightIDs = append(r.preflightIDs, pkg.ID)
	}
	return nil
}

func TestComposedCapabilitiesInstallOneDependencyUnionUnderOneLock(t *testing.T) {
	runtime := &compositionRuntime{RecordingRuntime: NewRecordingRuntime()}
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
	request := Request{Action: ActionInstall, SelectionKind: SelectionCapabilities, Capabilities: []string{"bash", "dart", "git", "jq", "pwsh", "python", "uv", "flutter-native", "dart", "flutter", "dart"}, Roots: map[string]string{"uv": "/tmp/dependency root"}}
	selection, err := eng.ResolveSelection(request)
	if err != nil {
		t.Fatal(err)
	}
	var wanted []string
	for _, pkg := range selection.Packages {
		wanted = append(wanted, pkg.ID)
	}
	if !reflect.DeepEqual(wanted, []string{"dart", "flutter-native", "git", "flutter", "jq", "powershell", "uv", "python"}) {
		t.Fatalf("unexpected composition closure: %v", wanted)
	}
	summary, err := eng.Execute(request)
	if err != nil || summary.Failures != 0 {
		t.Fatalf("install: %#v %v", summary, err)
	}
	if !reflect.DeepEqual(runtime.Installs, wanted) || !reflect.DeepEqual(runtime.Publications, wanted) || !reflect.DeepEqual(runtime.preflightIDs, wanted) || runtime.locks != 1 || runtime.releases != 1 || runtime.resolutions != 1 {
		t.Fatalf("composition escaped one closure/session: %#v", runtime)
	}
	for _, roots := range runtime.SeenRoots {
		if roots["uv"] != "/tmp/dependency root" {
			t.Fatalf("lost dependency root: %v", roots)
		}
	}
}

func TestComposedSelectionIdentityAndPlanAreCanonical(t *testing.T) {
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: NewRecordingRuntime()}
	first := Request{Action: ActionPlan, SelectionKind: SelectionCapabilities, Capabilities: []string{"flutter", "dart", "flutter"}}
	second := first
	second.Capabilities = []string{"dart", "flutter"}
	one, err := eng.Plan(first)
	if err != nil {
		t.Fatal(err)
	}
	two, err := eng.Plan(second)
	if err != nil || !reflect.DeepEqual(one, two) {
		t.Fatalf("noncanonical plan: %#v %#v %v", one, two, err)
	}
	if one.Schema != 2 || !reflect.DeepEqual(one.Capabilities, []string{"dart", "flutter"}) ||
		one.SelectionIdentity != "capabilities:dart,flutter" || len(one.Packages) != 3 {
		t.Fatalf("structured selection missing: %#v", one)
	}
}

func TestInvalidCompositionsRejectBeforeLockRootsOrProbes(t *testing.T) {
	version := "3.0"
	for _, test := range []struct {
		platform   string
		request    Request
		diagnostic string
	}{
		{"linux-x64", Request{SelectionKind: SelectionCapabilities, Capabilities: []string{"unknown"}}, "unknown capability"},
		{"linux-arm64", Request{SelectionKind: SelectionCapabilities, Capabilities: []string{"flutter"}}, "unavailable"},
		{"linux-x64", Request{SelectionKind: SelectionCapabilities, Capabilities: []string{"python"}, Roots: map[string]string{"flutter": "/tmp/unselected"}}, "outside the selected"},
		{"linux-x64", Request{SelectionKind: SelectionCapabilities, Capabilities: []string{"python"}, RequestedVersion: &version}, "single package"},
		{"linux-x64", Request{SelectionKind: SelectionAll, Selection: "all", Capabilities: []string{"jq"}}, "cannot be combined"},
		{"linux-x64", Request{SelectionKind: SelectionPackage, Selection: "jq", Capabilities: []string{"jq"}}, "cannot be combined"},
		{"linux-x64", Request{SelectionKind: SelectionAll, Selection: "all", Provided: []string{"unknown"}}, "unknown capability the machine provides"},
	} {
		runtime := &compositionRuntime{RecordingRuntime: NewRecordingRuntime()}
		eng := Engine{Catalog: loadCatalog(t), Platform: test.platform, Runtime: runtime}
		test.request.Action = ActionInstall
		_, err := eng.Execute(test.request)
		if err == nil || !strings.Contains(err.Error(), test.diagnostic) || runtime.locks != 0 || runtime.resolutions != 0 || len(runtime.Probes) != 0 || len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
			t.Fatalf("invalid composition reached runtime: request=%#v runtime=%#v error=%v", test.request, runtime, err)
		}
	}
}

type frozenFreshRuntime struct {
	*RecordingRuntime
	session         Request
	began, released bool
	rootsRead       int
	preflight       []string
}

func (r *frozenFreshRuntime) ResolveRoots(packages []catalog.Package, platform string, roots map[string]string) (map[string]string, error) {
	r.rootsRead++
	return r.RecordingRuntime.ResolveRoots(packages, platform, roots)
}

func (r *frozenFreshRuntime) BeginInstall(request Request) (func() error, error) {
	r.began, r.session = true, request
	return func() error { r.released = true; return nil }, nil
}
func (r *frozenFreshRuntime) Preflight(packages []catalog.Package, _ string, _ map[string]string) error {
	for _, pkg := range packages {
		r.preflight = append(r.preflight, pkg.ID)
	}
	return nil
}
func frozenFreshCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.LoadForFrozenFlutterFreshInstall("../catalog/testdata/frozen_flutter_catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return cat
}
func frozenFreshRequest() Request {
	return Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "flutter", Roots: map[string]string{"flutter": "/owned path/flutter"}, Elevation: "never", FreshFrozenFlutter: true}
}
func TestFrozenFlutterFreshInstallDispatchesOnlySelectedPackage(t *testing.T) {
	for _, dependencyState := range []ProbeState{ProbeReady, ProbeAbsent, ProbeMismatch, ProbeBlocked} {
		t.Run(string(dependencyState), func(t *testing.T) {
			r := &frozenFreshRuntime{RecordingRuntime: NewRecordingRuntime()}
			r.ProbeStates["git"] = dependencyState
			request := frozenFreshRequest()
			e := Engine{Catalog: frozenFreshCatalog(t), Platform: "linux-x64", Runtime: r}
			result, err := e.Execute(request)
			if err != nil {
				t.Fatal(err)
			}
			if !r.began || !r.released || !reflect.DeepEqual(r.session, request) {
				t.Fatalf("validated request/session not propagated: %#v", r)
			}
			if dependencyState == ProbeReady {
				if result.Failures != 0 || !slices.Equal(r.Installs, []string{"flutter"}) || !slices.Equal(r.Publications, []string{"flutter"}) || !slices.Equal(r.preflight, []string{"flutter"}) {
					t.Fatalf("fresh dispatch: %#v %#v", result, r)
				}
			} else if result.Failures == 0 || len(r.Installs)+len(r.Publications)+len(r.preflight) != 0 {
				t.Fatalf("unready closure mutated: %#v %#v", result, r)
			}
		})
	}
}
func TestFrozenFlutterFreshInstallRefusesInvalidRequestsBeforeRuntime(t *testing.T) {
	for name, change := range map[string]func(*Request){
		"ordinary":          func(r *Request) { r.FreshFrozenFlutter = false },
		"repair":            func(r *Request) { r.RepairExtractionMetadata = true },
		"verify":            func(r *Request) { r.Action = ActionVerify },
		"plan":              func(r *Request) { r.Action = ActionPlan },
		"env":               func(r *Request) { r.Action = ActionEnv },
		"all":               func(r *Request) { r.SelectionKind, r.Selection = SelectionAll, "all" },
		"internal ID":       func(r *Request) { r.SelectionKind = SelectionPackageID },
		"capability":        func(r *Request) { r.Capabilities = []string{"flutter"} },
		"provided":          func(r *Request) { r.Provided = []string{"git"} },
		"other package":     func(r *Request) { r.Selection = "go" },
		"alias":             func(r *Request) { r.Selection = "dart" },
		"version":           func(r *Request) { r.RequestedVersion = new("3.47.4") },
		"no root":           func(r *Request) { r.Roots = nil },
		"companion root":    func(r *Request) { r.Roots["go"] = "/other" },
		"relative root":     func(r *Request) { r.Roots["flutter"] = "relative" },
		"unclean root":      func(r *Request) { r.Roots["flutter"] = "/owned/../sdk" },
		"unsafe root":       func(r *Request) { r.Roots["flutter"] = "/owned/$sdk" },
		"default elevation": func(r *Request) { r.Elevation = "" },
		"allow elevation":   func(r *Request) { r.Elevation = "allow" },
		"format":            func(r *Request) { r.Format = "json" },
	} {
		t.Run(name, func(t *testing.T) {
			r := &frozenFreshRuntime{RecordingRuntime: NewRecordingRuntime()}
			e := Engine{Catalog: frozenFreshCatalog(t), Platform: "linux-x64", Runtime: r}
			request := frozenFreshRequest()
			change(&request)
			if _, err := e.Execute(request); err == nil {
				t.Fatalf("invalid request accepted: %#v", request)
			}
			if _, err := e.ResolveSelection(request); err == nil {
				t.Fatal("invalid selection accepted")
			}
			if _, err := e.Plan(request); err == nil {
				t.Fatal("invalid plan accepted")
			}
			if r.began || r.rootsRead != 0 || len(r.Probes)+len(r.Installs)+len(r.Publications) != 0 {
				t.Fatalf("invalid request reached runtime: %#v", r)
			}
		})
	}
	for _, platform := range []string{"linux-arm64", "macos-x64", "windows-x64"} {
		e := Engine{Catalog: frozenFreshCatalog(t), Platform: platform, Runtime: NewRecordingRuntime()}
		if _, err := e.Execute(frozenFreshRequest()); err == nil {
			t.Fatalf("accepted platform %s", platform)
		}
	}
	e := Engine{Catalog: frozenFreshCatalog(t), Platform: "linux-x64"}
	if _, err := e.Environment(); err == nil {
		t.Fatal("fresh catalogue exposed environment")
	}
	e.Runtime = NewRecordingRuntime()
	if _, err := e.Execute(frozenFreshRequest()); err == nil {
		t.Fatal("fresh request escaped install session")
	}
	e.Catalog = loadCatalog(t)
	if _, err := e.Execute(frozenFreshRequest()); err == nil {
		t.Fatal("fresh request accepted current catalogue")
	}
}

func TestFrozenFlutterFreshInstallRequiresAbsentSelectedPackage(t *testing.T) {
	for _, state := range []ProbeState{ProbeReady, ProbeMismatch, ProbeBlocked} {
		r := &frozenFreshRuntime{RecordingRuntime: NewRecordingRuntime()}
		r.ProbeStates["git"], r.ProbeStates["flutter"] = ProbeReady, state
		e := Engine{Catalog: frozenFreshCatalog(t), Platform: "linux-x64", Runtime: r}
		result, err := e.Execute(frozenFreshRequest())
		if err != nil || result.Failures != 1 || len(r.Installs)+len(r.Publications)+len(r.preflight) != 0 || !r.released {
			t.Fatalf("occupied selected package %s: %#v %v %#v", state, result, err, r)
		}
	}
}
