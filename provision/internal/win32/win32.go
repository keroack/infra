package win32

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	RebootRequiredExit        = 3010
	FileAttributeReparsePoint = 0x400
	RegistryString            = 1
	RegistryExpandString      = 2
)

type EnvironmentValue struct {
	Value  string
	Kind   uint32
	Exists bool
}

const (
	FolderProfile         = "5E6C858F-0E22-4760-9AFE-EA3317B67173"
	FolderLocalAppData    = "F1B32785-6FBA-4FCF-9D55-7B8E7F157091"
	FolderProgramData     = "62AB5D82-FDC1-4DC3-A9DD-070D1D495D97"
	FolderProgramFiles    = "905E63B6-C1BF-494E-B29C-65B732D3D21A"
	FolderRoamingAppData  = "3EB685DB-65F9-4CF6-A03A-E3EF65729F3D"
	FolderProgramFilesX86 = "7C5A40EF-A0FB-4BFC-874A-C0F2E0B9FA8E"
	FolderDocuments       = "FDD39AD0-238F-46AF-ADB4-6C85480369C7"
)

func MutexName(sid, directory string) string {
	normalized := strings.ToUpper(strings.ReplaceAll(directory, "/", `\`))
	sum := sha256.Sum256([]byte(sid + "|" + normalized))
	return `Global\Keroack.Infra.Provision.` + hex.EncodeToString(sum[:])
}

func ParseFolderGUID(value string) (string, error) {
	trimmed := strings.Trim(value, "{}")
	switch strings.ToUpper(trimmed) {
	case FolderProfile, FolderLocalAppData, FolderProgramData, FolderProgramFiles,
		FolderRoamingAppData, FolderProgramFilesX86, FolderDocuments:
		return strings.ToUpper(trimmed), nil
	default:
		return "", fmt.Errorf("unknown known folder: %s", value)
	}
}

func HasReparseAttribute(attributes uint32) bool {
	return attributes&FileAttributeReparsePoint != 0
}
