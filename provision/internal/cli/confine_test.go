package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConfineReadsANetworkSwitchAndTheCommand(t *testing.T) {
	request, err := parseConfine([]string{"--network", "off", "--", "pytest", "-q"})
	if err != nil {
		t.Fatal(err)
	}
	if !request.networkOff ||
		strings.Join(request.command, " ") != "pytest -q" {
		t.Errorf("parsed %+v", request)
	}
	for _, args := range [][]string{
		{"--"}, {"true"}, {"--network", "on", "--", "true"}, {"--cpu", "480", "--", "true"},
		{"--cpu", "1.5", "--", "true"}, {"--cpu", "1", "--cpu", "2", "--", "true"},
	} {
		if _, err := parseConfine(args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestConfineReadsAReadOnlySwitchAndTheScratchItLeavesWritable(t *testing.T) {
	request, err := parseConfine([]string{"--read-only", "--writable", "build", "--writable", "/tmp/scratch",
		"--temporary", "TMPDIR", "--", "dart", "test"})
	if err != nil {
		t.Fatal(err)
	}
	if !request.readOnly || !slices.Equal(request.writable, []string{"build", "/tmp/scratch"}) ||
		!slices.Equal(request.temporary, []string{"TMPDIR"}) || strings.Join(request.command, " ") != "dart test" {
		t.Errorf("parsed %+v", request)
	}
	for _, args := range [][]string{
		{"--writable", "build", "--", "true"}, {"--read-only", "--read-only", "--", "true"},
		{"--read-only", "--writable", "--", "true"}, {"--temporary", "TMPDIR", "--", "true"},
		{"--read-only", "--temporary", "a variable", "--", "true"},
	} {
		if _, err := parseConfine(args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestContractConfineKeepsNoCPUAccounting(t *testing.T) {
	for file, counters := range map[string][]string{
		"confine_linux.go": {"Getrusage"},
		"confine_other.go": {"UserTime", "SystemTime"},
	} {
		t.Run(file, func(t *testing.T) {
			source, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, counter := range counters {
				if strings.Contains(string(source), counter) {
					t.Errorf("confinement still measures CPU time with %s", counter)
				}
			}
		})
	}
}

func TestWriteConfineReportRecordsRequestedAppliedConfinement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request confineRequest
		outcome confineOutcome
		want    string
	}{
		{
			name:    "estate",
			request: confineRequest{readOnly: true},
			outcome: confineOutcome{readOnly: true},
			want:    `{"read_only":true}`,
		},
		{
			name:    "hosted_linux",
			request: confineRequest{readOnly: true, networkOff: true},
			outcome: confineOutcome{readOnly: true, offline: true},
			want:    `{"offline":true,"read_only":true}`,
		},
		{
			name:    "hosted_non_linux",
			request: confineRequest{readOnly: true, networkOff: true},
			outcome: confineOutcome{readOnly: false, offline: false},
			want:    `{"offline":false,"read_only":false}`,
		},
		{
			name:    "offline_only",
			request: confineRequest{networkOff: true},
			outcome: confineOutcome{offline: true},
			want:    `{"offline":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "confine.json")
			if err := writeConfineReport(path, tc.request, tc.outcome); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("report = %s, want %s", got, tc.want)
			}
		})
	}
}
