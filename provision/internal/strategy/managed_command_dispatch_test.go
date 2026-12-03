package strategy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestManagedCommandRecordPersistsFixedDispatch(t *testing.T) {
	f := newManagedCommandFixture(t)
	if _, err := f.production.PrepareManagedCommands(f.directory, f.commands); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(f.directory, managedCommandsRecordName))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Commands []struct {
			Name       string   `json:"name"`
			EngineArgs []string `json:"engine_args"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	for _, entry := range record.Commands {
		if !slices.Equal(entry.EngineArgs, f.command(entry.Name).EngineArgs) {
			t.Fatalf("record lost %s dispatch: got %#v", entry.Name, entry.EngineArgs)
		}
	}
}

func TestManagedCommandNativeCurrentnessIncludesDispatch(t *testing.T) {
	changes := map[string]func(*testing.T, *ManagedCommand){
		"fixed argv":      func(_ *testing.T, c *ManagedCommand) { c.EngineArgs = append(c.EngineArgs, "héllo 世界") },
		"Infra reference": func(t *testing.T, c *ManagedCommand) { c.EngineArgs[1] = t.TempDir() },
		"engine path": func(t *testing.T, c *ManagedCommand) {
			c.Engine = writeManagedExecutable(t, filepath.Dir(c.Engine.Path), "engine-copy", "engine payload\n")
		},
		"raw path": func(t *testing.T, c *ManagedCommand) {
			c.Raw = writeManagedExecutable(t, filepath.Dir(c.Raw.Path), "raw-copy", "raw act payload\n")
			c.EngineArgs[5] = c.Raw.Path
		},
		"raw digest": func(t *testing.T, c *ManagedCommand) {
			c.Raw = writeManagedExecutable(t, filepath.Dir(c.Raw.Path), filepath.Base(c.Raw.Path), "new raw payload\n")
		},
		"platform": func(_ *testing.T, c *ManagedCommand) { c.PlatformID = "windows-arm64" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f := newManagedCommandFixture(t)
			command := f.command("act")
			command.PlatformID = "windows-x64"
			if _, err := f.production.PrepareManagedCommands(f.directory, []ManagedCommand{command}); err != nil {
				t.Fatalf("native fixed dispatch publication refused: %v", err)
			}
			change(t, &command)
			plan, err := f.production.DescribeManagedCommands(f.directory, []ManagedCommand{command})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Entries[0].State != ManagedEntrypointStale {
				t.Fatalf("unchanged engine bytes hid changed dispatch: %s", plan.Entries[0].State)
			}
			if _, err := f.production.PrepareManagedCommands(f.directory, []ManagedCommand{command}); err != nil {
				t.Fatal(err)
			}
			plan, err = f.production.DescribeManagedCommands(f.directory, []ManagedCommand{command})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Entries[0].State != ManagedEntrypointCurrent {
				t.Fatalf("repaired dispatch not current: %s", plan.Entries[0].State)
			}
		})
	}
}

func nativeDispatchFixture(t *testing.T, name string) (managedCommandFixture, ManagedCommand, string) {
	t.Helper()
	f := newManagedCommandFixture(t)
	c := f.command(name)
	c.PlatformID = "windows-x64"
	c.EngineArgs = []string{"--infra", filepath.Dir(c.Raw.Path), c.Name, "--managed", "--raw-executable", c.Raw.Path, "--", "", "héllo 世界"}
	plan, err := f.production.PrepareManagedCommands(f.directory, []ManagedCommand{c})
	if err != nil {
		t.Fatal(err)
	}
	return f, c, plan.Entries[0].Path
}

func TestManagedCommandNativeDispatchPreservesArguments(t *testing.T) {
	for _, name := range []string{"sccache", "act"} {
		t.Run(name, func(t *testing.T) {
			f, c, executable := nativeDispatchFixture(t, name)
			caller := []string{"", "with spaces", "世界", "--infra", "caller-controlled", "--", "a\nb"}
			before := slices.Clone(caller)
			got, engine, err := ManagedDispatch(executable, c.PlatformID, caller)
			if err != nil || !slices.Equal(got, append(slices.Clone(c.EngineArgs), caller...)) || engine != c.Engine.Path {
				t.Fatalf("dispatch lost argv or its engine: %#v %s %v", got, engine, err)
			}
			if !slices.Equal(caller, before) {
				t.Fatal("dispatch mutated caller argv")
			}
			// Dispatch is passive: it must never repair a missing executable.
			if err := os.Remove(c.Raw.Path); err != nil {
				t.Fatal(err)
			}
			if _, _, err := ManagedDispatch(executable, c.PlatformID, caller); err == nil {
				t.Fatal("missing raw executable fell back")
			}
			if _, err := os.Stat(c.Raw.Path); !os.IsNotExist(err) {
				t.Fatal("dispatch installed raw executable")
			}
			if _, err := f.production.DescribeManagedCommands(f.directory, []ManagedCommand{c}); err == nil {
				t.Fatal("missing raw identity accepted")
			}
		})
	}
}

func TestManagedCommandNativeDispatchRejectsUntrustedState(t *testing.T) {
	mutations := map[string]func(*testing.T, managedCommandFixture, ManagedCommand, string){
		"missing record": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			mustRemove(t, filepath.Join(f.directory, managedCommandsRecordName))
		},
		"legacy record": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs = nil })
		},
		"empty record": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands = nil })
		},
		"wrong platform": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].Platform = "windows-arm64" })
		},
		"redirected entry": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].Entrypoint = "other.exe" })
		},
		"wrong route": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs[2] = "install" })
		},
		"wrong raw reference": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs[5] += ".other" })
		},
		"relative Infra": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs[1] = "relative" })
		},
		"missing boundary": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs[6] = "install" })
		},
		"invalid fixed text": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs[7] = "bad\x00arg" })
		},
		"stale entry digest": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].ContentSHA = strings.Repeat("a", 64) })
		},
		"tampered entry": func(t *testing.T, _ managedCommandFixture, _ ManagedCommand, path string) {
			mustWriteDispatch(t, path, []byte("tampered entry"))
		},
		"tampered engine": func(t *testing.T, _ managedCommandFixture, c ManagedCommand, _ string) {
			mustWriteDispatch(t, c.Engine.Path, []byte("tampered engine"))
		},
		"tampered raw": func(t *testing.T, _ managedCommandFixture, c ManagedCommand, _ string) {
			mustWriteDispatch(t, c.Raw.Path, []byte("tampered raw"))
		},
		"recursive engine": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, path string) {
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].Engine.Path = path })
		},
		"raw frontend from another generation": func(t *testing.T, f managedCommandFixture, c ManagedCommand, _ string) {
			c.Engine = writeManagedExecutable(t, filepath.Dir(c.Engine.Path), "new-engine", "different engine generation")
			plan, err := f.production.PrepareManagedCommands(f.directory+"-other", []ManagedCommand{c})
			if err != nil {
				t.Fatal(err)
			}
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) {
				r.Commands[0].Raw = ManagedExecutable{Path: plan.Entries[0].Path, SHA256: c.Engine.SHA256}
				r.Commands[0].EngineArgs[5] = plan.Entries[0].Path
			})
		},
		"malformed": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			mustWriteDispatch(t, filepath.Join(f.directory, managedCommandsRecordName), []byte("{"))
		},
		"trailing": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			path := filepath.Join(f.directory, managedCommandsRecordName)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			mustWriteDispatch(t, path, append(body, []byte("{}")...))
		},
		"oversized": func(t *testing.T, f managedCommandFixture, _ ManagedCommand, _ string) {
			mustWriteDispatch(t, filepath.Join(f.directory, managedCommandsRecordName), []byte(strings.Repeat(" ", maxManagedCommandsRecordBytes+1)))
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f, c, path := nativeDispatchFixture(t, "sccache")
			mutate(t, f, c, path)
			before, _ := os.ReadFile(filepath.Join(f.directory, managedCommandsRecordName))
			if _, _, err := ManagedDispatch(path, c.PlatformID, []string{"install"}); err == nil {
				t.Fatal("untrusted frontend dispatched")
			}
			after, _ := os.ReadFile(filepath.Join(f.directory, managedCommandsRecordName))
			if !bytes.Equal(before, after) {
				t.Fatal("dispatch rewrote metadata")
			}
		})
	}
}

func mustWriteDispatch(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}
func changeDispatchRecord(t *testing.T, f managedCommandFixture, change func(*managedCommandsRecord)) {
	t.Helper()
	record := readManagedCommandsRecordFile(t, f.directory)
	change(&record)
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteDispatch(t, filepath.Join(f.directory, managedCommandsRecordName), body)
}

func TestManagedCommandLegacyRecordOnlyProvesOwnership(t *testing.T) {
	f, c, path := nativeDispatchFixture(t, "sccache")
	changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands[0].EngineArgs = nil })
	plan, err := f.production.DescribeManagedCommands(f.directory, []ManagedCommand{c})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Entries[0].State != ManagedEntrypointStale {
		t.Fatal("legacy record supplied missing dispatch")
	}
	if _, err := f.production.PrepareManagedCommands(f.directory, []ManagedCommand{c}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ManagedDispatch(path, c.PlatformID, nil); err != nil {
		t.Fatalf("replacement did not supply dispatch: %v", err)
	}
	mustRemove(t, filepath.Join(f.directory, managedCommandsRecordName))
	plan, err = f.production.DescribeManagedCommands(f.directory, []ManagedCommand{c})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Entries[0].State != ManagedEntrypointForeign {
		t.Fatal("unrecorded engine copy claimed ownership")
	}
}

func TestManagedCommandRecordBoundRefusesPublication(t *testing.T) {
	f := newManagedCommandFixture(t)
	c := f.command("sccache")
	c.EngineArgs = append(slices.Clone(c.EngineArgs), strings.Repeat("x", maxManagedCommandsRecordBytes))
	if _, err := f.production.PrepareManagedCommands(f.directory, []ManagedCommand{c}); err == nil {
		t.Fatal("published unreadable oversized record")
	}
	if _, err := os.Stat(filepath.Join(f.directory, c.Name)); !os.IsNotExist(err) {
		t.Fatal("oversized dispatch still published a frontend")
	}
}

func TestManagedCommandNativeDispatchRejectsRedirection(t *testing.T) {
	for _, role := range []string{"record", "entrypoint", "engine", "raw", "hardlinked engine", "directory"} {
		t.Run(role, func(t *testing.T) {
			f, c, path := nativeDispatchFixture(t, "sccache")
			target := map[string]string{"record": filepath.Join(f.directory, managedCommandsRecordName), "entrypoint": path, "engine": c.Engine.Path, "raw": c.Raw.Path, "hardlinked engine": c.Engine.Path, "directory": f.directory}[role]
			if role == "directory" {
				moved := f.directory + "-moved"
				if err := os.Rename(target, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, target); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			} else {
				moved := target + ".moved"
				if err := os.Rename(target, moved); err != nil {
					t.Fatal(err)
				}
				var err error
				if role == "hardlinked engine" {
					err = os.Link(path, target)
				} else {
					err = os.Symlink(moved, target)
				}
				if err != nil {
					t.Skipf("links unavailable: %v", err)
				}
			}
			if _, _, err := ManagedDispatch(path, c.PlatformID, nil); err == nil {
				t.Fatal("redirected frontend dispatched")
			}
		})
	}
}

func TestManagedCommandDispatchRejectsUnknownPlatform(t *testing.T) {
	f := newManagedCommandFixture(t)
	c := f.command("sccache")
	c.PlatformID = "windows-imaginary"
	if _, err := f.production.DescribeManagedCommands(f.directory, []ManagedCommand{c}); err == nil {
		t.Fatal("unknown platform accepted dispatch metadata")
	}
}

func TestManagedCommandOrdinaryEngineBesideFrontends(t *testing.T) {
	for _, name := range []string{"keroack-provision.exe", "keroack-provision-windows-x64.exe"} {
		t.Run(name, func(t *testing.T) {
			f := newManagedCommandFixture(t)
			if err := os.MkdirAll(f.directory, 0o755); err != nil {
				t.Fatal(err)
			}
			c := f.command("act")
			c.PlatformID = "windows-x64"
			c.Engine = writeManagedExecutable(t, f.directory, name, "ordinary engine")
			if _, err := f.production.PrepareManagedCommands(f.directory, []ManagedCommand{c}); err != nil {
				t.Fatal(err)
			}
			caller := []string{"", "config", "show"}
			got, engine, err := ManagedDispatch(c.Engine.Path, c.PlatformID, caller)
			if err != nil || !slices.Equal(got, caller) || engine != c.Engine.Path {
				t.Fatalf("ordinary engine acquired frontend dispatch: %#v %s %v", got, engine, err)
			}
			recordPath := filepath.Join(f.directory, managedCommandsRecordName)
			body, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			mustWriteDispatch(t, recordPath, []byte("{"))
			got, _, err = ManagedDispatch(c.Engine.Path, c.PlatformID, caller)
			if err != nil || !slices.Equal(got, caller) {
				t.Fatalf("ordinary source engine depends on frontend metadata: %#v %v", got, err)
			}
			mustWriteDispatch(t, recordPath, body)
			moved := filepath.Join(f.directory, "redirected.exe")
			mustWriteDispatch(t, moved, []byte("ordinary engine"))
			if _, _, err := ManagedDispatch(moved, c.PlatformID, caller); err == nil {
				t.Fatal("renamed frontend accepted as an ordinary engine")
			}
			changeDispatchRecord(t, f, func(r *managedCommandsRecord) { r.Commands = nil })
			if _, _, err := ManagedDispatch(moved, c.PlatformID, caller); err == nil {
				t.Fatal("empty record supplied ordinary invocation fallback")
			}
		})
	}
}

func TestManagedCommandNativeDispatchRejectsRedirectedAncestors(t *testing.T) {
	for _, role := range []string{"entrypoint", "engine and raw"} {
		t.Run(role, func(t *testing.T) {
			f, c, path := nativeDispatchFixture(t, "sccache")
			target := filepath.Dir(f.directory)
			if role == "engine and raw" {
				target = filepath.Dir(filepath.Dir(c.Engine.Path))
			}
			moved := target + "-moved"
			if err := os.Rename(target, moved); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.RemoveAll(moved); err != nil {
					t.Error(err)
				}
			})
			if err := os.Symlink(moved, target); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if _, _, err := ManagedDispatch(path, c.PlatformID, nil); err == nil {
				t.Fatal("redirected ancestor supplied dispatch")
			}
		})
	}
}

func TestManagedCommandRenamedFrontendNeverBecomesSource(t *testing.T) {
	for _, name := range []string{"renamed.exe", "keroack-provision-renamed.exe", "keroack-provision.exe.other", "keroack-provision-windows-arm64.exe"} {
		for _, state := range []string{"missing", "malformed", "stale"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				f, c, path := nativeDispatchFixture(t, "sccache")
				moved := filepath.Join(f.directory, name)
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				switch state {
				case "missing":
					mustRemove(t, filepath.Join(f.directory, managedCommandsRecordName))
				case "malformed":
					mustWriteDispatch(t, filepath.Join(f.directory, managedCommandsRecordName), []byte("{"))
				case "stale":
					mustWriteDispatch(t, c.Raw.Path, []byte("changed raw"))
				}
				if got, _, err := ManagedDispatch(moved, c.PlatformID, []string{"install"}); err == nil {
					t.Fatalf("renamed frontend bypassed verification: %#v", got)
				}
			})
		}
	}
}
