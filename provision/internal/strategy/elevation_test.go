package strategy

import (
	"testing"
)

func TestElevationPolicyNeverPromptsOrRunsPrivilegeCommands(t *testing.T) {
	p := &Production{Elevation: "never", IsRoot: func() bool { return false }}
	p.ConfirmElevation = func(string) bool { t.Fatal("never prompted"); return true }
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Fatal("never executed privilege command")
		return CommandResult{}, nil
	}
	if err := p.checkPrivilege("user-elevation"); err == nil {
		t.Fatal("never policy authorized elevation")
	}
	if err := p.checkPrivilege("none"); err != nil {
		t.Fatal(err)
	}
}

func TestElevationAskRequiresExplicitConsent(t *testing.T) {
	for _, policy := range []string{"", "ask"} {
		p := &Production{Elevation: policy, IsRoot: func() bool { return false }}
		p.Run = func(string, []string, []string) (CommandResult, error) {
			t.Fatal("unapproved command executed")
			return CommandResult{}, nil
		}
		if err := p.checkPrivilege("user-elevation"); err == nil {
			t.Fatal("missing interactive consent accepted")
		}
	}
}
