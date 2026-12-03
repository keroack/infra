package win32

import (
	"strings"
	"testing"
)

func TestKnownFolderGUIDs(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"PROFILE":           FolderProfile,
		"LOCAL_APP_DATA":    FolderLocalAppData,
		"PROGRAM_DATA":      FolderProgramData,
		"PROGRAM_FILES":     FolderProgramFiles,
		"ROAMING_APP_DATA":  FolderRoamingAppData,
		"PROGRAM_FILES_X86": FolderProgramFilesX86,
	}
	for name, guid := range cases {
		got, err := ParseFolderGUID("{" + guid + "}")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != guid {
			t.Fatalf("%s: got %s", name, got)
		}
	}
	if _, err := ParseFolderGUID("00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("expected unknown folder rejection")
	}
}

func TestMutexNameUsesSIDAndNormalizedDirectory(t *testing.T) {
	t.Parallel()
	first := MutexName("S-1-5-21-1-2-3-1001", `C:\Users\Ada\AppData\Local\Keroack`)
	second := MutexName("S-1-5-21-1-2-3-1001", `c:/users/ada/appdata/local/keroack`)
	if first != second {
		t.Fatalf("normalization mismatch: %s vs %s", first, second)
	}
	if !strings.HasPrefix(first, `Global\Keroack.Infra.Provision.`) {
		t.Fatalf("prefix: %s", first)
	}
	other := MutexName("S-1-5-21-1-2-3-1002", `C:\Users\Ada\AppData\Local\Keroack`)
	if first == other {
		t.Fatal("different SIDs must not share a mutex name")
	}
}

func TestReparseAttributeAndRebootExit(t *testing.T) {
	t.Parallel()
	if RebootRequiredExit != 3010 {
		t.Fatalf("reboot exit %d", RebootRequiredExit)
	}
	if !HasReparseAttribute(0x400) {
		t.Fatal("reparse bit 0x400 must be detected")
	}
	if HasReparseAttribute(0x10) {
		t.Fatal("directory bit is not a reparse point")
	}
}
