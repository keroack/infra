//go:build windows

package platform

import "github.com/keroack/infra/provision/internal/win32"

// nativeFolderFacts reads the Windows Known Folders, which describe the process
// host alone. ProgramData is the shared machine root, collected for the callers
// that need it.
func nativeFolderFacts(facts PathFacts) PathFacts {
	if home, err := win32.Profile(); err == nil {
		facts.Home = home
	}
	if local, err := win32.LocalAppData(); err == nil {
		facts.LocalAppData = local
	}
	if roaming, err := win32.RoamingAppData(); err == nil {
		facts.AppData = roaming
	}
	if documents, err := win32.Documents(); err == nil {
		facts.Documents = documents
	}
	if shared, err := win32.ProgramData(); err == nil {
		facts.ProgramData = shared
	}
	return facts
}
