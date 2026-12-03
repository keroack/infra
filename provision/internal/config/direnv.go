package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/keroack/infra/provision/internal/platform"
)

// ApplyDirenv writes direnv's direnv.toml whole: bash_path, the platform's Bash 5 by absolute
// path, so that direnv never looks bash up on PATH, and the whitelist of the directories whose
// .envrc direnv loads without `direnv allow`: direnv.allow's, each ending with the target's
// separator, since direnv matches a prefix as a string, or while that is empty the one the file
// holds, as written. Every other key is dropped. It returns the file written, or "" when it wrote
// none, as where the file holds it already.
func (c *Config) ApplyDirenv() (string, error) {
	configHome := c.Facts.XDGConfigHome
	if configHome == "" && absolute(c.Facts.Platform, c.Facts.Home) {
		configHome = join(c.Facts.Platform, c.Facts.Home, ".config")
	}
	if configHome == "" {
		return "", nil
	}
	policy, err := c.Facts.policy()
	if err != nil {
		return "", err
	}
	_, architecture, _ := strings.Cut(c.Facts.Platform, "-")
	bash, err := policy.Bash(c.Facts.pathFacts(), platform.Architecture(architecture))
	if err != nil {
		return "", err
	}
	path := filepath.Join(configHome, "direnv", "direnv.toml")
	var held struct {
		Whitelist struct {
			Prefix []string `toml:"prefix"`
			Exact  []string `toml:"exact"`
		} `toml:"whitelist"`
	}
	if c.String("direnv.allow") != "" {
		for _, directory := range c.List("direnv.allow") {
			if !absolute(c.Facts.Platform, directory) {
				return "", fmt.Errorf("direnv.allow: %s is not an absolute directory", directory)
			}
			if separator := strings.Trim(policy.JoinPath("a", "b"), "ab"); !strings.HasSuffix(directory, separator) {
				directory += separator
			}
			held.Whitelist.Prefix = append(held.Whitelist.Prefix, directory)
		}
	} else if _, err := toml.DecodeFile(path, &held); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	content := "[global]\nbash_path = " + StringValue(bash).Literal() + "\n"
	if whitelist := arrayLine("prefix", held.Whitelist.Prefix) + arrayLine("exact", held.Whitelist.Exact); whitelist != "" {
		content += "\n[whitelist]\n" + whitelist
	}
	return c.applyFile(path, []byte(content))
}

// arrayLine sets key to values as a TOML array of strings, or is "" when there are none.
func arrayLine(key string, values []string) string {
	if len(values) == 0 {
		return ""
	}
	literals := make([]string, len(values))
	for i, value := range values {
		literals[i] = StringValue(value).Literal()
	}
	return key + " = [" + strings.Join(literals, ", ") + "]\n"
}
