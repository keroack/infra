//go:build !linux

package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfineOtherRecordsUnenforcedConfinement(t *testing.T) {
	if os.Getenv("KEROACK_CONFINE_HELPER") == "check-report-env" {
		if _, present := os.LookupEnv("KEROACK_CONFINE_REPORT"); present {
			t.Fatal("KEROACK_CONFINE_REPORT leaked into the non-Linux child")
		}
		return
	}
	t.Setenv("KEROACK_CONFINE_HELPER", "check-report-env")
	child := []string{os.Args[0], "-test.run=^" + t.Name() + "$"}
	report := filepath.Join(t.TempDir(), "confine.json")
	t.Setenv("KEROACK_CONFINE_REPORT", report)
	var stdout, stderr strings.Builder
	args := append([]string{"confine", "--network", "off", "--read-only", "--"}, child...)
	if status := Run(args, &stdout, &stderr); status != 0 {
		t.Fatalf("confine %v -> %d: %s %s", args, status, stdout.String(), stderr.String())
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("reading KEROACK_CONFINE_REPORT: %v", err)
	}
	if string(data) != `{"offline":false,"read_only":false}` {
		t.Errorf("!linux confine report = %s, want {\"offline\":false,\"read_only\":false}", data)
	}

	absent := filepath.Join(t.TempDir(), "unconfined.json")
	t.Setenv("KEROACK_CONFINE_REPORT", absent)
	if status := Run(append([]string{"confine", "--"}, child...), &stdout, &stderr); status != 0 {
		t.Fatalf("unconfined -> %d: %s %s", status, stdout.String(), stderr.String())
	}
	if data, err := os.ReadFile(absent); !os.IsNotExist(err) && !strings.HasPrefix(err.Error(), fs.ErrNotExist.Error()) {
		t.Fatalf("unconfined wrote report: %s (%v)", data, err)
	}
}
