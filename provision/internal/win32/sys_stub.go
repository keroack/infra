//go:build !windows

package win32

import "fmt"

func LocalAppData() (string, error) {
	return "", fmt.Errorf("Known Folders require Windows")
}

func RoamingAppData() (string, error) {
	return "", fmt.Errorf("Known Folders require Windows")
}

func ProgramData() (string, error) {
	return "", fmt.Errorf("Known Folders require Windows")
}

func Profile() (string, error) {
	return "", fmt.Errorf("Known Folders require Windows")
}

func Documents() (string, error) {
	return "", fmt.Errorf("Known Folders require Windows")
}

func SetUserEnvironment(name, value string) error {
	return fmt.Errorf("user environment requires Windows")
}

func GetUserEnvironment(name string) (EnvironmentValue, error) {
	return EnvironmentValue{}, fmt.Errorf("user environment requires Windows")
}

func RestoreUserEnvironment(name string, value EnvironmentValue) error {
	return fmt.Errorf("user environment requires Windows")
}

func PrependUserPath(entries []string) error {
	return fmt.Errorf("user PATH requires Windows")
}
