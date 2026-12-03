//go:build windows

package win32

import (
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func LocalAppData() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
}

func RoamingAppData() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
}

func ProgramData() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
}

func Profile() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
}

// Documents resolves the Known Folder rather than joining USERPROFILE, because
// the folder is redirected to OneDrive on a machine signed in to it, and the
// PowerShell profiles live under the redirected path.
func Documents() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Documents, 0)
}

func SetUserEnvironment(name, value string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(name, value)
}

func GetUserEnvironment(name string) (EnvironmentValue, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		return EnvironmentValue{}, err
	}
	defer key.Close()
	value, kind, err := key.GetStringValue(name)
	if err == registry.ErrNotExist {
		return EnvironmentValue{}, nil
	}
	if err != nil {
		return EnvironmentValue{}, err
	}
	return EnvironmentValue{Value: value, Kind: kind, Exists: true}, nil
}

func RestoreUserEnvironment(name string, value EnvironmentValue) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if !value.Exists {
		err := key.DeleteValue(name)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	if value.Kind == registry.EXPAND_SZ {
		return key.SetExpandStringValue(name, value.Value)
	}
	return key.SetStringValue(name, value.Value)
}

func PrependUserPath(entries []string) error {
	if len(entries) == 0 {
		return nil
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	current, _, err := key.GetStringValue("Path")
	if err != nil && err != registry.ErrNotExist {
		return err
	}
	parts := splitPath(current)
	seen := map[string]struct{}{}
	var merged []string
	for _, entry := range entries {
		normalized := strings.TrimRight(entry, `\`)
		fold := strings.ToLower(normalized)
		if _, ok := seen[fold]; ok {
			continue
		}
		seen[fold] = struct{}{}
		merged = append(merged, normalized)
	}
	for _, part := range parts {
		fold := strings.ToLower(strings.TrimRight(part, `\`))
		if _, ok := seen[fold]; ok {
			continue
		}
		seen[fold] = struct{}{}
		merged = append(merged, part)
	}
	return key.SetStringValue("Path", strings.Join(merged, ";"))
}

func splitPath(value string) []string {
	if value == "" {
		return nil
	}
	var parts []string
	for _, part := range strings.Split(value, ";") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}
