package sccache

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestManagedEnvironmentProtectsLifecycleAndStorage(t *testing.T) {
	c := cacheContext()
	c.Roots = append(c.Roots, absolute("other-repo"))
	layout, _ := c.Plan()
	inherited := []string{"PATH=/tools", "SCCACHE_RECACHE=1", "SCCACHE_START_SERVER=1", "SCCACHE_STARTUP_NOTIFY=/notify", "SCCACHE_DIR=/foreign", "SCCACHE_SERVER_PORT=4226", "SCCACHE_CONF=/foreign", "SCCACHE_S3_BUCKET=foreign", "SCCACHE_CLIENT_SIDE=0", "KEROACK_SCCACHE_ACTIVE=1"}
	client, err := clientEnvironment(c, layout, inherited)
	if err == nil || client != nil {
		t.Fatal("nested launcher was accepted")
	}
	inherited = inherited[:len(inherited)-1]
	client, err = clientEnvironment(c, layout, inherited)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PATH=/tools", "SCCACHE_RECACHE=1", "SCCACHE_CLIENT_SIDE=1", "SCCACHE_DIR=" + filepath.Join(layout.VersionState, "guard"), "SCCACHE_ERROR_LOG=" + filepath.Join(layout.VersionState, "guard", "no-daemon.log"), "SCCACHE_SERVER_UDS=" + layout.Socket, "KEROACK_SCCACHE_ACTIVE=1"} {
		if !slices.Contains(client, want) {
			t.Fatalf("client missing %s: %v", want, client)
		}
	}
	server, err := serverEnvironment(c, layout, inherited)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SCCACHE_START_SERVER=1", "SCCACHE_NO_DAEMON=1", "SCCACHE_IDLE_TIMEOUT=0", "SCCACHE_DIR=" + layout.Payload, "SCCACHE_BASEDIRS=" + strings.Join(c.Roots, string(filepath.ListSeparator)), "SCCACHE_CACHE_SIZE=1073741824"} {
		if !slices.Contains(server, want) {
			t.Fatalf("server missing %s: %v", want, server)
		}
	}
	for _, env := range [][]string{client, server} {
		for _, entry := range env {
			if strings.Contains(entry, "foreign") || strings.Contains(entry, "/notify") || strings.HasPrefix(entry, "SCCACHE_SERVER_PORT=") {
				t.Fatalf("inherited protected setting: %s", entry)
			}
		}
	}
	for _, entry := range server {
		for _, key := range []string{"SCCACHE_ERROR_LOG=", "SCCACHE_CLIENT_SIDE=", "KEROACK_SCCACHE_ACTIVE=", "SCCACHE_RECACHE="} {
			if strings.HasPrefix(entry, key) {
				t.Fatalf("client setting leaked to server: %s", entry)
			}
		}
	}
	for _, setting := range []string{"SCCACHE_LOG=", "SCCACHE_LOG=debug"} {
		if _, err := clientEnvironment(c, layout, []string{setting}); err == nil {
			t.Fatal("SCCACHE_LOG accepted")
		}
		if _, err := serverEnvironment(c, layout, []string{setting}); err == nil {
			t.Fatal("server accepted SCCACHE_LOG")
		}
	}
}

func TestStartupStatisticsRequireActualConfiguration(t *testing.T) {
	c := cacheContext()
	layout, _ := c.Plan()
	good := map[string]any{"version": c.Version, "cache_location": "Local disk: " + strconv.Quote(layout.Payload), "max_cache_size": c.BudgetBytes, "basedirs": []string{c.Roots[0] + "/"}, "effective_cache_mode": "ReadWrite"}
	body, _ := json.Marshal(good)
	if err := validateStatistics(body, c, layout); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"version", nil}, {"version", "other"}, {"effective_cache_mode", nil}, {"effective_cache_mode", "ReadOnly"}, {"cache_location", nil}, {"cache_location", "Local disk: /other"}, {"basedirs", nil}, {"basedirs", []string{"/foreign/"}}, {"max_cache_size", nil}, {"max_cache_size", 1},
	} {
		t.Run(tc.key+"="+stringValue(tc.value), func(t *testing.T) {
			changed := make(map[string]any)
			for k, v := range good {
				changed[k] = v
			}
			changed[tc.key] = tc.value
			body, _ := json.Marshal(changed)
			if err := validateStatistics(body, c, layout); err == nil {
				t.Fatalf("accepted invalid %s: %s", tc.key, body)
			}
		})
	}
	if err := validateStatistics([]byte("invalid"), c, layout); err == nil {
		t.Fatal("accepted malformed stats")
	}
}

