package cli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/act"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/project"
)

const ActUsage = `act's configuration, from the catalog and the machine's configuration

Usage: keroack-provision act config [--root DIR] [--offline] [--set KEY=VALUE]... [--write]
       keroack-provision act doctor --root DIR [--workflow FILE]... [--set KEY=VALUE]...
       config prints the configuration a bare act reads, or with --root the one git act runs
       a checkout under; --write writes it where act reads it: the machine's actrc, or the
       checkout's in its Git directory and the repository's git act, act under its lock.
       doctor reports what an offline run of the checkout would miss.`

type actOptions struct {
	root, operation string
	offline, write  bool
	sets, workflow  []string
}

func parseAct(args []string) (actOptions, error) {
	if len(args) == 0 || (args[0] != "config" && args[0] != "doctor") {
		return actOptions{}, Error{Msg: "act takes config or doctor (keroack-provision act help)"}
	}
	options := actOptions{operation: args[0]}
	for rest := args[1:]; len(rest) > 0; rest = rest[1:] {
		flag := rest[0]
		switch flag {
		case "--offline", "--write":
			options.offline = options.offline || flag == "--offline"
			options.write = options.write || flag == "--write"
			continue
		case "--root", "--set", "--workflow":
		default:
			return actOptions{}, Error{Msg: "unknown act option: " + flag}
		}
		if len(rest) < 2 {
			return actOptions{}, Error{Msg: flag + " requires a value"}
		}
		value := rest[1]
		rest = rest[1:]
		switch flag {
		case "--root":
			options.root = value
		case "--set":
			options.sets = append(options.sets, value)
		case "--workflow":
			options.workflow = append(options.workflow, value)
		}
	}
	if options.operation == "doctor" && (options.root == "" || options.write) {
		return actOptions{}, Error{Msg: "act doctor takes --root DIR [--workflow FILE]..."}
	}
	return options, nil
}

func runAct(args []string, stdout, stderr io.Writer, platformID, root string, cat *catalog.Catalog) (int, error) {
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		_, err := fmt.Fprintln(stdout, ActUsage)
		return 0, err
	}
	options, err := parseAct(args)
	if err != nil {
		return 1, err
	}
	if options.offline {
		options.sets = append(options.sets, "cache.offline=true")
	}
	facts := ConfigFacts(platformID, root)
	var checkout act.Checkout
	var settings act.Settings
	infra := root
	if options.root != "" {
		checkout, err = act.Open(options.root)
		if err != nil {
			return 1, err
		}
		facts.Checkouts = append(facts.Checkouts, checkout.Root, checkout.Git, checkout.Common)
		facts.Checkouts = append(facts.Checkouts, checkout.Borrowed()...)
		pinCommit, pinnedCheckout, err := project.ValidateConsumerInfra(checkout.Root, root)
		if err != nil {
			return 1, err
		}
		if pinCommit != "" && pinnedCheckout != "" {
			settings.LocalRepository = "keroack/infra@" + pinCommit + "=" + pinnedCheckout
			infra = pinnedCheckout
		}
	}
	if infra != root {
		cat, err = catalog.Load(filepath.Join(infra, "provision", "catalog.json"))
		if err != nil {
			return 1, err
		}
	}
	runner, frontend, buildx, pin, err := actPins(cat)
	if err != nil {
		return 1, err
	}
	cfg, err := config.Load(facts, options.sets)
	if err != nil {
		return 1, err
	}
	locations, err := CacheLocations(platformID)
	if err != nil {
		return 1, err
	}
	containerRoot := processPolicy.ActContainerRoot
	runtimeKey := act.RuntimeKey(runner)
	env, err := cfg.Env("container", locations, config.Runtime{Runner: runtimeKey, Catalog: cat.Digest[:16], Root: containerRoot})
	if err != nil {
		return 1, err
	}
	family := ""
	for _, resolved := range env.Families {
		if resolved.Name == "act" {
			family = resolved.Path
		}
	}
	layout := act.Layout{Family: family, Scope: act.Machine, Runtime: runtimeKey}
	registry, err := project.LoadRegistry(filepath.Join(infra, "scaffold", "templates", "registry.toml"))
	if err != nil {
		return 1, err
	}
	settings.Image, settings.Env, settings.SelfHosted = runner, env, registry.SelfHosted()
	if options.root != "" {
		layout.Scope, settings.Checkout = checkout.Key, checkout.Root
		if processPolicy.ActHostPaths {
			settings.Borrowed = checkout.Borrowed()
			settings.ExternalGit = checkout.ExternalGit()
		}
	}
	// Where jobs share the host's paths, its /tmp holds the directory they share with Docker.
	if processPolicy.ActHostPaths {
		layout.Temporary = act.TemporaryFor(os.Getuid())
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return 1, err
	}
	if err := checkout.Admit(env, layout, home); err != nil {
		return 1, err
	}
	if got, err := exec.Command("act", "--version").Output(); err != nil || strings.TrimSpace(string(got)) != "act version "+pin {
		return 1, Error{Msg: fmt.Sprintf("host act version mismatch: expected 'act version %s', found '%s'", pin, strings.TrimSpace(string(got)))}
	}
	downloads := ""
	for _, resolved := range env.Families {
		if resolved.Name == "downloads" {
			downloads = resolved.Path
		}
	}
	prerequisites := ""
	if processPolicy.ActHostPaths && os.Getenv("KEROACK_ACT_PREREQUISITES_IMAGE") != "0" {
		if _, err := exec.LookPath("docker"); err == nil {
			var capabilities []string
			if checkout.Root != "" {
				_, markerErr := os.Lstat(filepath.Join(checkout.Root, ".keroack", "project.toml"))
				if markerErr == nil {
					plan, err := registry.ActImagePlan(checkout.Root, infra)
					if err != nil {
						return 1, err
					}
					for _, lane := range plan.Lanes {
						if lane.Placement != "self-hosted" && settings.UsesJobImage(lane.Runner) {
							capabilities = append(capabilities, lane.Capabilities...)
						}
					}
				} else if !os.IsNotExist(markerErr) {
					return 1, markerErr
				}
			}
			var packages []catalog.Package
			if len(capabilities) > 0 {
				linux := engine.Engine{Catalog: cat, Platform: "linux-x64"}
				selection, err := linux.ResolveSelection(engine.Request{
					Action: engine.ActionPlan, SelectionKind: engine.SelectionCapabilities, Capabilities: capabilities,
				})
				if err != nil {
					return 1, err
				}
				packages = selection.Packages
			}
			settings.Image, prerequisites = act.JobImage(runner, frontend, buildx, act.Prerequisites(cat), act.Prerequisites(cat, packages...), layout.State(),
				options.operation == "config" && options.write && !env.Offline,
				layout.AptLists(), filepath.Join(downloads, "apt-archives"), stderr)
		}
	}
	if options.operation == "doctor" {
		if !act.Doctor(stdout, checkout, settings, layout, runner, prerequisites, options.workflow) {
			return 1, nil
		}
		return 0, nil
	}
	content, err := act.Render(settings, layout)
	if err != nil {
		return 1, err
	}
	if !options.write {
		_, err := io.WriteString(stdout, content)
		return 0, err
	}
	return 0, writeAct(stdout, options.root != "", layout, env, checkout, content)
}

