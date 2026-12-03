package cli

import (
	"fmt"
	"io"
	"net/url"
	"path/filepath"

	"github.com/keroack/infra/provision/internal/config"
)

// The registry mirrors: pull-through registries the machines' Docker daemons and kind nodes
// pull through, one per upstream in cache.mirror. show renders what each consumer reads: the
// Docker daemon's registry-mirrors (Docker Hub only, since the daemon takes no mirror for
// another registry), the containerd hosts.toml a kind node reads for each registry, and the
// pull-through registries to run (distribution's proxy mode, one upstream each, whose own TTL
// removes what goes unused). Nothing here starts a registry or edits a daemon.
type mirror struct {
	Key, Host, Upstream, URL string
}

var mirrors = []mirror{
	{Key: "docker-io", Host: "docker.io", Upstream: "https://registry-1.docker.io"},
	{Key: "ghcr-io", Host: "ghcr.io", Upstream: "https://ghcr.io"},
	{Key: "quay-io", Host: "quay.io", Upstream: "https://quay.io"},
	{Key: "registry-k8s-io", Host: "registry.k8s.io", Upstream: "https://registry.k8s.io"},
}

// mirrorTTL is how long a pull-through registry keeps what nobody pulled again.
const mirrorTTL = "168h"

func runMirror(args []string, stdout io.Writer, platformID string) (int, error) {
	if len(args) == 0 || args[0] != "show" {
		return 1, Error{Msg: "cache mirror requires show"}
	}
	options, err := parseConfigOptions(args[1:], "--format --set")
	if err != nil {
		return 1, err
	}
	if len(options.operand) != 0 {
		return 1, Error{Msg: "cache mirror show takes no arguments"}
	}
	cfg, err := config.Load(ConfigFacts(platformID), options.sets)
	if err != nil {
		return 1, err
	}
	root, err := cfg.Root()
	if err != nil {
		return 1, err
	}
	view := mirrorView(cfg, root)
	switch options.format {
	case "json":
		return 0, writeJSON(stdout, view)
	case "", "human":
	default:
		return 1, Error{Msg: "mirror show accepts --format human|json"}
	}
	registries := view["registries"].([]map[string]any)
	if len(registries) == 0 {
		fmt.Fprintln(stdout, "No mirror is configured (cache.mirror): every pull goes upstream.")
		return 0, nil
	}
	if daemon := view["daemon"].(map[string]any); len(daemon) > 0 {
		fmt.Fprintln(stdout, "Docker daemons, host and DinD (daemon.json; Docker Hub only):")
		if err := writeJSON(stdout, daemon); err != nil {
			return 1, err
		}
	}
	fmt.Fprintln(stdout, "\nkind nodes (containerd hosts.toml beneath the node's /etc/containerd/certs.d):")
	hosts := view["hosts"].(map[string]string)
	for _, m := range mirrors {
		if text, ok := hosts[m.Host]; ok {
			fmt.Fprintf(stdout, "# %s/hosts.toml\n%s\n", m.Host, text)
		}
	}
	fmt.Fprintln(stdout, "Pull-through registries to run (distribution's proxy mode):")
	for _, registry := range registries {
		fmt.Fprintf(stdout, "%s\t%s\tlistening %s\tstorage %s\n", registry["name"], registry["upstream"],
			registry["environment"].(map[string]string)["REGISTRY_HTTP_ADDR"], registry["storage"])
	}
	return 0, nil
}

// mirrorView is what each consumer of the configured mirrors reads.
func mirrorView(cfg *config.Config, root string) map[string]any {
	hosts := map[string]string{}
	registries := []map[string]any{}
	daemon := map[string]any{}
	for _, m := range mirrors {
		m.URL = cfg.String("cache.mirror." + m.Key)
		if m.URL == "" {
			continue
		}
		if m.Host == "docker.io" {
			daemon["registry-mirrors"] = []string{m.URL}
		}
		hosts[m.Host] = fmt.Sprintf("server = %q\n\n[host.%q]\n  capabilities = [\"pull\", \"resolve\"]\n", m.Upstream, m.URL)
		port := "5000"
		if parsed, err := url.Parse(m.URL); err == nil && parsed.Port() != "" {
			port = parsed.Port()
		}
		registries = append(registries, map[string]any{
			"name": m.Key, "host": m.Host, "upstream": m.Upstream, "url": m.URL,
			"storage": filepath.Join(root, "mirror", m.Key),
			"environment": map[string]string{
				"REGISTRY_PROXY_REMOTEURL": m.Upstream,
				"REGISTRY_PROXY_TTL":       mirrorTTL,
				"REGISTRY_HTTP_ADDR":       ":" + port,
			},
		})
	}
	return map[string]any{"schema": 1, "daemon": daemon, "hosts": hosts, "registries": registries}
}
