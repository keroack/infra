package config

import (
	"strings"
	"testing"
)

// The catalogs a discovery pass reads are snapshots: exact bytes plus where they came from, and
// the raw digest catalog-scoped state keys itself by.
func TestACatalogSnapshotsDigestIsFullHex(t *testing.T) {
	first := CatalogSnapshot{Holder: "/own", Source: "/own/provision/catalog.json",
		Bytes: []byte(`{"artifacts":[{"id":"tool","sha256":"` + strings.Repeat("1", 64) + `"}]}`)}
	if len(first.Digest()) != 64 || strings.ContainsAny(first.Digest(), "ghijklmnopqrstuvwxyz") {
		t.Errorf("a snapshot's digest is not full hex: %q", first.Digest())
	}
}
