package strategy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
	"golang.org/x/sys/windows"
)

func TestDirectExecutableRejectsReadableFileWithDeniedExecuteACL(t *testing.T) {
	t.Parallel()
	production, pkg, artifact, root := directFixture(t, "direnv")
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	pkg.Platforms = []string{hostPlatform()}
	cat.Artifacts = production.Catalog.Artifacts
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	production.Catalog = cat
	root = filepath.Join(t.TempDir(), "managed direnv")
	roots := map[string]string{pkg.ID: root}
	if result := production.Install(pkg, hostPlatform(), nil, roots); !result.Installed || result.Blocked {
		t.Fatalf("fresh managed fixture installation failed: %#v", result)
	}
	if err := production.PublishEnv(pkg, hostPlatform(), roots); err != nil {
		t.Fatal(err)
	}
	if err := production.CompleteInstall(pkg, hostPlatform(), true); err != nil {
		t.Fatal(err)
	}
	if probe := production.Probe(pkg, hostPlatform(), roots); probe.State != engine.ProbeReady {
		t.Fatalf("managed fixture is not ready before ACL denial: %#v", probe)
	}
	path := filepath.Join(root, *artifact.InstalledExecutable)
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	descriptor, err := windows.SecurityDescriptorFromString("D:P(D;;0x20;;;" + sid + ")(A;;FA;;;" + sid + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(path); err != nil || sha256Hex(body) != artifact.SHA256 {
		t.Fatalf("fixture must remain readable and pinned: %v", err)
	}
	before := directTree(t, root)
	probe := production.Probe(pkg, hostPlatform(), roots)
	if probe.State != engine.ProbeBlocked || !strings.Contains(probe.Detail, "access") {
		t.Fatalf("denied execute ACL was accepted: %#v", probe)
	}
	installer := engine.Engine{Catalog: production.Catalog, Platform: hostPlatform(), Runtime: production}
	result, err := installer.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: pkg.ID, Roots: roots})
	if err != nil || result.Failures != 1 || len(result.Installed) != 0 || len(result.Published) != 0 || len(result.Probed) != 1 || result.Probed[0].State != engine.ProbeBlocked || !strings.Contains(result.Probed[0].Detail, "access") {
		t.Fatalf("install accepted an execute-denied file: %#v %v", result, err)
	}
	if err := directExecutableAccess(path); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("install changed the execute-deny ACL: %v", err)
	}
	after := directTree(t, root)
	for path, expected := range before {
		if after[path] != expected {
			t.Fatalf("denied execute ACL changed bytes or mode at %s", path)
		}
	}
}
