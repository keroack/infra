package act

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/keroack/infra/provision/internal/sccache"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DesktopPlan consumes an admitted physical identity; it does not resolve host paths.
// Its volume is separate from the host payload. Repository/job/catalog/act roots are absent.
type DesktopPlan struct {
	Volume, Controller, Mount, GuestCache, Coordination string
	identity, version                                   string
}

var desktopVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

func PlanDesktopSccache(physicalCache, version string) (DesktopPlan, error) {
	if strings.TrimSpace(physicalCache) == "" || !utf8.ValidString(physicalCache) || strings.ContainsAny(physicalCache, "\x00\r\n") || !desktopVersion.MatchString(version) {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache requires admitted physical identity and version")
	}
	return planDesktopIdentity(hash(physicalCache), version)
}

func planDesktopIdentity(identity, version string) (DesktopPlan, error) {
	mount := "/k/s/" + identity[:32]
	cache := mount + "/sccache"
	coordination := cache + ".keroack-sccache"
	if len(coordination+"/"+version+"/server.sock") > 107 {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache exceeds Linux socket pathname limit")
	}
	return DesktopPlan{Volume: "keroack-sccache-" + identity[:32], Controller: "keroack-sccache-" + hash(identity + ":" + version)[:32], Mount: mount, GuestCache: cache, Coordination: coordination, identity: identity, version: version}, nil
}

// JobMount is Docker's volume syntax, never a host directory for MkdirAll.
func (p DesktopPlan) JobMount() string {
	return "type=volume,src=" + p.Volume + ",dst=" + p.Mount + ",volume-nocopy"
}

// DesktopDockerFunc must honor ctx, including cancellation of any subprocess it starts.
type DesktopDockerFunc func(context.Context, []string, []byte) ([]byte, error)

// Qualified is supplied only after local Desktop VM/UID/locking qualification. A local
// endpoint and a Linux daemon alone do not establish socket or filesystem interoperability.
type DesktopAdmission struct {
	Endpoint, DaemonID string
	Qualified          bool
}
type DesktopImage struct {
	tag, key, version, platform, digest string
	context                             []byte
}
type DesktopSccache struct {
	Docker    DesktopDockerFunc
	Admission DesktopAdmission
	Timeout   time.Duration
}

