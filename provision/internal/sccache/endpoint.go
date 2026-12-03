package sccache

import (
	"encoding/binary"
	"fmt"
)

type endpointRecord struct {
	Protocol  int    `json:"protocol"`
	Authority string `json:"authority"`
	Port      uint16 `json:"port"`
	PID       uint32 `json:"pid"`
	Created   uint64 `json:"created"`
	Image     string `json:"image"`
}

func (r endpointRecord) validate(l Layout, claims map[string]uint16) error {
	if r.Protocol != Protocol || r.Authority != l.VersionState || r.Port == 0 || claims[r.Authority] != r.Port || (r.PID == 0) != (r.Created == 0) || (r.PID == 0) != (r.Image == "") {
		return fmt.Errorf("inconsistent managed sccache endpoint reservation")
	}
	seen := make(map[uint16]bool)
	for authority, port := range claims {
		if !validPath(authority) || port == 0 || seen[port] {
			return fmt.Errorf("invalid or conflicting user-wide sccache endpoint reservations")
		}
		seen[port] = true
	}
	return nil
}

// Native gap: Go has no Windows TCP listener owner query. Decode the documented
// MIB_TCPTABLE_OWNER_PID rows returned by GetExtendedTcpTable, without unsafe casts.
func listenerPID(body []byte, port uint16) (uint32, error) {
	if len(body) < 4 || uint64(binary.LittleEndian.Uint32(body)) > uint64((len(body)-4)/24) {
		return 0, fmt.Errorf("malformed Windows TCP ownership table")
	}
	var pid uint32
	for i, count := 0, int(binary.LittleEndian.Uint32(body)); i < count; i++ {
		row := body[4+i*24 : 4+(i+1)*24]
		if binary.LittleEndian.Uint32(row) == 2 && string(row[4:8]) == "\x7f\x00\x00\x01" && binary.BigEndian.Uint16(row[8:10]) == port {
			if pid != 0 {
				return 0, fmt.Errorf("ambiguous Windows TCP ownership")
			}
			pid = binary.LittleEndian.Uint32(row[20:24])
		}
	}
	return pid, nil
}
