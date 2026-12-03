package engine

import (
	"fmt"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

type planningRuntime struct {
	*RecordingRuntime
	t *testing.T
}

func (r *planningRuntime) Preflight([]catalog.Package, string, map[string]string) error {
	r.t.Fatal("plan must not request install preflight")
	return nil
}

func (r *planningRuntime) BeginInstall(Request) (func() error, error) {
	r.t.Fatal("plan must not acquire a mutable install session")
	return nil, nil
}

func TestPlanIsReadOnlyAndReportsDesiredState(t *testing.T) {
	cat := loadCatalog(t)
	runtime := &planningRuntime{NewRecordingRuntime(), t}
	eng := Engine{Catalog: cat, Platform: "linux-x64", Runtime: runtime}
	request := Request{Action: ActionPlan, SelectionKind: SelectionPackage, Selection: "jq"}
	plan, err := eng.Plan(request)
	if err != nil || len(plan.Packages) != 1 {
		t.Fatalf("plan: %#v %v", plan, err)
	}
	item := plan.Packages[0]
	if plan.CatalogSHA256 != cat.Digest || item.PackageID != "jq" || item.Version != *cat.Packages["jq"].Pin || !item.Mutation || item.State != ProbeAbsent {
		t.Fatalf("desired state missing: %#v", plan)
	}
	if len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
		t.Fatal("plan mutated the runtime")
	}
	runtime.ProbeStates["jq"] = ProbeReady
	plan, err = eng.Plan(request)
	if err != nil || plan.Packages[0].Mutation || plan.Packages[0].Requirements.Privilege != "none" || plan.Packages[0].Requirements.DiskBytes != 0 {
		t.Fatalf("ready package requires installation: %#v %v", plan, err)
	}
	runtime.ProbeStates["jq"] = ProbeBlocked
	plan, err = eng.Plan(request)
	if err != nil || !plan.Blocked {
		t.Fatalf("blocked state lost: %#v %v", plan, err)
	}
}

type lockedRuntime struct{ *RecordingRuntime }

func (r *lockedRuntime) BeginInstall(Request) (func() error, error) {
	return nil, fmt.Errorf("another installation is running")
}

func TestInstallLockPrecedesProbesAndMutation(t *testing.T) {
	runtime := &lockedRuntime{NewRecordingRuntime()}
	eng := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: runtime}
	_, err := eng.Execute(Request{Action: ActionInstall, SelectionKind: SelectionPackage, Selection: "jq"})
	if err == nil || len(runtime.Probes) != 0 || len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
		t.Fatalf("installation escaped serialization: %#v %v", runtime, err)
	}
}

func TestUnavailableCapabilityIsNeverSilentlyOmitted(t *testing.T) {
	cat := loadCatalog(t)
	pkg := cat.Packages["jq"]
	pkg.Platforms = []string{"windows-x64"}
	cat.Packages["jq"] = pkg
	eng := Engine{Catalog: cat, Platform: "linux-x64", Runtime: NewRecordingRuntime()}
	_, err := eng.Plan(Request{Action: ActionPlan, SelectionKind: SelectionCapabilities, Capabilities: []string{"jq", "python"}})
	if err == nil {
		t.Fatal("the selection silently omitted jq")
	}
}
