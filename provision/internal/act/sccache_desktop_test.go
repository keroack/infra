package act

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/keroack/infra/provision/internal/sccache"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDesktopIdentityAndGuestPaths(t *testing.T) {
	p, err := PlanDesktopSccache("C:/admitted/cache/sccache", "0.19.0")
	if err != nil {
		t.Fatal(err)
	}
	same, _ := PlanDesktopSccache("C:/admitted/cache/sccache", "0.19.0")
	next, _ := PlanDesktopSccache("C:/admitted/cache/sccache", "0.20.0")
	other, _ := PlanDesktopSccache("C:/admitted/other/sccache", "0.19.0")
	if p != same || p.Volume != next.Volume || p.Controller == next.Controller || p.Volume == other.Volume {
		t.Fatalf("physical/version authority divided incorrectly: %+v %+v %+v", p, next, other)
	}
	if p.GuestCache != p.Mount+"/sccache" || p.Coordination != p.GuestCache+".keroack-sccache" || p.JobMount() != "type=volume,src="+p.Volume+",dst="+p.Mount+",volume-nocopy" {
		t.Fatalf("guest paths do not share sibling protocol: %+v", p)
	}
	for _, values := range [][2]string{{"", "0.19.0"}, {"cache\nidentity", "0.19.0"}, {"cache", "../bad"}, {"cache", strings.Repeat("x", 100)}} {
		if _, err := PlanDesktopSccache(values[0], values[1]); err == nil {
			t.Fatalf("accepted invalid identity/version: %q", values)
		}
	}
}

func TestDesktopPreparationRequiresExplicitPrerequisites(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	calls := 0
	d := DesktopDockerFunc(func(context.Context, []string, []byte) ([]byte, error) { calls++; return nil, nil })
	for _, admission := range []DesktopAdmission{{}, {Endpoint: "tcp://localhost:2375", DaemonID: "daemon", Qualified: true}, {Endpoint: "unix:///docker.sock", DaemonID: "daemon"}} {
		_, err := (DesktopSccache{Docker: d, Admission: admission, Timeout: time.Second}).Prepare(context.Background(), p, desktopTestImage(), true)
		if err == nil || !strings.Contains(err.Error(), "prerequisite") {
			t.Fatalf("missing explicit prerequisite: %v", err)
		}
	}
	if calls != 0 {
		t.Fatalf("unqualified admission called Docker %d times", calls)
	}
}

