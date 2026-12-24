package project

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// Every project with a Dart or Flutter part, its own or a component's, registers the Dart MCP
// server with each agent tool at one pinned version, and a project with none registers it nowhere.
func TestRefreshRegistersTheDartServerForEveryDartPart(t *testing.T) {
	registry := loadRegistry(t)
	server := []any{"dart", "run", "dart_mcp_server@1.2.2"}
	command := map[string]any{"command": server[0], "args": server[1:]}
	files := map[string]struct {
		servers []string
		want    map[string]any
	}{
		".mcp.json":                    {[]string{"mcpServers"}, command},
		".agents/mcp.json":             {[]string{"mcpServers"}, command},
		".qwen/settings.json":          {[]string{"mcpServers"}, command},
		".grok/config.toml":            {[]string{"mcp_servers"}, command},
		".codex/config.toml":           {[]string{"mcp_servers"}, map[string]any{"command": server[0], "args": server[1:], "startup_timeout_sec": int64(60)}},
		"opencode.json":                {[]string{"mcp", "servers"}, map[string]any{"type": "local", "command": server}},
		dartPlugin + "mcp_config.json": {[]string{"mcpServers"}, command},
	}
	for fixture, registered := range map[string]bool{
		"polyglot-components": true, "flutter-components": true, "flutter-web": true, "dart-tui": true,
		"python-components": true, "python-library": false, "rust-workspace": false, "go-module": false,
	} {
		t.Run(fixture, func(t *testing.T) {
			root, _ := filepath.Abs(filepath.Join("testdata", fixture))
			marker, err := registry.ReadMarker(root)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, strings.Repeat("a", 40)}, registry, marker, false)
			if err != nil {
				t.Fatal(err)
			}
			var found []string
			for _, file := range catalog {
				if strings.Contains(string(file.data), "dart_mcp_server") {
					found = append(found, file.path)
				}
				expected, ok := files[file.path]
				if !ok || !registered {
					continue
				}
				settings := map[string]any{}
				if strings.HasSuffix(file.path, ".toml") {
					err = toml.Unmarshal(file.data, &settings)
				} else {
					err = json.Unmarshal(file.data, &settings)
				}
				if err != nil {
					t.Fatalf("%s: %v", file.path, err)
				}
				for _, key := range expected.servers {
					settings, _ = settings[key].(map[string]any)
				}
				if got := settings["dart-mcp-server"]; !reflect.DeepEqual(got, expected.want) {
					t.Errorf("%s registers %#v, want %#v", file.path, got, expected.want)
				}
			}
			var want []string
			if registered {
				for path := range files {
					want = append(want, path)
				}
			}
			slices.Sort(found)
			slices.Sort(want)
			if !slices.Equal(found, want) {
				t.Errorf("the Dart server is in %v, want %v", found, want)
			}
		})
	}
}

const dartPlugin = ".agents/plugins/dart-mcp/"