// Prepare is explicitly invoked and never changes live act routing. Offline permits
// only an already prepared local image; it never pulls, builds, or installs in a job.
// Native gap: Docker has unique names and persistent volumes, but no cache-aware
// Linux lifetime service or admission of compatible controller payloads.
func (d DesktopSccache) Prepare(parent context.Context, p DesktopPlan, image DesktopImage, offline bool) (DesktopPlan, error) {
	var expected DesktopPlan
	if desktopDigest.MatchString(p.identity) && desktopVersion.MatchString(p.version) {
		expected, _ = planDesktopIdentity(p.identity, p.version)
	}
	if d.Docker == nil || d.Timeout <= 0 || !d.Admission.Qualified || strings.TrimSpace(d.Admission.DaemonID) == "" ||
		!(strings.HasPrefix(d.Admission.Endpoint, "unix:///") || strings.HasPrefix(d.Admission.Endpoint, "npipe:////./pipe/")) || strings.ContainsAny(d.Admission.Endpoint, "\x00\r\n") ||
		p.identity == "" || p != expected || image.key == "" || image.version != p.version {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache prerequisite: qualified local Desktop daemon, physical plan, matching prepared payload and bounded Docker runner")
	}
	ctx, cancel := context.WithTimeout(parent, d.Timeout)
	defer cancel()
	if err := d.daemon(ctx); err != nil {
		return DesktopPlan{}, err
	}
	var prepared desktopImageRecord
	err := d.inspect(ctx, "image", image.tag, &prepared)
	if (err != nil || prepared.Config.Labels[desktopImageLabel] != image.key) && !offline {
		if len(image.context) == 0 {
			return DesktopPlan{}, fmt.Errorf("Desktop sccache prerequisite: tracked controller build inputs")
		}
		if _, err = d.call(ctx, image.context, "build", "-q", "--platform", image.platform, "--label", desktopImageLabel+"="+image.key, "--label", "io.keroack.cache.family=act", "-t", image.tag, "-"); err != nil {
			return DesktopPlan{}, fmt.Errorf("Desktop sccache image build: %w", err)
		}
		err = d.inspect(ctx, "image", image.tag, &prepared)
	}
	if err != nil {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache prerequisite: prepare the controller image online: %w", err)
	}
	if !desktopImageID.MatchString(prepared.ID) || prepared.Os != "linux" || "linux/"+prepared.Architecture != image.platform || prepared.Config.Labels[desktopImageLabel] != image.key {
		return DesktopPlan{}, fmt.Errorf("conflicting Desktop sccache image identity or platform")
	}
	if err := d.probePayload(ctx, prepared.ID, image); err != nil {
		return DesktopPlan{}, err
	}
	labels := desktopLabels(p, d.Admission.DaemonID)
	if !offline {
		args := []string{"volume", "create", "--driver", "local"}
		args = append(args, desktopLabelArgs(desktopVolumeLabels(p, d.Admission.DaemonID))...)
		if _, err := d.call(ctx, nil, append(args, p.Volume)...); err != nil {
			return DesktopPlan{}, err
		}
	}
	var volume desktopVolume
	if err := d.inspect(ctx, "volume", p.Volume, &volume); err != nil {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache prerequisite: prepared local volume: %w", err)
	}
	if volume.Name != p.Volume || volume.Driver != "local" || volume.Scope != "local" || len(volume.Options) != 0 || !desktopHasLabels(volume.Labels, desktopVolumeLabels(p, d.Admission.DaemonID)) {
		return DesktopPlan{}, fmt.Errorf("conflicting Desktop sccache volume; requires named local storage without driver options")
	}
	args := []string{"container", "create", "--name", p.Controller, "--pull=never", "--restart=always", "--network=none", "--read-only", "--mount", p.JobMount(), "--entrypoint", desktopEngine}
	args = append(args, desktopLabelArgs(labels)...)
	args = append(args, prepared.ID)
	args = append(args, desktopControllerArgs(p)...)
	// Docker arbitrates independent creators. Always inspect the winner, including on
	// create failure; never classify a localized error string or remove a conflicting name.
	_, createErr := d.call(ctx, nil, args...)
	var controller desktopContainer
	if err := d.inspect(ctx, "container", p.Controller, &controller); err != nil {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache controller unavailable (create: %v): %w", createErr, err)
	}
	if !desktopImageID.MatchString(controller.Image) || !desktopContainerID.MatchString(controller.ID) || controller.Name != "/"+p.Controller || !desktopHasLabels(controller.Config.Labels, labels) ||
		!slices.Equal(controller.Config.Entrypoint, []string{desktopEngine}) || !slices.Equal(controller.Config.Cmd, desktopControllerArgs(p)) ||
		controller.HostConfig.AutoRemove || !controller.HostConfig.ReadonlyRootfs || controller.HostConfig.RestartPolicy.Name != "always" || controller.HostConfig.NetworkMode != "none" ||
		len(controller.Mounts) != 1 || controller.Mounts[0] != (desktopMount{Type: "volume", Name: p.Volume, Destination: p.Mount, Driver: "local", RW: true}) {
		return DesktopPlan{}, fmt.Errorf("conflicting Desktop sccache controller name, labels, mount or lifetime configuration")
	}
	winner := prepared
	if controller.Image != prepared.ID {
		winner = desktopImageRecord{}
		if err := d.inspect(ctx, "image", controller.Image, &winner); err != nil {
			return DesktopPlan{}, fmt.Errorf("Desktop sccache prerequisite: winner image unavailable: %w", err)
		}
		if winner.ID != controller.Image || winner.Os != "linux" || "linux/"+winner.Architecture != image.platform || !desktopDigest.MatchString(winner.Config.Labels[desktopImageLabel]) {
			return DesktopPlan{}, fmt.Errorf("conflicting Desktop sccache winner image provenance")
		}
		if err := d.probePayload(ctx, winner.ID, image); err != nil {
			return DesktopPlan{}, err
		}
	}
	if controller.Config.User != winner.Config.User || !slices.Equal(controller.Config.Env, winner.Config.Env) {
		return DesktopPlan{}, fmt.Errorf("conflicting Desktop sccache controller execution environment")
	}

	if _, err := d.call(ctx, nil, "container", "start", controller.ID); err != nil {
		return DesktopPlan{}, err
	}
	args = append([]string{"exec", controller.ID, desktopEngine, "sccache", "desktop-ensure"}, desktopCacheArgs(p)...)
	if _, err := d.call(ctx, nil, args...); err != nil {
		return DesktopPlan{}, fmt.Errorf("Desktop sccache prerequisite: controller managed preparation failed: %w", err)
	}
	if err := d.daemon(ctx); err != nil {
		return DesktopPlan{}, err
	}
	return p, nil
}

