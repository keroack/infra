package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/platform"
)

const FileName = "config.toml"

// Facts are what the layer paths and the cache root derive from; the CLI fills them from
// the host, tests from fakes.
type Facts struct {
	// Checkouts enables host admission and names the consumer and Infra contexts.
	Checkouts     []string
	Platform      string
	Home          string
	XDGConfigHome string
	XDGCacheHome  string
	LocalAppData  string
	ProgramData   string
	Getenv        func(string) string
}

type Scope string

const (
	ScopeSystem Scope = "system"
	ScopeUser   Scope = "user"
)

type Paths struct {
	System string
	User   string
	File   string
}

func (f Facts) policy() (platform.Policy, error) {
	osName, _, found := strings.Cut(f.Platform, "-")
	if found {
		if policy, err := platform.ForOS(platform.OS(osName)); err == nil {
			return policy, nil
		}
	}
	return platform.Policy{}, fmt.Errorf("unknown platform: %s", f.Platform)
}

func (f Facts) pathFacts() platform.PathFacts {
	return platform.PathFacts{Home: f.Home, XDGConfigHome: f.XDGConfigHome,
		XDGCacheHome: f.XDGCacheHome, LocalAppData: f.LocalAppData, ProgramData: f.ProgramData}
}

func absolute(target, value string) bool {
	return platform.RootSyntax(target).LexicalAbsolute(value)
}

func join(target string, parts ...string) string {
	return platform.RootSyntax(target).JoinPath(parts...)
}

func (f Facts) env(name string) string {
	if f.Getenv == nil {
		return ""
	}
	return f.Getenv(name)
}

// LayerPaths are the system file, the user file and the KEROACK_CONFIG file.
func LayerPaths(f Facts) (Paths, error) {
	policy, err := f.policy()
	if err != nil {
		return Paths{}, err
	}
	system, user, err := policy.ConfigDirectories(f.pathFacts())
	if err != nil {
		return Paths{}, err
	}
	paths := Paths{System: policy.JoinPath(system, FileName), User: policy.JoinPath(user, FileName)}
	if named := f.env("KEROACK_CONFIG"); named != "" {
		if !absolute(f.Platform, named) || strings.ContainsAny(named, "\x00\r\n") {
			return Paths{}, fmt.Errorf("KEROACK_CONFIG must be an absolute path")
		}
		paths.File = named
	}
	return paths, nil
}

// DefaultRoot is the cache root when cache.root is empty.
func DefaultRoot(f Facts) (string, error) {
	policy, err := f.policy()
	if err != nil {
		return "", err
	}
	return policy.DefaultCacheRoot(f.pathFacts())
}

type Layer struct {
	Name   string           `json:"name"`
	Path   string           `json:"path,omitempty"`
	Exists bool             `json:"exists"`
	Values map[string]Value `json:"-"`
}

type Config struct {
	Schema *Schema
	Facts  Facts
	// Locations supplies the engine's fallback directories when validating edits.
	Locations Locations
	Paths     Paths
	Layers    []Layer
	values    map[string]Value
	sources   map[string]string
	// Non-nil only on an Env-local copy; all paths are admitted before return.
	admissionPaths []string
	// Checking has each Apply name the file it would write instead of writing it.
	Checking bool
}

// EnvironmentName is the per-key variable: KEROACK_ and the key in upper case with "." and
// "-" as "_".
func EnvironmentName(key string) string {
	return "KEROACK_" + strings.NewReplacer(".", "_", "-", "_").Replace(strings.ToUpper(key))
}

