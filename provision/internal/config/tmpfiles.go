package config

import (
	"path/filepath"
	"strconv"
)

// engineAge is how long an engine build stays unused before systemd-tmpfiles removes it.
const engineAge = "14d"

// UserSystemd says whether the platform's user has systemd run the user's units and tmpfiles
// rules.
func (c *Config) UserSystemd() bool {
	policy, err := c.Facts.policy()
	return err == nil && policy.UserSystemd
}

// ApplyTmpfiles writes the user's systemd-tmpfiles rules, which age out by access time the
// entries that stand alone: each Aged family's past its max-age, and the engine builds. An
// extracted Go beside the engines works only whole, so its rule excludes it. It returns the file
// written, or "" where the platform's user ages nothing or the rules are already there.
func (c *Config) ApplyTmpfiles(locations Locations) (string, error) {
	configHome := c.Facts.XDGConfigHome
	if configHome == "" && absolute(c.Facts.Platform, c.Facts.Home) {
		configHome = join(c.Facts.Platform, c.Facts.Home, ".config")
	}
	if !c.UserSystemd() || configHome == "" {
		return "", nil
	}
	content := "# Written by keroack-provision config apply from config.toml; edits belong there.\n" +
		"# Each entry here stands alone, so systemd-tmpfiles ages it by its own access time.\n"
	for _, family := range Families {
		age := c.String("cache." + family.Name + ".max-age")
		if !family.Cleanup.Ages() || age == "" {
			continue
		}
		resolved, err := c.Family(family, locations)
		if err != nil {
			return "", err
		}
		content += "e " + strconv.Quote(resolved.Path) + " - - - " + age + "\n"
	}
	engines, err := c.Engines()
	if err != nil {
		return "", err
	}
	content += "e " + strconv.Quote(engines) + " - - - " + engineAge + "\n" +
		"x " + strconv.Quote(join(c.Facts.Platform, engines, "go-*")) + "\n"
	path := filepath.Join(configHome, "user-tmpfiles.d", "keroack-cache.conf")
	return c.applyFile(path, []byte(content))
}
