package config

import (
	"slices"
	"strings"
)

// A Cleanup is how a family's entries go once nothing needs them. Each family names its own in
// Families, and what renders the machine's cleanup reads it there.
type Cleanup interface {
	// Owner names the cleanup, as cache status shows it.
	Owner() string
	// Ages says whether systemd-tmpfiles ages the family's entries, each by its own access time
	// past the family's max-age: only where every entry stands alone.
	Ages() bool
	// Commands are the cleanup service's command lines for it, through tools: none where the
	// service runs none for it, or its tool is not there.
	Commands(Tools) [][]string
}

// Tools resolves what the cleanup service runs.
type Tools interface {
	// Executable is a tool's absolute path on the cleanup service's PATH, or "" where it is not
	// installed.
	Executable(name string) string
	// Locked is the version Infra's uv.lock pins a Python package at, or "".
	Locked(name string) string
	// Provisioner is the command line running the provisioner with arguments.
	Provisioner(arguments ...string) []string
}

// Aged entries stand alone, so systemd-tmpfiles removes each once unused past the max-age.
type Aged struct{}

// Own is the tool's own mechanism, which needs nothing from Infra.
type Own string

// Provisioned is the provisioner's own command: only it can prove which catalog pins hold what
// it installed.
type Provisioned []string

// ToolCommand is the tool's own cleanup, which the cleanup service runs.
type ToolCommand []string

// LockedCommand is a Python tool's own cleanup at the version Infra's uv.lock pins, which the
// cleanup service runs through uv's own tool runner.
type LockedCommand []string

// Each is a family's several cleanups, each of its own part.
type Each []Cleanup

func (Aged) Owner() string             { return "systemd-tmpfiles: entries unused past max-age" }
func (Aged) Ages() bool                { return true }
func (Aged) Commands(Tools) [][]string { return nil }

func (o Own) Owner() string           { return string(o) }
func (Own) Ages() bool                { return false }
func (Own) Commands(Tools) [][]string { return nil }

func (p Provisioned) Owner() string               { return "keroack-provision " + strings.Join(p, " ") }
func (Provisioned) Ages() bool                    { return false }
func (p Provisioned) Commands(t Tools) [][]string { return [][]string{t.Provisioner(p...)} }

func (c ToolCommand) Owner() string { return strings.Join(c, " ") }
func (ToolCommand) Ages() bool      { return false }
func (c ToolCommand) Commands(t Tools) [][]string {
	if path := t.Executable(c[0]); path != "" {
		return [][]string{append([]string{path}, c[1:]...)}
	}
	return nil
}

func (c LockedCommand) Owner() string { return strings.Join(c, " ") + ", as Infra locks it" }
func (LockedCommand) Ages() bool      { return false }
func (c LockedCommand) Commands(t Tools) [][]string {
	uv, version := t.Executable("uv"), t.Locked(c[0])
	if uv == "" || version == "" {
		return nil
	}
	return [][]string{append([]string{uv, "tool", "run", c[0] + "@" + version}, c[1:]...)}
}

func (e Each) Owner() string {
	owners := make([]string, len(e))
	for i, cleanup := range e {
		owners[i] = cleanup.Owner()
	}
	return strings.Join(owners, "; ")
}
func (e Each) Ages() bool { return slices.ContainsFunc(e, Cleanup.Ages) }
func (e Each) Commands(t Tools) [][]string {
	var commands [][]string
	for _, cleanup := range e {
		commands = append(commands, cleanup.Commands(t)...)
	}
	return commands
}

// CleanupCommands are the cleanup service's command lines in the families' order, each once.
func CleanupCommands(tools Tools) [][]string {
	var commands [][]string
	for _, family := range Families {
		for _, command := range family.Cleanup.Commands(tools) {
			if !slices.ContainsFunc(commands, func(other []string) bool { return slices.Equal(other, command) }) {
				commands = append(commands, command)
			}
		}
	}
	return commands
}