func readLayer(schema *Schema, name, path string) (Layer, error) {
	layer := Layer{Name: name, Path: path, Values: map[string]Value{}}
	if path == "" {
		return layer, nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return layer, nil
	}
	if err != nil {
		return Layer{}, err
	}
	if !info.Mode().IsRegular() {
		return Layer{}, fmt.Errorf("%s must be a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Layer{}, err
	}
	doc, err := parseDocument(string(data))
	if err != nil {
		return Layer{}, fmt.Errorf("%s: %w", path, err)
	}
	layer.Exists = true
	layer.Values = doc.values()
	if err := schema.Validate(layer.Values, true); err != nil {
		return Layer{}, fmt.Errorf("%s: %w", path, err)
	}
	return layer, nil
}

// Load resolves every key through the layers: defaults, system, user, KEROACK_CONFIG, the
// per-key environment, then the flags given as key=value.
func Load(f Facts, flags []string) (*Config, error) {
	policy, policyErr := f.policy()
	if f.Checkouts == nil && policyErr == nil && policy.Native {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		f.Checkouts = []string{cwd}
	}

	schema, err := LoadSchema()
	if err != nil {
		return nil, err
	}
	paths, err := LayerPaths(f)
	if err != nil {
		return nil, err
	}
	doc, err := parseDocument(defaultsTOML)
	if err != nil {
		return nil, fmt.Errorf("built-in defaults: %w", err)
	}
	defaults := Layer{Name: "default", Exists: true, Values: doc.values()}
	if err := schema.Validate(defaults.Values, true); err != nil {
		return nil, fmt.Errorf("built-in defaults: %w", err)
	}
	config := &Config{Schema: schema, Facts: f, Paths: paths, Layers: []Layer{defaults}}
	for _, file := range []struct{ name, path string }{{"system", paths.System}, {"user", paths.User}, {"file", paths.File}} {
		layer, err := readLayer(schema, file.name, file.path)
		if err != nil {
			return nil, err
		}
		config.Layers = append(config.Layers, layer)
	}
	environment := Layer{Name: "environment", Exists: true, Values: map[string]Value{}}
	for _, key := range schema.Keys() {
		if text := f.env(EnvironmentName(key)); text != "" {
			value, err := schema.Parse(key, text)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", EnvironmentName(key), err)
			}
			environment.Values[key] = value
		}
	}
	config.Layers = append(config.Layers, environment)
	flagged := Layer{Name: "flag", Exists: true, Values: map[string]Value{}}
	for _, assignment := range flags {
		key, text, ok := strings.Cut(assignment, "=")
		if !ok {
			return nil, fmt.Errorf("--set takes KEY=VALUE")
		}
		value, err := schema.Parse(key, text)
		if err != nil {
			return nil, err
		}
		flagged.Values[key] = value
	}
	config.Layers = append(config.Layers, flagged)
	config.values = map[string]Value{}
	config.sources = map[string]string{}
	for _, layer := range config.Layers {
		for key, value := range layer.Values {
			config.values[key] = value
			config.sources[key] = layer.Name
		}
	}
	for _, key := range schema.Keys() {
		if _, ok := config.values[key]; !ok {
			return nil, fmt.Errorf("built-in defaults lack %s", key)
		}
	}
	if err := schema.Assembled(config.values); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *Config) Get(key string) (Value, string, error) {
	value, ok := c.values[key]
	if !ok {
		return Value{}, "", fmt.Errorf("unknown configuration key: %s", key)
	}
	return value, c.sources[key], nil
}

func (c *Config) String(key string) string { return c.values[key].Text }

// List reads a value of paths joined by the platform's list separator; empty is none.
func (c *Config) List(key string) []string {
	if c.String(key) == "" {
		return nil
	}
	return strings.Split(c.String(key), platform.RootSyntax(c.Facts.Platform).PathListSeparator)
}

func (c *Config) Bool(key string) bool { return c.values[key].Boolean }

func (c *Config) Keys() []string { return c.Schema.Keys() }

func (c *Config) Files() []string {
	files := []string{}
	for _, path := range []string{c.Paths.System, c.Paths.User, c.Paths.File} {
		if path != "" {
			files = append(files, path)
		}
	}
	return files
}

func (c *Config) ScopePath(scope Scope) (string, error) {
	switch scope {
	case ScopeSystem:
		return c.Paths.System, nil
	case ScopeUser:
		return c.Paths.User, nil
	}
	return "", fmt.Errorf("scope must be system or user")
}

type Shown struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Source string `json:"source"`
}

func (c *Config) Show() []Shown {
	keys := c.Keys()
	sort.Strings(keys)
	out := make([]Shown, 0, len(keys))
	for _, key := range keys {
		out = append(out, Shown{Key: key, Value: c.values[key].JSON(), Source: c.sources[key]})
	}
	return out
}

// ValidateFile checks one configuration file on its own.
func ValidateFile(path string) error {
	schema, err := LoadSchema()
	if err != nil {
		return err
	}
	layer, err := readLayer(schema, "file", path)
	if err != nil {
		return err
	}
	if !layer.Exists {
		return fmt.Errorf("%s does not exist", path)
	}
	return nil
}
