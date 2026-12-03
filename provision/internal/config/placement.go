package config

import (
	"fmt"
	"strings"
	"unicode"
)

// ApplyPlacement writes the cache placement this configuration resolves, which the bootstrap
// reads before any engine can: the root, each family's folder and the engines', one KEY=VALUE
// line each (systemd's environment.d form) under the variable that sets it. It returns the file
// written, or "" where it holds the placement already.
func (c *Config) ApplyPlacement(locations Locations) (string, error) {
	env, err := c.Env("host", locations, Runtime{})
	if err != nil {
		return "", err
	}
	engines, err := c.Engines()
	if err != nil {
		return "", err
	}
	lines := [][2]string{{EnvironmentName("cache.root"), env.Root}}
	for _, family := range env.Families {
		lines = append(lines, [2]string{EnvironmentName("cache." + family.Name + ".path"), family.Path})
	}
	content := "# Written by keroack-provision config apply from config.toml; edits belong there.\n"
	for _, line := range append(lines, [2]string{"KEROACK_ENGINE_CACHE", engines}) {
		if strings.ContainsFunc(line[1], unicode.IsControl) {
			return "", fmt.Errorf("the cache placement cannot hold %q on one line", line[1])
		}
		content += line[0] + "=" + line[1] + "\n"
	}
	return c.applyFile(locations.Placement, []byte(content))
}
