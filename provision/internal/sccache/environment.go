package sccache

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Native gap: sccache's configuration merge has no protected-settings or client-only switch.
// Rebuild its environment so storage providers, logging and internal startup cannot override the protocol.
func managedEnvironment(c Context, l Layout, inherited []string, client bool) ([]string, error) {
	env := make([]string, 0, len(inherited)+10)
	for _, entry := range inherited {
		key, _, found := strings.Cut(entry, "=")
		if c.Realm == NativeWindows {
			// Windows carries per-drive working directories as =C:=<path>.
			drive := len(entry) >= 4 && entry[0] == '=' && ((entry[1] >= 'A' && entry[1] <= 'Z') || (entry[1] >= 'a' && entry[1] <= 'z')) && entry[2:4] == ":="
			if (!found || key == "") && !drive || !utf8.ValidString(entry) || strings.ContainsRune(entry, 0) {
				return nil, fmt.Errorf("malformed managed environment entry")
			}
			key = strings.ToUpper(key)
		}
		if key == "SCCACHE_LOG" {
			return nil, fmt.Errorf("SCCACHE_LOG disables managed client-side mode")
		}
		if key == "KEROACK_SCCACHE_ACTIVE" {
			if client {
				return nil, fmt.Errorf("recursive managed sccache invocation")
			}
			continue
		}
		if !strings.HasPrefix(key, "SCCACHE_") {
			env = append(env, entry)
			continue
		}
		if client {
			switch key {
			case "SCCACHE_RECACHE", "SCCACHE_C_CUSTOM_CACHE_BUSTER", "SCCACHE_RUSTC_CUSTOM_CACHE_BUSTER":
				env = append(env, entry)
			}
		}
	}
	if l.Socket == "" {
		env = append(env, "SCCACHE_SERVER_PORT="+strconv.Itoa(int(l.Port)))
	} else {
		env = append(env, "SCCACHE_SERVER_UDS="+l.Socket)
	}
	env = append(env, "SCCACHE_CONF="+filepath.Join(l.VersionState, "config"), "SCCACHE_CACHED_CONF="+filepath.Join(l.VersionState, "config"))
	if client {
		guard := filepath.Join(l.VersionState, "guard")
		env = append(env, "SCCACHE_CLIENT_SIDE=1", "SCCACHE_DIR="+guard, "SCCACHE_ERROR_LOG="+filepath.Join(guard, "no-daemon.log"), "KEROACK_SCCACHE_ACTIVE=1")
	} else {
		env = append(env, "SCCACHE_START_SERVER=1", "SCCACHE_NO_DAEMON=1", "SCCACHE_IDLE_TIMEOUT=0", "SCCACHE_LOCAL_RW_MODE=READ_WRITE", "SCCACHE_DIR="+l.Payload, "SCCACHE_BASEDIRS="+strings.Join(c.Roots, string(filepath.ListSeparator)))
		if c.BudgetBytes != 0 {
			env = append(env, "SCCACHE_CACHE_SIZE="+strconv.FormatUint(c.BudgetBytes, 10))
		}
	}
	return env, nil
}

func clientEnvironment(c Context, l Layout, inherited []string) ([]string, error) {
	return managedEnvironment(c, l, inherited, true)
}
func serverEnvironment(c Context, l Layout, inherited []string) ([]string, error) {
	return managedEnvironment(c, l, inherited, false)
}

func validateStatistics(body []byte, c Context, l Layout) error {
	var stats struct {
		Version  string   `json:"version"`
		Location string   `json:"cache_location"`
		Budget   *uint64  `json:"max_cache_size"`
		Roots    []string `json:"basedirs"`
		Mode     string   `json:"effective_cache_mode"`
	}
	if err := json.Unmarshal(body, &stats); err != nil {
		return fmt.Errorf("invalid sccache statistics: %w", err)
	}
	roots := slices.Clone(c.Roots)
	for i, root := range roots {
		if c.Realm == NativeWindows {
			root = strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(root, `\`, "/"), "İ", "i\u0307"))
		}
		roots[i] = strings.TrimRight(root, "/") + "/"
	}
	slices.Sort(roots)
	slices.Sort(stats.Roots)
	if stats.Version != c.Version || stats.Location != "Local disk: "+strconv.Quote(l.Payload) || stats.Mode != "ReadWrite" || stats.Budget == nil || *stats.Budget == 0 || (c.BudgetBytes != 0 && *stats.Budget != c.BudgetBytes) || !slices.Equal(slices.Compact(roots), slices.Compact(stats.Roots)) {
		return fmt.Errorf("sccache statistics lack expected version, local payload, base directories, budget or read/write mode")
	}
	return nil
}