func stringValue(value any) string { body, _ := json.Marshal(value); return string(body) }

func TestManagedCommandsRejectLifecycleAndUnsupportedOptions(t *testing.T) {
	for _, args := range [][]string{nil, {"--start-server"}, {"--stop-server"}, {"--dist-auth"}, {"--show-stats", "--server-port", "1"}, {"--show-stats", "--stats-format"}, {"--stats-format", "other"}} {
		if err := validateInvocation(args); err == nil {
			t.Fatalf("accepted unmanaged command %v", args)
		}
	}
	for _, args := range [][]string{{"compiler", "--stop-server"}, {"--show-stats", "--stats-format", "json"}, {"--zero-stats"}, {"--dist-status"}, {"--show-adv-stats"}, {"--version"}, {"-s"}, {"-z"}, {"-V"}, {"-h"}, {"--help"}, {"--show-stats", "--stats-format=json"}, {"--", "compiler", "--start-server"}} {
		if err := validateInvocation(args); err != nil {
			t.Fatalf("rejected supported command %v: %v", args, err)
		}
	}
}

func TestNativeWindowsEnvironmentProtectsCaseInsensitiveSettings(t *testing.T) {
	c := cacheContext()
	c.Realm = NativeWindows
	l, _ := c.Plan()
	// An unallocated endpoint is only used for validation before entering the gate.
	for _, client := range []bool{true, false} {
		for _, entry := range []string{"sccache_log=", "Sccache_Log=debug", "MISSING_EQUALS", "=value", "PATH=bad\x00value", "PATH=\xff"} {
			if _, err := managedEnvironment(c, l, []string{entry}, client); err == nil {
				t.Fatalf("accepted malformed or mode-disabling environment %q", entry)
			}
		}
		env, err := managedEnvironment(c, l, []string{"Path=C:\\tools", "sccache_server_port=4226", "sccache_s3_bucket=foreign", "sccache_startup_notify=foreign"}, client)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range env {
			if strings.Contains(entry, "foreign") || strings.HasPrefix(entry, "sccache_") || strings.HasPrefix(entry, "SCCACHE_SERVER_UDS=") {
				t.Fatalf("unprotected Windows environment: %v", env)
			}
		}
		if !slices.Contains(env, "SCCACHE_SERVER_PORT=0") || !slices.Contains(env, "Path=C:\\tools") {
			t.Fatalf("missing native endpoint/environment: %v", env)
		}
	}
	if _, err := clientEnvironment(c, l, []string{"keroack_sccache_active=1"}); err == nil {
		t.Fatal("case-insensitive recursion accepted")
	}
}

func TestWindowsStatisticsUseUpstreamNormalizedBaseDirectories(t *testing.T) {
	c := cacheContext()
	c.Realm = NativeWindows
	c.Roots = []string{`C:\Source\RÉPOİ`}
	// The test runs on Linux too: only the realm selects the native stats format.
	l, _ := cacheContext().Plan()
	good := map[string]any{"version": c.Version, "cache_location": "Local disk: " + strconv.Quote(l.Payload), "max_cache_size": c.BudgetBytes, "basedirs": []string{"c:/source/répoi\u0307/"}, "effective_cache_mode": "ReadWrite"}
	body, _ := json.Marshal(good)
	if err := validateStatistics(body, c, l); err != nil {
		t.Fatal(err)
	}
	good["basedirs"] = []string{"c:/source/rÉpoi\u0307/"}
	body, _ = json.Marshal(good)
	if err := validateStatistics(body, c, l); err == nil {
		t.Fatal("accepted a base directory without upstream Unicode normalization")
	}
}

func TestWindowsEnvironmentPreservesNativeDriveEntriesAndReservedPort(t *testing.T) {
	c := cacheContext()
	c.Realm = NativeWindows
	l, _ := c.Plan()
	l.Port = 43123
	for _, client := range []bool{true, false} {
		env, err := managedEnvironment(c, l, []string{`=C:=C:\work`, "sccache_server_port=4226"}, client)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(env, `=C:=C:\work`) || !slices.Contains(env, "SCCACHE_SERVER_PORT=43123") {
			t.Fatalf("native environment/endpoint lost: %v", env)
		}
	}
}
