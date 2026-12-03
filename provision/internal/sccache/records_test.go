package sccache

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func publication(c Context) Publication {
	return Publication{Protocol: Protocol, PhysicalCache: c.PhysicalCache, Version: c.Version, Realm: c.Realm, Executable: c.Executable}
}

func readiness(t *testing.T, c Context) (Readiness, Evidence) {
	t.Helper()
	layout, err := c.Plan()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := Endpoint{Network: "unix", Address: layout.Socket}
	if c.Realm == NativeWindows {
		endpoint = Endpoint{Network: "tcp", Address: "127.0.0.1:43210"}
	}
	r := Readiness{
		Protocol: Protocol, PhysicalCache: c.PhysicalCache, Version: c.Version, Realm: c.Realm,
		Payload: layout.Payload, BudgetBytes: c.BudgetBytes, Roots: append([]string{}, c.Roots...), Generation: "startup-token",
		Endpoint: endpoint, EndpointIdentity: "socket-file-or-reservation", LeaseIdentity: "lease-file",
		EffectiveCacheMode: "READ_WRITE",
	}
	return r, Evidence{LifetimeLeaseHeld: true, LeaseIdentity: r.LeaseIdentity, EndpointIdentity: r.EndpointIdentity, Connected: true}
}

func recordJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestPublicationBindsVerifiedExecutableAndContext(t *testing.T) {
	c := cacheContext()
	p := publication(c)
	got, err := ParsePublication(append(recordJSON(t, p), '\n'), c)
	if err != nil || got != p {
		t.Fatalf("publication round trip: %+v, %v", got, err)
	}
	for _, test := range []struct {
		name   string
		change func(*Publication)
	}{
		{"incompatible protocol", func(p *Publication) { p.Protocol++ }},
		{"another cache", func(p *Publication) { p.PhysicalCache = absolute("other") }},
		{"another version", func(p *Publication) { p.Version = "0.20.0" }},
		{"another realm", func(p *Publication) { p.Realm = DesktopLinux }},
		{"another executable", func(p *Publication) { p.Executable.Path = absolute("other", "sccache") }},
		{"changed digest", func(p *Publication) { p.Executable.SHA256 = strings.Repeat("b", 64) }},
		{"replaced executable", func(p *Publication) { p.Executable.FileID = "new-inode" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := p
			test.change(&bad)
			if err := bad.Validate(c); err == nil {
				t.Fatal("foreign/stale publication accepted")
			}
			if _, err := ParsePublication(recordJSON(t, bad), c); err == nil {
				t.Fatal("parser accepted foreign/stale publication")
			}
		})
	}
	c.Executable.FileID = ""
	p.Executable = c.Executable
	if err := p.Validate(c); err == nil {
		t.Fatal("invalid expected context accepted")
	}
}

func TestReadinessRequiresLiveLeaseEndpointIdentityAndConnection(t *testing.T) {
	c := cacheContext()
	r, e := readiness(t, c)
	got, err := ParseReadiness(recordJSON(t, r), c, e)
	if err != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("ready round trip: %+v, %v", got, err)
	}
	// A server every invocation of which came from outside a checkout serves no root.
	rootless := r
	rootless.Roots = []string{}
	if got, err := ParseReadiness(recordJSON(t, rootless), c, e); err != nil || !reflect.DeepEqual(got, rootless) {
		t.Fatalf("a readiness without roots: %+v, %v", got, err)
	}
	for _, test := range []struct {
		name   string
		change func(*Evidence)
	}{
		{"no lifetime owner", func(e *Evidence) { e.LifetimeLeaseHeld = false }},
		{"missing lease identity", func(e *Evidence) { e.LeaseIdentity = "" }},
		{"replaced lease", func(e *Evidence) { e.LeaseIdentity = "other-file" }},
		{"missing endpoint identity", func(e *Evidence) { e.EndpointIdentity = "" }},
		{"replaced endpoint", func(e *Evidence) { e.EndpointIdentity = "other-socket" }},
		{"no connection", func(e *Evidence) { e.Connected = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := e
			test.change(&bad)
			if err := r.Validate(c, bad); err == nil {
				t.Fatal("readiness inferred from partial evidence")
			}
			if _, err := ParseReadiness(recordJSON(t, r), c, bad); err == nil {
				t.Fatal("parser inferred readiness from partial evidence")
			}
		})
	}
	for _, test := range []struct {
		name   string
		change func(*Readiness)
	}{
		{"incompatible protocol", func(r *Readiness) { r.Protocol++ }},
		{"foreign cache", func(r *Readiness) { r.PhysicalCache = absolute("other") }},
		{"foreign version", func(r *Readiness) { r.Version = "0.20.0" }},
		{"foreign realm", func(r *Readiness) { r.Realm = DesktopLinux }},
		// A server of the earlier layout, storing beside the family's folder, is replaced.
		{"versioned payload", func(r *Readiness) { r.Payload = c.PhysicalCache + ".v" + c.Version }},
		{"no generation", func(r *Readiness) { r.Generation = "" }},
		{"invalid generation", func(r *Readiness) { r.Generation = "broken\n" }},
		{"null roots", func(r *Readiness) { r.Roots = nil }},
		{"invalid root", func(r *Readiness) { r.Roots = []string{"relative"} }},
		{"no endpoint identity", func(r *Readiness) { r.EndpointIdentity = "" }},
		{"no lease identity", func(r *Readiness) { r.LeaseIdentity = "" }},
		{"absent-server mode", func(r *Readiness) { r.EffectiveCacheMode = "" }},
		{"read-only mode", func(r *Readiness) { r.EffectiveCacheMode = "READ_ONLY" }},
		{"wrong endpoint network", func(r *Readiness) { r.Endpoint.Network = "tcp" }},
		{"unowned endpoint", func(r *Readiness) { r.Endpoint.Address = absolute("other.sock") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := r
			test.change(&bad)
			if err := bad.Validate(c, e); err == nil {
				t.Fatal("invalid readiness accepted")
			}
			if _, err := ParseReadiness(recordJSON(t, bad), c, e); err == nil {
				t.Fatal("parser accepted invalid readiness")
			}
		})
	}
	r.Generation = "\xff"
	if err := r.Validate(c, e); err == nil {
		t.Fatal("invalid UTF-8 in-memory record accepted")
	}
	c.PhysicalCache = ""
	if err := r.Validate(c, e); err == nil {
		t.Fatal("invalid expected context accepted")
	}
}

