//go:build windows

package sccache

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type endpointRegistry struct {
	Protocol int               `json:"protocol"`
	Claims   map[string]uint16 `json:"claims"`
}

func endpointAuthority() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	if !validPath(root) {
		return "", fmt.Errorf("invalid native user endpoint authority")
	}
	return filepath.Join(root, "Keroack", "sccache-endpoints"), nil
}

func readRegistry(root string) (endpointRegistry, error) {
	registry := endpointRegistry{Protocol: Protocol, Claims: make(map[string]uint16)}
	err := readRecord(filepath.Join(root, "ports.json"), &registry)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return registry, err
	}
	if registry.Protocol != Protocol || registry.Claims == nil {
		return registry, fmt.Errorf("incompatible user-wide sccache endpoint authority")
	}
	return registry, nil
}

func endpointLayout(l Layout) (Layout, error) {
	var r endpointRecord
	err := readRecord(filepath.Join(l.VersionState, "endpoint.json"), &r)
	if errors.Is(err, os.ErrNotExist) {
		l.Port = 0
		return l, nil
	}
	if err != nil {
		return l, err
	}
	root, err := endpointAuthority()
	if err != nil {
		return l, err
	}
	registry, err := readRegistry(root)
	if err != nil {
		return l, err
	}
	if err := r.validate(l, registry.Claims); err != nil {
		return l, err
	}
	l.Port = r.Port
	return l, nil
}

// The per-user index reserves ports even while their servers are stopped. It is
// independent of catalog State and never reallocates another cache's reservation.
func reserveEndpoint(ctx context.Context, l Layout, root string) (Layout, endpointRecord, error) {
	var r endpointRecord
	if err := os.MkdirAll(root, 0700); err != nil {
		return l, r, err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return l, r, fmt.Errorf("invalid user-wide sccache endpoint directory")
	}
	gate, err := lockFile(ctx, filepath.Join(root, "entry"), true, true)
	if err != nil {
		return l, r, err
	}
	defer gate.Close()
	registry, err := readRegistry(root)
	if err != nil {
		return l, r, err
	}
	err = readRecord(filepath.Join(l.VersionState, "endpoint.json"), &r)
	if err == nil {
		if err := r.validate(l, registry.Claims); err != nil {
			return l, r, err
		}
		l.Port = r.Port
		return l, r, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return l, r, err
	}
	r = endpointRecord{Protocol: Protocol, Authority: l.VersionState, Port: registry.Claims[l.VersionState]}
	if r.Port == 0 {
		err = until(ctx, func() (bool, error) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				return false, err
			}
			defer listener.Close()
			port := uint16(listener.Addr().(*net.TCPAddr).Port)
			for _, used := range registry.Claims {
				if used == port {
					return false, nil
				}
			}
			r.Port = port
			registry.Claims[l.VersionState] = port
			if err := r.validate(l, registry.Claims); err != nil {
				return false, err
			}
			// Persist the global reservation before releasing the OS-selected port.
			return true, atomicRecord(filepath.Join(root, "ports.json"), registry)
		})
		if err != nil {
			return l, r, err
		}
	}
	if err := r.validate(l, registry.Claims); err != nil {
		return l, r, err
	}
	if err := atomicRecord(filepath.Join(l.VersionState, "endpoint.json"), r); err != nil {
		return l, r, err
	}
	l.Port = r.Port
	return l, r, nil
}

func endpointAddress(l Layout) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(l.Port)))
}

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func tcpOwner(ctx context.Context, port uint16) (uint32, error) {
	size := uint32(16 << 10)
	var pid uint32
	err := until(ctx, func() (bool, error) {
		if size < 4 || size > 16<<20 {
			return false, fmt.Errorf("invalid Windows TCP ownership table size")
		}
		body := make([]byte, size)
		result, _, _ := getExtendedTCPTable.Call(uintptr(unsafe.Pointer(&body[0])), uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, 3 /* TCP_TABLE_OWNER_PID_LISTENER */, 0)
		if syscall.Errno(result) == windows.ERROR_INSUFFICIENT_BUFFER {
			return false, nil
		}
		if result != 0 {
			return false, syscall.Errno(result)
		}
		var err error
		pid, err = listenerPID(body, port)
		return err == nil, err
	})
	return pid, err
}

func processStamp(pid uint32) (uint64, string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return 0, "", err
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return 0, "", fmt.Errorf("recorded sccache process is not alive: %v", err)
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, "", err
	}
	image := make([]uint16, 32768)
	size := uint32(len(image))
	if err := windows.QueryFullProcessImageName(handle, 0, &image[0], &size); err != nil {
		return 0, "", err
	}
	id, err := fileIdentity(windows.UTF16ToString(image[:size]), 0)
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime), id, err
}

func liveEvidence(ctx context.Context, l Layout) (Evidence, error) {
	var e Evidence
	id, held, err := leaseEvidence(filepath.Join(l.VersionState, "lifetime"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return e, err
	}
	e.LeaseIdentity, e.LifetimeLeaseHeld = id, held
	if l.Port == 0 {
		return e, nil
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", endpointAddress(l))
	if err != nil {
		return e, nil
	}
	_ = conn.Close()
	e.Connected = true
	var r endpointRecord
	if err := readRecord(filepath.Join(l.VersionState, "endpoint.json"), &r); err != nil {
		return e, err
	}
	if r.Protocol != Protocol || r.Authority != l.VersionState || r.Port != l.Port || r.PID == 0 {
		return e, nil
	}
	pid, err := tcpOwner(ctx, l.Port)
	if err != nil {
		return e, err
	}
	if pid != r.PID {
		return e, nil
	}
	created, image, err := processStamp(pid)
	if err != nil {
		return e, err
	}
	if created == r.Created && image == r.Image {
		e.EndpointIdentity = fmt.Sprintf("%d:%d:%s:%d", pid, created, image, r.Port)
	}
	return e, nil
}
