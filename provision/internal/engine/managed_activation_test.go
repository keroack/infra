package engine

import (
	"errors"
	"reflect"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

type admissionRuntime struct {
	*RecordingRuntime
	admissions  int
	platform    string
	packages    []string
	sessions    int
	resolutions int
	refusal     error
}

func (r *admissionRuntime) AdmitPackages(packages []catalog.Package, platform string) error {
	r.admissions++
	r.platform = platform
	for _, pkg := range packages {
		r.packages = append(r.packages, pkg.ID)
	}
	return r.refusal
}

func (r *admissionRuntime) BeginInstall(Request) (func() error, error) {
	r.sessions++
	return func() error { return nil }, nil
}

func (r *admissionRuntime) ResolveRoots(packages []catalog.Package, platform string, roots map[string]string) (map[string]string, error) {
	r.resolutions++
	return r.RecordingRuntime.ResolveRoots(packages, platform, roots)
}

func TestManagedCommandAdmissionPrecedesRuntimeWork(t *testing.T) {
	for _, action := range []Action{ActionInstall, ActionVerify, ActionPlan} {
		t.Run(string(action), func(t *testing.T) {
			refusal := errors.New("inactive runtime")
			r := &admissionRuntime{RecordingRuntime: NewRecordingRuntime(), refusal: refusal}
			e := Engine{Catalog: loadCatalog(t), Platform: "linux-x64", Runtime: r}
			request := Request{Action: action, SelectionKind: SelectionPackageID, Selection: "rust"}
			var err error
			if action == ActionPlan {
				_, err = e.Plan(request)
			} else {
				_, err = e.Execute(request)
			}
			if !errors.Is(err, refusal) || r.admissions != 1 || r.platform != e.Platform || !reflect.DeepEqual(r.packages, []string{"sccache", "rust"}) {
				t.Fatalf("resolved selection was not admitted: %v %#v", err, r)
			}
			if r.sessions != 0 || r.resolutions != 0 || len(r.Probes) != 0 || len(r.Installs) != 0 || len(r.Publications) != 0 {
				t.Fatalf("refused selection reached runtime work: %#v", r)
			}
			r.refusal = nil
			if action == ActionPlan {
				_, err = e.Plan(request)
			} else {
				_, err = e.Execute(request)
			}
			wantSessions := 0
			if action == ActionInstall {
				wantSessions = 1
			}
			if err != nil || r.admissions != 2 || r.resolutions != 1 || r.sessions != wantSessions || len(r.Probes) == 0 {
				t.Fatalf("admitted request lost ordinary lifecycle: %v %#v", err, r)
			}
		})
	}
}