// Each preparer has no shared Go lock/state; Docker is the only creation authority.
func TestDesktopConcurrentCreatorsAndPersistentRecovery(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	image := desktopTestImage()
	docker := newDesktopFake(p, image)
	docker.creators = make(chan struct{}, 2)
	docker.release = make(chan struct{})
	docker.volumePresent = false
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := (DesktopSccache{Docker: docker.run, Admission: desktopTestAdmission(), Timeout: time.Second}).Prepare(context.Background(), p, image, false)
			done <- err
		}()
	}
	for range 2 {
		select {
		case <-docker.creators:
		case <-time.After(time.Second):
			t.Fatal("independent creators did not reach Docker")
		}
	}
	close(docker.release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, job := range []string{"job-one", "job-two"} {
		if _, err := docker.run(context.Background(), []string{"--host", "unix:///docker.sock", "container", "create", "--name", job, "--mount", p.JobMount()}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := docker.run(context.Background(), []string{"--host", "unix:///docker.sock", "container", "rm", "job-one"}, nil); err != nil {
		t.Fatal(err)
	}
	docker.mu.Lock()
	if docker.jobs["job-two"] != p.Volume || len(docker.jobs) != 1 || !docker.running {
		t.Fatal("removing one guest killed peer controller or payload")
	}
	if docker.created != 1 || docker.creates != 2 || docker.ensures != 2 || docker.volumesCreated != 1 || docker.volumeCreates != 2 {
		t.Fatalf("unique name did not arbitrate race: %+v", docker)
	}
	// Removing an unrelated job has no ownership effect. VM/controller loss leaves the
	// local volume and container definition; a subsequent prepare starts the same ID.
	docker.running = false
	oldID := docker.container.ID
	docker.mu.Unlock()
	if _, err := (DesktopSccache{Docker: docker.run, Admission: desktopTestAdmission(), Timeout: time.Second}).Prepare(context.Background(), p, image, true); err != nil {
		t.Fatal(err)
	}
	docker.mu.Lock()
	defer docker.mu.Unlock()
	if docker.container.ID != oldID || docker.created != 1 || !docker.running || docker.removals != 0 {
		t.Fatalf("job/VM recovery changed persistent authority: %+v", docker)
	}
}

func TestDesktopRejectsConflictsAndUnsupportedStorage(t *testing.T) {
	for _, change := range []struct {
		name   string
		mutate func(*desktopFake)
	}{
		{"daemon identity", func(f *desktopFake) { f.daemon = "different" }},
		{"not Desktop", func(f *desktopFake) { f.operatingSystem = "Ubuntu" }},
		{"Windows daemon", func(f *desktopFake) { f.os = "windows" }},
		{"volume labels", func(f *desktopFake) { f.volume.Labels[desktopIdentityLabel] = "other" }},
		{"volume name", func(f *desktopFake) { f.volume.Name = "other" }},
		{"plugin volume", func(f *desktopFake) { f.volume.Driver = "plugin" }},
		{"network local volume", func(f *desktopFake) { f.volume.Options = map[string]string{"type": "nfs", "device": ":/cache"} }},
		{"volume scope", func(f *desktopFake) { f.volume.Scope = "global" }},
		{"container labels", func(f *desktopFake) { f.container.Config.Labels[desktopIdentityLabel] = "other" }},
		{"container name", func(f *desktopFake) { f.container.Name = "/someone-else" }},
		{"wrong mount", func(f *desktopFake) { f.container.Mounts[0].Destination = "/different" }},
		{"bind mount", func(f *desktopFake) { f.container.Mounts[0].Type = "bind" }},
		{"readonly volume", func(f *desktopFake) { f.container.Mounts[0].RW = false }},
		{"job lifetime", func(f *desktopFake) { f.container.HostConfig.AutoRemove = true }},
		{"restart policy", func(f *desktopFake) { f.container.HostConfig.RestartPolicy.Name = "no" }},
		{"network", func(f *desktopFake) { f.container.HostConfig.NetworkMode = "host" }},
		{"entrypoint", func(f *desktopFake) { f.container.Config.Entrypoint = []string{"/foreign"} }},
		{"command", func(f *desktopFake) { f.container.Config.Cmd = []string{"foreign"} }},
		{"image labels", func(f *desktopFake) { f.image.Config.Labels[desktopImageLabel] = "other" }},
		{"controller environment", func(f *desktopFake) { f.container.Config.Env = []string{"LD_PRELOAD=/foreign"} }},
		{"controller user", func(f *desktopFake) { f.container.Config.User = "foreign" }},
		{"image platform", func(f *desktopFake) { f.image.Architecture = "arm64" }},
		{"winner executable", func(f *desktopFake) {
			f.winnerImage = "sha256:" + strings.Repeat("f", 64)
			f.winnerProbe = `{"Protocol":1,"Version":"0.19.0","SHA256":"wrong"}`
		}},
		{"winner missing provenance label", func(f *desktopFake) {
			f.winnerImage = "sha256:" + strings.Repeat("f", 64)
			f.winnerLabels = map[string]string{"foreign": "label"}
		}},
		{"winner image", func(f *desktopFake) { f.winnerImage = "foreign" }},
		{"payload frontend", func(f *desktopFake) { f.probe = "unknown command" }},
		{"unprepared image", func(f *desktopFake) { f.missingImage = true }},
		{"missing controller frontend", func(f *desktopFake) { f.ensureError = fmt.Errorf("unknown command") }},
	} {
		t.Run(change.name, func(t *testing.T) {
			p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
			image := desktopTestImage()
			f := newDesktopFake(p, image)
			change.mutate(f)
			_, err := (DesktopSccache{Docker: f.run, Admission: desktopTestAdmission(), Timeout: time.Second}).Prepare(context.Background(), p, image, true)
			if err == nil {
				t.Fatal("accepted conflicting or unsupported arrangement")
			}
			if strings.HasPrefix(change.name, "winner") && f.running {
				t.Fatal("unverified winning controller started before payload admission")
			}
			if f.removals != 0 {
				t.Fatal("conflict removed someone else's resource")
			}
		})
	}
}

func TestDesktopOfflineAndBoundedFailure(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	image := desktopTestImage()
	f := newDesktopFake(p, image)
	d := DesktopSccache{Docker: f.run, Admission: desktopTestAdmission(), Timeout: time.Second}
	if _, err := d.Prepare(context.Background(), p, image, true); err != nil {
		t.Fatal(err)
	}
	if f.builds != 0 || f.pulls != 0 {
		t.Fatal("offline prepared payload used network build/pull")
	}
	f.missingImage = true
	if _, err := d.Prepare(context.Background(), p, image, true); err == nil || !strings.Contains(err.Error(), "prerequisite") {
		t.Fatalf("offline missing payload fallback: %v", err)
	}
	d.Docker = func(ctx context.Context, _ []string, _ []byte) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	d.Timeout = 20 * time.Millisecond
	start := time.Now()
	if _, err := d.Prepare(context.Background(), p, image, true); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("unbounded Docker wait: %v", err)
	}
}

func desktopTestAdmission() DesktopAdmission {
	return DesktopAdmission{Endpoint: "unix:///docker.sock", DaemonID: "daemon", Qualified: true}
}
func desktopTestImage() DesktopImage {
	return DesktopImage{tag: "keroack.invalid/sccache-desktop:test", key: strings.Repeat("a", 64), version: "0.19.0", platform: "linux/amd64", digest: strings.Repeat("b", 64)}
}

type desktopFake struct {
	mu                                                           sync.Mutex
	plan                                                         DesktopPlan
	payload                                                      DesktopImage
	daemon, os, operatingSystem, probe, winnerProbe, winnerImage string
	volume                                                       desktopVolume
	image                                                        desktopImageRecord
	container                                                    desktopContainer
	creators, release                                            chan struct{}
	creates, created, ensures, removals, builds, pulls           int
	volumePresent                                                bool
	volumesCreated, volumeCreates                                int
	running, missingImage                                        bool
	winnerLabels                                                 map[string]string
	jobs                                                         map[string]string
	ensureError                                                  error
}

func newDesktopFake(p DesktopPlan, i DesktopImage) *desktopFake {
	f := &desktopFake{plan: p, payload: i, daemon: "daemon", os: "linux", operatingSystem: "Docker Desktop", volumePresent: true}
	labels := map[string]string{"io.keroack.sccache.identity": p.identity, "io.keroack.sccache.daemon": "daemon", "io.keroack.sccache.protocol": "1", "io.keroack.sccache.version": p.version}
	f.volume = desktopVolume{Name: p.Volume, Driver: "local", Scope: "local", Labels: maps.Clone(labels)}
	f.image.ID = "sha256:" + strings.Repeat("c", 64)
	f.image.Os = "linux"
	f.image.Architecture = "amd64"
	f.image.Config.Labels = map[string]string{desktopImageLabel: i.key}
	f.container.ID = strings.Repeat("d", 64)
	f.container.Name = "/" + p.Controller
	f.container.Config.Labels = maps.Clone(labels)
	f.container.Config.Entrypoint = []string{"/opt/keroack/engine"}
	f.container.Config.Cmd = []string{"sccache", "desktop-controller", "--cache", p.GuestCache, "--version", p.version}
	f.container.HostConfig.RestartPolicy.Name = "always"
	f.container.HostConfig.NetworkMode = "none"
	f.container.HostConfig.ReadonlyRootfs = true
	f.container.Mounts = []desktopMount{{Type: "volume", Name: p.Volume, Destination: p.Mount, Driver: "local", RW: true}}
	f.winnerImage = f.image.ID
	f.probe = fmt.Sprintf(`{"Protocol":1,"Version":"0.19.0","SHA256":%q}`, i.digest)
	f.winnerProbe = f.probe
	f.jobs = map[string]string{}
	return f
}
func (f *desktopFake) run(ctx context.Context, args []string, body []byte) ([]byte, error) {
	if len(args) < 4 || args[0] != "--host" || args[1] != "unix:///docker.sock" {
		return nil, fmt.Errorf("implicit Docker context: %v", args)
	}
	args = args[2:]
	if len(args) > 3 && args[0] == "container" && args[1] == "create" && args[3] == f.plan.Controller && f.creators != nil {
		select {
		case f.creators <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-f.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := func(v any) ([]byte, error) { return json.Marshal(v) }
	switch args[0] + " " + args[1] {
	case "info --format":
		return out(map[string]string{"ID": f.daemon, "OSType": f.os, "OperatingSystem": f.operatingSystem})
	case "image inspect":
		if f.missingImage {
			return nil, fmt.Errorf("image absent")
		}
		if args[len(args)-1] == f.winnerImage {
			winner := f.image
			winner.ID = f.winnerImage
			if f.winnerLabels != nil {
				winner.Config.Labels = f.winnerLabels
			}
			return out(winner)
		}
		return out(f.image)
	case "run --rm":
		if len(args) != 10 || !slices.Equal(args[:7], []string{"run", "--rm", "--pull=never", "--network=none", "--read-only", "--entrypoint", "/opt/keroack/engine"}) || !slices.Equal(args[8:], []string{"sccache", "desktop-protocol"}) {
			return nil, fmt.Errorf("unqualified payload probe: %v", args)
		}
		if args[7] != f.image.ID {
			return []byte(f.winnerProbe), nil
		}
		return []byte(f.probe), nil
	case "volume create":
		f.volumeCreates++
		if !f.volumePresent {
			f.volumePresent = true
			f.volumesCreated++
		}
		if !slices.Contains(args, "--driver") || !slices.Contains(args, "local") || slices.Contains(args, "io.keroack.sccache.version="+f.plan.version) || !slices.Contains(args, "io.keroack.sccache.identity="+f.plan.identity) || !slices.Contains(args, "io.keroack.sccache.daemon=daemon") || !slices.Contains(args, "io.keroack.sccache.protocol=1") {
			return nil, fmt.Errorf("volume identity depends on version or lacks physical identity: %v", args)
		}
		return []byte(f.volume.Name), nil
	case "volume inspect":
		if !f.volumePresent {
			return nil, fmt.Errorf("volume absent")
		}
		return out(f.volume)
	case "container create":
		if len(args) > 3 && strings.HasPrefix(args[3], "job-") {
			if !slices.Contains(args, "type=volume,src="+f.plan.Volume+",dst="+f.plan.Mount+",volume-nocopy") {
				return nil, fmt.Errorf("guest mount diverged")
			}
			f.jobs[args[3]] = f.plan.Volume
			return []byte(args[3]), nil
		}
		f.creates++
		if f.created != 0 {
			return nil, fmt.Errorf("unique name conflict")
		}
		for _, bad := range []string{"--rm", "--volumes-from", "--privileged"} {
			if slices.Contains(args, bad) {
				return nil, fmt.Errorf("job-owned or privileged controller")
			}
		}
		if !slices.Contains(args, "type=volume,src="+f.plan.Volume+",dst="+f.plan.Mount+",volume-nocopy") || !slices.Contains(args, "--pull=never") || !slices.Contains(args, "--restart=always") {
			return nil, fmt.Errorf("unsafe create: %v", args)
		}
		f.created++
		return []byte(f.container.ID), nil
	case "container rm":
		delete(f.jobs, args[2])
		return nil, nil
	case "container inspect":
		body, _ := json.Marshal(f.container)
		var record map[string]any
		_ = json.Unmarshal(body, &record)
		record["Image"] = f.winnerImage
		return out(record)
	case "container start":
		if args[len(args)-1] != f.container.ID {
			return nil, fmt.Errorf("start by mutable name")
		}
		f.running = true
		return nil, nil
	case "exec " + strings.Repeat("d", 64):
		if !f.running || !slices.Equal(args[2:], []string{"/opt/keroack/engine", "sccache", "desktop-ensure", "--cache", f.plan.GuestCache, "--version", f.plan.version}) {
			return nil, fmt.Errorf("incorrect readiness invocation: %v", args)
		}
		f.ensures++
		return nil, f.ensureError
	case "build -q":
		f.builds++
		return nil, fmt.Errorf("fake build failure")
	default:
		if args[0] == "pull" {
			f.pulls++
		}
		if slices.Contains(args, "rm") {
			f.removals++
		}
		return nil, fmt.Errorf("unexpected Docker operation: %v", args)
	}
}

func TestDesktopControllerSharedAcrossPreparedImageRevisions(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	image := desktopTestImage()
	f := newDesktopFake(p, image)
	d := DesktopSccache{Docker: f.run, Admission: desktopTestAdmission(), Timeout: time.Second}
	if _, err := d.Prepare(context.Background(), p, image, false); err != nil {
		t.Fatal(err)
	}
	// Another repository/catalog can prepare a different engine build for the same
	// executable version. Neither image revision owns a separate controller namespace.
	image.key = strings.Repeat("e", 64)
	image.tag = "keroack.invalid/sccache-desktop:other"
	f.image.Config.Labels["io.keroack.sccache.image"] = image.key
	f.winnerImage = "sha256:" + strings.Repeat("f", 64)
	if _, err := d.Prepare(context.Background(), p, image, false); err != nil {
		t.Fatal(err)
	}
	if f.created != 1 || f.ensures != 2 {
		t.Fatalf("image revision divided service: created=%d ensures=%d", f.created, f.ensures)
	}
}

func TestDesktopPreparationRejectsModifiedPlanAndDaemonReplacement(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	image := desktopTestImage()
	f := newDesktopFake(p, image)
	d := DesktopSccache{Docker: f.run, Admission: desktopTestAdmission(), Timeout: time.Second}
	invalidCalls := 0
	d.Docker = func(ctx context.Context, args []string, body []byte) ([]byte, error) {
		invalidCalls++
		return f.run(ctx, args, body)
	}
	bad := p
	bad.Mount = "/host/socket"
	if _, err := d.Prepare(context.Background(), bad, image, false); err == nil || invalidCalls != 0 {
		t.Fatalf("tampered mount was not rejected before mutation: %v", err)
	}
	count := 0
	d.Docker = func(ctx context.Context, args []string, body []byte) ([]byte, error) {
		if len(args) > 2 && args[2] == "info" {
			count++
			if count == 2 {
				f.daemon = "replacement"
			}
		}
		return f.run(ctx, args, body)
	}
	if _, err := d.Prepare(context.Background(), p, image, false); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("daemon replacement returned successful attachment: %v", err)
	}
}

func TestDesktopGuestContextReusesLinuxAuthority(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	executable := sccache.ExecutableIdentity{Path: "/opt/keroack/sccache/sccache", SHA256: strings.Repeat("b", 64), FileID: "guest-file"}
	c, err := p.GuestContext(executable, []string{"/work/repository"}, 123)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := c.Plan()
	if err != nil || c.Realm != sccache.DesktopLinux || c.Executable != executable || c.BudgetBytes != 123 || !slices.Equal(c.Roots, []string{"/work/repository"}) || layout.Payload != p.GuestCache || layout.Coordination != p.Coordination || layout.Socket != p.Coordination+"/0.19.0/server.sock" {
		t.Fatalf("Desktop guests diverged from Linux sibling authority: %+v %+v %v", c, layout, err)
	}
	if _, err := p.GuestContext(executable, []string{"work/repository"}, 0); err == nil {
		t.Fatal("guest context bypassed canonical launcher admission")
	}
	// A guest compiling outside every checkout registers no root.
	if c, err := p.GuestContext(executable, nil, 0); err != nil || c.Roots != nil {
		t.Fatalf("guest context outside every checkout: %+v %v", c, err)
	}
}
