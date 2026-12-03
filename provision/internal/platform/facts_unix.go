//go:build !windows

package platform

// nativeFolderFacts adds the Windows build's Known Folder facts; a Unix host's
// folders come from the environment alone.
func nativeFolderFacts(facts PathFacts) PathFacts { return facts }