// writeAct writes the configuration and the state it names: the empty policy file, the apt
// configuration jobs share, and for a checkout the repository its state belongs to, for the
// collector.
func writeAct(stdout io.Writer, forCheckout bool, layout act.Layout, env config.Environment, checkout act.Checkout, content string) error {
	archives := filepath.Join(env.Variables["KEROACK_DOWNLOAD_CACHE"], "apt-archives")
	for _, directory := range []string{layout.CacheServer(), layout.Actions(), layout.AptLists(), filepath.Join(archives, "partial")} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return err
		}
	}
	for _, mount := range env.Mounts {
		if err := os.MkdirAll(mount.Source, 0o755); err != nil {
			return err
		}
	}
	if layout.Temporary != "" {
		if err := act.Private(layout.Temporary, layout.DockerTemporary()); err != nil {
			return err
		}
	}
	// apt downloads as the job's root, so the lists kept between runs hold no file of an
	// unmapped user (its _apt sandbox under rootless Docker) that pruning could not remove; the
	// packages it downloads stay in the download cache, out of reach of the runner image's
	// docker-clean hook.
	apt := "APT::Sandbox::User \"root\";\nDir::Cache::Archives \"" + filepath.ToSlash(archives) +
		"/\";\nBinary::apt::APT::Keep-Downloaded-Packages \"true\";\n"
	if err := act.Write(layout.AptSandbox(), apt); err != nil {
		return err
	}
	if err := act.Write(layout.Empty(), ""); err != nil {
		return err
	}
	if !forCheckout {
		directory, err := actConfigHome()
		if err != nil {
			return err
		}
		path := filepath.Join(directory, "act", "actrc")
		if err := act.Write(path, content); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, path)
		return err
	}
	if err := act.Write(filepath.Join(layout.State(), "repository"), checkout.Common+"\n"); err != nil {
		return err
	}
	if err := checkout.Configure(content); err != nil {
		return err
	}
	_, err := fmt.Fprintln(stdout, checkout.Configuration())
	return err
}

// actPins are the catalog's runner image, Dockerfile frontend, the image pipeline's Buildx client
// and act version.
func actPins(cat *catalog.Catalog) (runner, frontend string, buildx catalog.Artifact, pin string, err error) {
	runner, frontend, buildx, err = act.ImagePins(cat)
	if err != nil {
		return "", "", catalog.Artifact{}, "", err
	}
	if pkg := cat.Packages["act"]; pkg.Pin != nil {
		pin = *pkg.Pin
	}
	if pin == "" {
		return "", "", catalog.Artifact{}, "", Error{Msg: "the catalog names no act pin"}
	}
	return runner, frontend, buildx, pin, nil
}

// actConfigHome is where act looks for its configuration, as adrg/xdg finds it:
// XDG_CONFIG_HOME, else the platform's own configuration folder.
func actConfigHome() (string, error) { return processPolicy.ActConfigHome() }