func TestStartupChecksRootsAndBudgetWithoutRestartingForNewRepositories(t *testing.T) {
	c := cacheContext()
	c.Roots = []string{absolute("b"), absolute("a")}
	r, e := readiness(t, c)
	r.Roots = []string{absolute("b"), absolute("a"), absolute("a")}
	if err := r.ValidateStartup(c, e); err != nil {
		t.Fatalf("same root set rejected: %v", err)
	}
	if !reflect.DeepEqual(c.Roots, []string{absolute("b"), absolute("a")}) || !reflect.DeepEqual(r.Roots, []string{absolute("b"), absolute("a"), absolute("a")}) {
		t.Fatal("validation mutated supplied roots or readiness record")
	}
	c.Roots = []string{absolute("new-repo")}
	if err := r.Validate(c, e); err != nil {
		t.Fatalf("healthy server must keep startup roots until restart: %v", err)
	}
	if err := r.ValidateStartup(c, e); err == nil {
		t.Fatal("startup accepted incorrect base directories")
	}
	r.Roots = c.Roots
	r.BudgetBytes++
	if err := r.ValidateStartup(c, e); err == nil {
		t.Fatal("startup accepted incorrect budget")
	}
	r.BudgetBytes = c.BudgetBytes
	e.LifetimeLeaseHeld = false
	if err := r.ValidateStartup(c, e); err == nil {
		t.Fatal("startup skipped live readiness evidence")
	}
	// A healthy same-version owner can have been started by another catalog's binary.
	e.LifetimeLeaseHeld = true
	c.Executable.Path = absolute("another-catalog", "sccache")
	c.Executable.FileID = "other-file"
	if err := r.Validate(c, e); err != nil {
		t.Fatalf("same-version catalog owner rejected: %v", err)
	}
}

func TestStartupAcceptsToolDefaultBudget(t *testing.T) {
	c := cacheContext()
	c.BudgetBytes = 0
	r, e := readiness(t, c)
	r.BudgetBytes = 10 << 30
	if err := r.ValidateStartup(c, e); err != nil {
		t.Fatalf("tool default budget rejected when no budget was requested: %v", err)
	}
}

func TestWindowsReadinessRequiresRecordedLoopbackEndpoint(t *testing.T) {
	c := cacheContext()
	c.Realm = NativeWindows
	r, e := readiness(t, c)
	for _, address := range []string{"127.0.0.1:1", "127.0.0.1:65535", "[::1]:43210"} {
		r.Endpoint.Address = address
		if err := r.Validate(c, e); err != nil {
			t.Fatalf("loopback %q rejected: %v", address, err)
		}
	}
	for _, address := range []string{"", "localhost:43210", "0.0.0.0:43210", "192.0.2.1:43210", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:-1", "127.0.0.1:foo", "[::]:43210", "[::1%lo]:43210"} {
		r.Endpoint.Address = address
		if err := r.Validate(c, e); err == nil {
			t.Fatalf("unreserved/non-loopback endpoint %q accepted", address)
		}
	}
	r.Endpoint = Endpoint{Network: "unix", Address: absolute("server.sock")}
	if err := r.Validate(c, e); err == nil {
		t.Fatal("Windows accepted Unix endpoint")
	}
}

func TestRecordParsingRejectsMalformedAmbiguousAndIncompleteRecords(t *testing.T) {
	c := cacheContext()
	r, e := readiness(t, c)
	for _, value := range []any{publication(c), r} {
		body := recordJSON(t, value)
		for name, bad := range map[string][]byte{
			"empty":              nil,
			"truncated":          body[:len(body)-1],
			"null":               []byte("null"),
			"empty object":       []byte("{}"),
			"unknown field":      append([]byte(`{"unknown":true,`), body[1:]...),
			"duplicate field":    append([]byte(`{"protocol":1,`), body[1:]...),
			"case-folded field":  bytes.Replace(body, []byte(`"protocol"`), []byte(`"Protocol"`), 1),
			"missing field":      bytes.Replace(body, []byte(`"protocol":1,`), nil, 1),
			"trailing record":    append(append([]byte{}, body...), body...),
			"oversized":          append([]byte(strings.Repeat(" ", 64<<10)), body...),
			"invalid UTF-8":      bytes.Replace(body, []byte("0.19.0"), []byte("0.19.0\xff"), 1),
			"unpaired surrogate": bytes.Replace(body, []byte("0.19.0"), []byte(`0.19.0\ud800`), 1),
		} {
			t.Run(name, func(t *testing.T) {
				switch value.(type) {
				case Publication:
					if _, err := ParsePublication(bad, c); err == nil {
						t.Fatalf("publication parser accepted %s", name)
					}
				case Readiness:
					if _, err := ParseReadiness(bad, c, e); err == nil {
						t.Fatalf("readiness parser accepted %s", name)
					}
				}
			})
		}
	}
}
