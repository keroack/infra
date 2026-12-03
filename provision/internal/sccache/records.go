package sccache

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
)

const Protocol = 1

const maxRecordBytes = 64 << 10

// Records use encoding/json.Marshal's canonical representation, with optional outer whitespace.
type Publication struct {
	Protocol      int                `json:"protocol"`
	PhysicalCache string             `json:"physical_cache"`
	Version       string             `json:"version"`
	Realm         Realm              `json:"realm"`
	Executable    ExecutableIdentity `json:"executable"`
}

type Endpoint struct {
	Network string `json:"network"`
	Address string `json:"address"`
}

type Readiness struct {
	Protocol           int      `json:"protocol"`
	PhysicalCache      string   `json:"physical_cache"`
	Version            string   `json:"version"`
	Realm              Realm    `json:"realm"`
	Payload            string   `json:"payload"`
	BudgetBytes        uint64   `json:"budget_bytes"`
	Roots              []string `json:"roots"`
	Generation         string   `json:"generation"`
	Endpoint           Endpoint `json:"endpoint"`
	EndpointIdentity   string   `json:"endpoint_identity"`
	LeaseIdentity      string   `json:"lease_identity"`
	EffectiveCacheMode string   `json:"effective_cache_mode"`
}

// Evidence must come from live checks inside the entry/in-use lease protocol.
// Stored records, process IDs and successful connections alone do not supply it.
type Evidence struct {
	LifetimeLeaseHeld bool
	LeaseIdentity     string
	EndpointIdentity  string
	Connected         bool
}

func (p Publication) Validate(c Context) error {
	if _, err := c.Plan(); err != nil {
		return err
	}
	if p.Protocol != Protocol || p.PhysicalCache != c.PhysicalCache || p.Version != c.Version || p.Realm != c.Realm || p.Executable != c.Executable {
		return fmt.Errorf("incompatible sccache publication identity or protocol")
	}
	return nil
}

// Validate checks attachment evidence, without treating a new invocation's roots
// or budget as a reason to replace an already healthy same-version server.
func (r Readiness) Validate(c Context, e Evidence) error {
	layout, err := c.Plan()
	if err != nil {
		return err
	}
	if r.Protocol != Protocol || r.PhysicalCache != c.PhysicalCache || r.Version != c.Version || r.Realm != c.Realm || r.Payload != layout.Payload {
		return fmt.Errorf("incompatible sccache readiness identity or protocol")
	}
	if !validText(r.Generation) || !recorded(r.Roots) || !validText(r.EndpointIdentity) || !validText(r.LeaseIdentity) || r.EffectiveCacheMode != "READ_WRITE" {
		return fmt.Errorf("incomplete sccache readiness record or ineffective cache mode")
	}
	if layout.Socket != "" {
		if r.Endpoint.Network != "unix" || r.Endpoint.Address != layout.Socket {
			return fmt.Errorf("sccache endpoint is not the managed filesystem socket")
		}
	} else {
		address, err := netip.ParseAddrPort(r.Endpoint.Address)
		if r.Endpoint.Network != "tcp" || err != nil || !address.Addr().IsLoopback() || address.Addr().Zone() != "" || address.Port() == 0 {
			return fmt.Errorf("sccache endpoint requires a reserved loopback address and port")
		}
	}
	if !e.LifetimeLeaseHeld || e.LeaseIdentity != r.LeaseIdentity || e.EndpointIdentity != r.EndpointIdentity || !e.Connected {
		return fmt.Errorf("sccache readiness requires live lifetime ownership, matching endpoint identity and a connection")
	}
	return nil
}

// ValidateStartup additionally checks the configuration observed from the newly
// started server, before the launcher publishes its ready record.
func (r Readiness) ValidateStartup(c Context, e Evidence) error {
	if err := r.Validate(c, e); err != nil {
		return err
	}
	want, got := slices.Clone(c.Roots), slices.Clone(r.Roots)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(slices.Compact(want), slices.Compact(got)) || (c.BudgetBytes != 0 && r.BudgetBytes != c.BudgetBytes) {
		return fmt.Errorf("sccache startup base directories or budget do not match")
	}
	return nil
}

// decodeRecord uses the same canonical-JSON contract as managed ownership records.
// This rejects duplicate/unknown/case-folded keys and missing fields, which the
// permissive encoding/json decoder otherwise accepts, without a second parser.
func decodeRecord(body []byte, value any) error {
	if len(body) > maxRecordBytes {
		return fmt.Errorf("oversized sccache record")
	}
	if err := json.Unmarshal(body, value); err != nil {
		return fmt.Errorf("malformed sccache record: %w", err)
	}
	canonical, err := json.Marshal(value)
	if err != nil || !bytes.Equal(bytes.TrimSpace(body), canonical) {
		return fmt.Errorf("noncanonical or incomplete sccache record")
	}
	return nil
}

func ParsePublication(body []byte, c Context) (Publication, error) {
	var record Publication
	if err := decodeRecord(body, &record); err != nil {
		return Publication{}, err
	}
	if err := record.Validate(c); err != nil {
		return Publication{}, err
	}
	return record, nil
}

func ParseReadiness(body []byte, c Context, e Evidence) (Readiness, error) {
	var record Readiness
	if err := decodeRecord(body, &record); err != nil {
		return Readiness{}, err
	}
	if err := record.Validate(c, e); err != nil {
		return Readiness{}, err
	}
	return record, nil
}
