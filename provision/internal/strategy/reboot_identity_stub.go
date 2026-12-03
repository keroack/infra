//go:build !windows

package strategy

import (
	"strconv"
	"time"
)

var nonWindowsProcessBoot = time.Now()

func currentBootIdentity() (bootIdentity, error) {
	uptime := time.Since(nonWindowsProcessBoot)
	return bootIdentity{
		Marker:            "non-windows-process-" + strconv.FormatInt(nonWindowsProcessBoot.UnixNano(), 10),
		StartedAtUnixNano: nonWindowsProcessBoot.UnixNano(),
		UptimeMillis:      uint64(uptime / time.Millisecond),
	}, nil
}