func (d DesktopSccache) probePayload(ctx context.Context, id string, image DesktopImage) error {
	body, err := d.call(ctx, nil, "run", "--rm", "--pull=never", "--network=none", "--read-only", "--entrypoint", desktopEngine, id, "sccache", "desktop-protocol")
	var payload struct {
		Protocol        int
		Version, SHA256 string
	}
	if err != nil || json.Unmarshal(body, &payload) != nil || payload.Protocol != sccache.Protocol || payload.Version != image.version || payload.SHA256 != image.digest {
		return fmt.Errorf("Desktop sccache prerequisite: image needs the verified Linux payload and managed Desktop CLI frontends: %v", err)
	}
	return nil
}

// RunDesktopDocker uses an explicit endpoint supplied in args by DesktopSccache.
func RunDesktopDocker(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	command := exec.CommandContext(ctx, "docker", args...)
	command.Stdin = bytes.NewReader(stdin)
	command.WaitDelay = time.Second
	return command.Output()
}

func (d DesktopSccache) call(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return d.Docker(ctx, append([]string{"--host", d.Admission.Endpoint}, args...), stdin)
}
func (d DesktopSccache) inspect(ctx context.Context, kind, name string, out any) error {
	body, err := d.call(ctx, nil, kind, "inspect", "--format", "{{json .}}", name)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}
func (d DesktopSccache) daemon(ctx context.Context) error {
	body, err := d.call(ctx, nil, "info", "--format", "{{json .}}")
	if err != nil {
		return err
	}
	var info struct{ ID, OSType, OperatingSystem string }
	if json.Unmarshal(body, &info) != nil || info.ID != d.Admission.DaemonID || info.OSType != "linux" || info.OperatingSystem != "Docker Desktop" {
		return fmt.Errorf("Desktop sccache prerequisite: admitted Docker Desktop Linux daemon identity changed or unsupported")
	}
	return nil
}
func desktopLabelArgs(labels map[string]string) []string {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var args []string
	for _, key := range keys {
		args = append(args, "--label", key+"="+labels[key])
	}
	return args
}
func desktopHasLabels(got, want map[string]string) bool {
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

const (
	desktopIdentityLabel = "io.keroack.sccache.identity"
	desktopImageLabel    = "io.keroack.sccache.image"
	desktopEngine        = "/opt/keroack/engine"
)

type desktopVolume struct {
	Name, Driver, Scope string
	Labels, Options     map[string]string
}
type desktopMount struct {
	Type, Name, Destination, Driver string
	RW                              bool
}
type desktopImageRecord struct {
	ID, Os, Architecture string
	Config               struct {
		Labels map[string]string
		Env    []string
		User   string
	}
}
type desktopContainer struct {
	ID, Name, Image string
	Config          struct {
		Labels          map[string]string
		Entrypoint, Cmd []string
		Env             []string
		User            string
	}
	HostConfig struct {
		AutoRemove, ReadonlyRootfs bool
		NetworkMode                string
		RestartPolicy              struct{ Name string }
	}
	Mounts []desktopMount
}

var desktopDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var desktopImageID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var desktopContainerID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func desktopVolumeLabels(p DesktopPlan, daemon string) map[string]string {
	return map[string]string{desktopIdentityLabel: p.identity, "io.keroack.sccache.daemon": daemon, "io.keroack.sccache.protocol": strconv.Itoa(sccache.Protocol)}
}
func desktopLabels(p DesktopPlan, daemon string) map[string]string {
	labels := desktopVolumeLabels(p, daemon)
	labels["io.keroack.sccache.version"] = p.version
	return labels
}
func desktopCacheArgs(p DesktopPlan) []string {
	return []string{"--cache", p.GuestCache, "--version", p.version}
}
func desktopControllerArgs(p DesktopPlan) []string {
	return append([]string{"sccache", "desktop-controller"}, desktopCacheArgs(p)...)
}
