package sccache

import (
	"encoding/binary"
	"testing"
)

func TestEndpointReservationsRejectSplitOrForeignAuthorities(t *testing.T) {
	l, _ := cacheContext().Plan()
	good := endpointRecord{Protocol: Protocol, Authority: l.VersionState, Port: 43123}
	claims := map[string]uint16{l.VersionState: good.Port}
	if err := good.validate(l, claims); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*endpointRecord, map[string]uint16){
		func(r *endpointRecord, _ map[string]uint16) { r.Protocol++ },
		func(r *endpointRecord, _ map[string]uint16) { r.Authority += "-foreign" },
		func(r *endpointRecord, _ map[string]uint16) { r.Port = 0 },
		func(r *endpointRecord, _ map[string]uint16) { r.PID = 1 },
		func(r *endpointRecord, _ map[string]uint16) { r.Created = 1 },
		func(_ *endpointRecord, c map[string]uint16) { c[absolute("other-cache")] = good.Port },
		func(_ *endpointRecord, c map[string]uint16) { c[l.VersionState]++ },
		func(_ *endpointRecord, c map[string]uint16) { c["relative"] = 1 },
	} {
		r := good
		c := map[string]uint16{l.VersionState: good.Port}
		change(&r, c)
		if err := r.validate(l, c); err == nil {
			t.Fatalf("accepted inconsistent endpoint: %+v, %v", r, c)
		}
	}
}

func TestTCPTableRequiresExactIPv4ListenerAndOwningProcess(t *testing.T) {
	body := make([]byte, 4+24)
	binary.LittleEndian.PutUint32(body, 1)
	binary.LittleEndian.PutUint32(body[4:], 2) // LISTEN
	copy(body[8:], []byte{127, 0, 0, 1})
	binary.BigEndian.PutUint16(body[12:], 43123)
	binary.LittleEndian.PutUint32(body[24:], 789)
	pid, err := listenerPID(body, 43123)
	if err != nil || pid != 789 {
		t.Fatalf("lost native owner: %d, %v", pid, err)
	}
	for _, offset := range []int{4, 8, 12} {
		changed := append([]byte(nil), body...)
		changed[offset] ^= 1
		if pid, err := listenerPID(changed, 43123); err != nil || pid != 0 {
			t.Fatalf("accepted foreign/non-listener row: %d, %v", pid, err)
		}
	}
	for _, bad := range [][]byte{nil, body[:3], body[:27], append([]byte{255, 255, 255, 255}, body[4:]...)} {
		if _, err := listenerPID(bad, 43123); err == nil {
			t.Fatal("accepted malformed native TCP table")
		}
	}
	duplicate := append(append([]byte(nil), body...), body[4:]...)
	binary.LittleEndian.PutUint32(duplicate, 2)
	if _, err := listenerPID(duplicate, 43123); err == nil {
		t.Fatal("accepted ambiguous endpoint ownership")
	}
}
