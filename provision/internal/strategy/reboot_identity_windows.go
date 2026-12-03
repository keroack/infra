//go:build windows

package strategy

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func currentBootIdentity() (bootIdentity, error) {
	// LastBootUpTime is also PowerShell Restart-Computer's reboot boundary.
	// Uptime is diagnostic: a delayed retry can exceed the previous boot's uptime.
	// https://learn.microsoft.com/windows/win32/cimwin32prov/win32-operatingsystem#lastbootuptime
	// https://learn.microsoft.com/windows/win32/api/sysinfoapi/nf-sysinfoapi-gettickcount64
	systemDirectory, err := windows.GetSystemDirectory()
	if err != nil {
		return bootIdentity{}, err
	}
	powerShell := filepath.Join(systemDirectory, "WindowsPowerShell", "v1.0", "powershell.exe")
	command := "$boot=(Get-CimInstance -ClassName Win32_OperatingSystem -ErrorAction Stop).LastBootUpTime; [Console]::Out.Write(([DateTimeOffset]$boot).ToUnixTimeMilliseconds().ToString([Globalization.CultureInfo]::InvariantCulture))"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, runErr := boundedProbe(ctx, powerShell, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command})
	if runErr != nil || result.ExitCode != 0 {
		if runErr != nil {
			return bootIdentity{}, runErr
		}
		return bootIdentity{}, fmt.Errorf("Windows boot-time query exited %d: %s", result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	marker := strings.TrimSpace(result.Stdout)
	startedMillis, err := strconv.ParseInt(marker, 10, 64)
	if err != nil || startedMillis <= 0 || startedMillis > math.MaxInt64/int64(time.Millisecond) {
		return bootIdentity{}, fmt.Errorf("Windows boot-time query returned invalid output")
	}
	uptime := windows.DurationSinceBoot()
	return bootIdentity{
		Marker:            marker,
		StartedAtUnixNano: startedMillis * int64(time.Millisecond),
		UptimeMillis:      uint64(uptime / time.Millisecond),
	}, nil
}
