package imagetest_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const (
	imgDelivHarbor      = "harbor.example.test"
	imgDelivProject     = "core"
	imgDelivName        = "core-service"
	imgDelivWorker      = "core-worker"
	imgDelivBuilder     = "keroack/core"
	imgDelivMirror      = "ghcr.io/keroack"
	imgDelivHarborImage = imgDelivHarbor + "/" + imgDelivProject + "/" + imgDelivName
	imgDelivMirrorImage = imgDelivMirror + "/" + imgDelivProject + "/" + imgDelivName
	imgDelivBuild       = ".github/workflows/build-image.yaml"
	imgDelivChecks      = ".github/workflows/quality.yaml"
	imgDelivManifest    = "application/vnd.oci.image.manifest.v1+json"
	imgDelivIndex       = "application/vnd.oci.image.index.v1+json"
	imgDelivDelivery    = "application/vnd.keroack.delivery.v1+json"
	imgDelivReceipt     = "application/vnd.keroack.image-receipt.v1+json"
	imgDelivStatement   = "Qualified by the success on main of each run named here, of the builder's build workflow and, " +
		"where the delivery table names one, its checks workflow: conclusions of runs whose workflows " +
		"the builder's authors control."
	imgDelivManifestFailure = `time="2026-11-15T13:18:00Z" level=fatal msg="Error parsing image name ` +
		`\"{reference}\": reading manifest {tag} in {image}: {answer}"`
	imgDelivArtifacts103   = "/repos/" + imgDelivBuilder + "/actions/runs/103/artifacts"
	imgDelivDescriptorPath = "/repos/" + imgDelivBuilder + "/contents/.keroack/images.json"
	imgDelivRuns           = "/repos/" + imgDelivBuilder + "/actions/workflows/build-image.yaml/runs"
	imgDelivDeclarations   = "/git/matching-refs/tags/deliver"
	imgDelivPage           = "/repos/" + imgDelivBuilder + "/commits"
	imgDelivLink           = `<https://api.github.com/repositories/1/git/matching-refs/tags/deliver?page=2>; rel="next"`
	imgDelivUnreadable     = "GitHub answered an unreadable body for {path}: nothing changed this pass"
	imgDelivNotBound       = "not bound this pass"
	imgDelivAnotherCommit  = "only a new commit the owner accepts can carry its change"
)

func imgDelivSHA1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

var (
	imgDelivCluster    = strings.Repeat("c", 40)
	imgDelivFetchImage = "registry.example.test/publisher@sha256:" + strings.Repeat("f", 64)
	imgDelivAnother    = "sha256:" + strings.Repeat("9", 64)

	imgDelivC0 = imgDelivSHA1Hex("c0")
	imgDelivC1 = imgDelivSHA1Hex("c1")
	imgDelivC2 = imgDelivSHA1Hex("c2")
	imgDelivC3 = imgDelivSHA1Hex("c3")
	imgDelivC4 = imgDelivSHA1Hex("c4")
	imgDelivC5 = imgDelivSHA1Hex("c5")
	imgDelivC6 = imgDelivSHA1Hex("c6")
	imgDelivC7 = imgDelivSHA1Hex("c7")
	imgDelivC8 = imgDelivSHA1Hex("c8")
	imgDelivC9 = imgDelivSHA1Hex("c9")

	imgDelivT1   = imgDelivSHA1Hex("t1")
	imgDelivT2   = imgDelivSHA1Hex("t2")
	imgDelivT3   = imgDelivSHA1Hex("t3")
	imgDelivTree = imgDelivSHA1Hex("tree")
	imgDelivBlob = imgDelivSHA1Hex("blob")
	imgDelivX    = [10]string{
		imgDelivSHA1Hex("x0"), imgDelivSHA1Hex("x1"), imgDelivSHA1Hex("x2"),
		imgDelivSHA1Hex("x3"), imgDelivSHA1Hex("x4"), imgDelivSHA1Hex("x5"),
		imgDelivSHA1Hex("x6"), imgDelivSHA1Hex("x7"), imgDelivSHA1Hex("x8"),
		imgDelivSHA1Hex("x9"),
	}

	imgDelivQuery   = "?branch=main&head_sha=" + imgDelivC2 + "&per_page=100"
	imgDelivExpired = fmt.Sprintf(
		"%s@%s run 102: artifact %s.oci.tar has expired: a full re-run of run 102 of %s, where GitHub still allows one, builds it again",
		imgDelivBuilder, imgDelivC2, imgDelivName, imgDelivBuild,
	)

	imgDelivRows = map[string]string{
		"checks": fmt.Sprintf("builder %s %s %s push,workflow_dispatch", imgDelivBuilder, imgDelivBuild, imgDelivChecks),
		"none":   fmt.Sprintf("builder %s %s none workflow_dispatch", imgDelivBuilder, imgDelivBuild),
	}
	imgDelivEvent = map[string]string{
		"checks": "push",
		"none":   "workflow_dispatch",
	}
	imgDelivAbsent = map[string]string{
		imgDelivHarbor: "Error listing repository tags: fetching tags list: unknown: repository {repository} not found",
		"ghcr.io":      "Error listing repository tags: fetching tags list: unknown: repository {repository} not found",
	}
	imgDelivAuthorizationRefusals = []string{
		"unauthorized: user name unknown",
		"denied: repository rehearsal/api not found",
		"forbidden: artifact rehearsal/api:tag not found",
		"unauthorized: unauthorized to access repository: rehearsal/api, action: pull: " +
			"unauthorized to access repository: rehearsal/api, action: pull",
	}
	imgDelivDenialWords = []string{"unauthorized", "denied", "forbidden"}
)

type imgDelivRefRefusal struct {
	name    string
	refusal string
}

func imgDelivReferenceRefusals() []imgDelivRefRefusal {
	out := make([]imgDelivRefRefusal, 0, len(imgDelivDenialWords)+2)
	for _, word := range imgDelivDenialWords {
		out = append(out, imgDelivRefRefusal{
			name:    word + "-api",
			refusal: "denied: repository {path} not found",
		})
	}
	out = append(out,
		imgDelivRefRefusal{name: "un", refusal: "unauthorized: artifact {path}:{tag} not found"},
		imgDelivRefRefusal{name: "api", refusal: "unknown: repository {path} not found, denied/{path}"},
	)
	return out
}

func imgDelivEmpty() map[string]any {
	return map[string]any{
		"mediaType": "application/vnd.oci.empty.v1+json",
		"digest":    "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
		"size":      2,
	}
}

func imgDelivDelivered() map[string]any {
	return map[string]any{
		imgDelivC1:               "sha256:" + strings.Repeat("1", 64),
		imgDelivC1 + ".delivery": "sha256:" + strings.Repeat("2", 64),
	}
}

func imgDelivThree() map[string]any {
	return map[string]any{
		imgDelivC3:               "sha256:" + strings.Repeat("5", 64),
		imgDelivC3 + ".delivery": "sha256:" + strings.Repeat("6", 64),
	}
}

func imgDelivLimitedHeaders() map[string]string {
	return map[string]string{"x-ratelimit-remaining": "0"}
}

func imgDelivToolchain(t testing.TB) map[string]string {
	t.Helper()
	raw := infratest.ReadJSONMap(t, infratest.RepoPath(t, "tools", "internal", "images", "toolchain.json"))
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func imgDelivDeliverPath(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "cmd", "images", "deliver.sh")
}

// --- JSON & digest helpers ---

func imgDelivDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func imgDelivDescriptor(mediaType string, data []byte) map[string]any {
	return map[string]any{
		"mediaType": mediaType,
		"digest":    imgDelivDigest(data),
		"size":      len(data),
	}
}

func imgDelivCompactJSONBytes(t testing.TB, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatalf("compact json encode: %v", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func imgDelivCompactJSON(t testing.TB, v any) string {
	t.Helper()
	return string(imgDelivCompactJSONBytes(t, v))
}

func imgDelivIndentJSONBytes(t testing.TB, v any, indent string) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		t.Fatalf("indent json encode: %v", err)
	}
	return buf.Bytes()
}

func imgDelivParseJSON(t testing.TB, data []byte) any {
	t.Helper()
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal json (%s): %v", string(data), err)
	}
	return out
}

func imgDelivParseJSONMap(t testing.TB, data []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal json map (%s): %v", string(data), err)
	}
	return out
}

func imgDelivDeepCloneJSON(t testing.TB, v any) any {
	t.Helper()
	return imgDelivParseJSON(t, imgDelivCompactJSONBytes(t, v))
}

func imgDelivAssertJSONEqual(t testing.TB, got, want any, msgAndArgs ...any) {
	t.Helper()
	gotNorm := imgDelivParseJSON(t, imgDelivCompactJSONBytes(t, got))
	wantNorm := imgDelivParseJSON(t, imgDelivCompactJSONBytes(t, want))
	if !reflect.DeepEqual(gotNorm, wantNorm) {
		extra := ""
		if len(msgAndArgs) > 0 {
			extra = fmt.Sprintf(" (%v)", msgAndArgs)
		}
		t.Fatalf("JSON mismatch%s\ngot:  %s\nwant: %s",
			extra, imgDelivCompactJSON(t, gotNorm), imgDelivCompactJSON(t, wantNorm))
	}
}

// --- OCI images, records, indices, archives, layouts ---

type imgDelivImage struct {
	manifest []byte
	blobs    map[string][]byte
}

func imgDelivImagesEqual(a, b imgDelivImage) bool {
	if !bytes.Equal(a.manifest, b.manifest) || len(a.blobs) != len(b.blobs) {
		return false
	}
	for k, va := range a.blobs {
		vb, ok := b.blobs[k]
		if !ok || !bytes.Equal(va, vb) {
			return false
		}
	}
	return true
}

func imgDelivRepeatedConfiguration(data []byte) []byte {
	replaced := bytes.Replace(data[1:], []byte(`"config":{"Labels":{}}`), []byte(`"config":{"User":"1002"}`), 1)
	return append([]byte(`{"config":{"Labels":{"org.opencontainers.image.source":"https://github.com/keroack/core"},"User":"0"},`), replaced...)
}

type imgDelivNamedTransform struct {
	name      string
	transform func([]byte) []byte
}

func imgDelivRepeatedConfigs() []imgDelivNamedTransform {
	return []imgDelivNamedTransform{
		{
			name:      "an earlier and a later config object",
			transform: imgDelivRepeatedConfiguration,
		},
		{
			name: "identical scalar labels",
			transform: func(data []byte) []byte {
				return bytes.Replace(data, []byte(`"Labels":{}`), []byte(`"Labels":{"repeat":1,"repeat":1}`), 1)
			},
		},
		{
			name: "an array object's repeated key",
			transform: func(data []byte) []byte {
				out := append([]byte(nil), data[:len(data)-1]...)
				return append(out, []byte(`,"extra":[{"repeat":1,"repeat":2}]}`)...)
			},
		},
		{
			name: "a repeated empty container",
			transform: func(data []byte) []byte {
				out := append([]byte(nil), data[:len(data)-1]...)
				return append(out, []byte(`,"extra":{},"extra":[]}`)...)
			},
		},
	}
}

func imgDelivComplexConfiguration(data []byte) []byte {
	out := append([]byte(nil), data[:len(data)-1]...)
	return append(out, []byte(`,"nested":[[],{},[{"same":1},{"same":2}]],"number":1e2}`)...)
}

type imgDelivOCIImageOpts struct {
	os                string
	arch              string
	sourceLabel       string
	hasSourceLabel    bool
	layer             []byte
	manifestExtra     map[string]any
	layerExtra        map[string]any
	configExtra       map[string]any
	manifestTail      []byte
	configTail        []byte
	manifestTransform func([]byte) []byte
	configTransform   func([]byte) []byte
}

func imgDelivOCIImage(t testing.TB, opts imgDelivOCIImageOpts) imgDelivImage {
	t.Helper()
	osName := opts.os
	if osName == "" {
		osName = "linux"
	}
	arch := opts.arch
	if arch == "" {
		arch = "amd64"
	}
	labels := map[string]any{}
	if opts.hasSourceLabel || opts.sourceLabel != "" {
		labels["org.opencontainers.image.source"] = opts.sourceLabel
	}
	cfg := map[string]any{
		"architecture": arch,
		"os":           osName,
		"config":       map[string]any{"Labels": labels},
	}
	for k, v := range opts.configExtra {
		cfg[k] = v
	}
	configBytes := append(imgDelivCompactJSONBytes(t, cfg), opts.configTail...)
	if opts.configTransform != nil {
		configBytes = opts.configTransform(configBytes)
	}

	layerDesc := imgDelivDescriptor("application/vnd.oci.image.layer.v1.tar", opts.layer)
	for k, v := range opts.layerExtra {
		layerDesc[k] = v
	}
	manifest := map[string]any{
		"schemaVersion": 2,
		"mediaType":     imgDelivManifest,
		"config":        imgDelivDescriptor("application/vnd.oci.image.config.v1+json", configBytes),
		"layers":        []any{layerDesc},
	}
	for k, v := range opts.manifestExtra {
		if v == nil {
			delete(manifest, k)
		} else {
			manifest[k] = v
		}
	}
	manifestBytes := append(imgDelivCompactJSONBytes(t, manifest), opts.manifestTail...)
	if opts.manifestTransform != nil {
		manifestBytes = opts.manifestTransform(manifestBytes)
	}
	blobs := map[string][]byte{
		imgDelivDigest(manifestBytes): manifestBytes,
		imgDelivDigest(configBytes):   configBytes,
		imgDelivDigest(opts.layer):    append([]byte(nil), opts.layer...),
	}
	return imgDelivImage{manifest: manifestBytes, blobs: blobs}
}

type imgDelivLayerSpec struct {
	mediaType string
	data      []byte
}

func imgDelivRecordImage(t testing.TB, layers []imgDelivLayerSpec, changes map[string]any) imgDelivImage {
	t.Helper()
	layerDescs := make([]any, 0, len(layers))
	for _, l := range layers {
		layerDescs = append(layerDescs, imgDelivDescriptor(l.mediaType, l.data))
	}
	doc := map[string]any{
		"schemaVersion": 2,
		"mediaType":     imgDelivManifest,
		"artifactType":  imgDelivDelivery,
		"config":        imgDelivEmpty(),
		"layers":        layerDescs,
	}
	for k, v := range changes {
		doc[k] = v
	}
	manifestBytes := imgDelivCompactJSONBytes(t, doc)
	blobs := map[string][]byte{
		imgDelivDigest(manifestBytes): manifestBytes,
		imgDelivDigest([]byte("{}")):  []byte("{}"),
	}
	for _, l := range layers {
		blobs[imgDelivDigest(l.data)] = append([]byte(nil), l.data...)
	}
	return imgDelivImage{manifest: manifestBytes, blobs: blobs}
}

func imgDelivOCIIndex(t testing.TB, transform func([]byte) []byte, images ...imgDelivImage) imgDelivImage {
	t.Helper()
	manifests := make([]any, 0, len(images))
	blobs := map[string][]byte{}
	for _, img := range images {
		manifests = append(manifests, imgDelivDescriptor(imgDelivManifest, img.manifest))
		for k, v := range img.blobs {
			blobs[k] = append([]byte(nil), v...)
		}
	}
	root := imgDelivCompactJSONBytes(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     imgDelivIndex,
		"manifests":     manifests,
	})
	if transform != nil {
		root = transform(root)
	}
	blobs[imgDelivDigest(root)] = root
	return imgDelivImage{manifest: root, blobs: blobs}
}

func imgDelivDualIndex(t testing.TB, caseName string) imgDelivImage {
	t.Helper()
	if caseName == "" {
		caseName = "complete"
	}
	armLayer := []byte("shared")
	if caseName == "config platform" || caseName == "missing layer" || caseName == "unavailable layer" {
		armLayer = []byte("arm64")
	}
	armArch := "arm64"
	var armConfigExtra map[string]any
	if caseName == "config platform" {
		armArch = "amd64"
	} else {
		armConfigExtra = map[string]any{"variant": "v8"}
	}
	var armLayerExtra map[string]any
	if caseName == "shared layer size" {
		armLayerExtra = map[string]any{"size": 999}
	}
	arm := imgDelivOCIImage(t, imgDelivOCIImageOpts{
		os:          "linux",
		arch:        armArch,
		layer:       armLayer,
		configExtra: armConfigExtra,
		layerExtra:  armLayerExtra,
	})
	amd := imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("shared")})

	configure := func(body []byte) []byte {
		idx := imgDelivParseJSONMap(t, body)
		manifests := idx["manifests"].([]any)
		first := manifests[0].(map[string]any)
		second := manifests[1].(map[string]any)
		first["platform"] = map[string]any{"os": "linux", "architecture": "arm64", "variant": "v8"}
		second["platform"] = map[string]any{"os": "linux", "architecture": "amd64"}
		switch caseName {
		case "child size":
			first["size"] = int(first["size"].(float64)) + 1
		case "nested index":
			first["mediaType"] = imgDelivIndex
		case "external descriptor":
			first["urls"] = []string{"https://example.test/manifest"}
		case "duplicate platform":
			second["platform"] = first["platform"]
		case "unsupported variant":
			first["platform"].(map[string]any)["variant"] = "v9"
		case "partial index":
			idx["manifests"] = manifests[:1]
		}
		annotations := map[string]any{"fixture": "arm64 comes first"}
		if caseName == "root source" {
			annotations["org.opencontainers.image.source"] = "https://github.com/keroack/core"
		}
		idx["annotations"] = annotations
		return imgDelivIndentJSONBytes(t, idx, "  ")
	}

	res := imgDelivOCIIndex(t, configure, arm, amd)
	switch caseName {
	case "missing child":
		delete(res.blobs, imgDelivDigest(arm.manifest))
	case "missing layer":
		delete(res.blobs, imgDelivDigest(armLayer))
	}
	return res
}

type imgDelivStraySpec struct {
	name  string
	gname string
}

type imgDelivOCIArchiveOpts struct {
	link              bool
	dropBlob          bool
	twoManifests      bool
	index             []byte
	sparse            int64
	members           map[string][]byte
	indexExtra        map[string]any
	indexTransform    func([]byte) []byte
	unreadable        bool
	compressed        bool
	craftedCompressed bool
	stray             *imgDelivStraySpec
	corruptLayer      bool
	rootedImage       *imgDelivImage
	duplicate         string
	image             imgDelivOCIImageOpts
}

func imgDelivFormatPAXRecord(key, value string) []byte {
	// Format: "<len> <key>=<value>\n" where len includes itself.
	body := " " + key + "=" + value + "\n"
	length := len(body) + 1
	for {
		s := strconv.Itoa(length)
		if len(s)+len(body) == length {
			return []byte(s + body)
		}
		length = len(s) + len(body)
	}
}

func imgDelivWriteRawUSTARBlock(buf *bytes.Buffer, name string, typeflag byte, size int64, mode int64, gname string) {
	var blk [512]byte
	copy(blk[0:100], name)
	copy(blk[100:108], fmt.Sprintf("%07o\x00", mode))
	copy(blk[108:116], "0000000\x00")
	copy(blk[116:124], "0000000\x00")
	copy(blk[124:136], fmt.Sprintf("%011o\x00", size))
	copy(blk[136:148], "00000000000\x00")
	for i := 148; i < 156; i++ {
		blk[i] = ' '
	}
	blk[156] = typeflag
	copy(blk[257:263], "ustar\x00")
	copy(blk[263:265], "00")
	copy(blk[297:329], gname)
	var sum uint32
	for _, b := range blk {
		sum += uint32(b)
	}
	copy(blk[148:156], fmt.Sprintf("%06o\x00 ", sum))
	buf.Write(blk[:])
}

type imgDelivPAXPair struct {
	key   string
	value string
}

func imgDelivWriteRawPAXEntry(buf *bytes.Buffer, name, gname string, pax []imgDelivPAXPair, payload []byte) {
	var paxBuf bytes.Buffer
	for _, kv := range pax {
		paxBuf.Write(imgDelivFormatPAXRecord(kv.key, kv.value))
	}
	paxBytes := paxBuf.Bytes()
	imgDelivWriteRawUSTARBlock(buf, "PaxHeader/"+name, tar.TypeXHeader, int64(len(paxBytes)), 0o644, "")
	buf.Write(paxBytes)
	if rem := len(paxBytes) % 512; rem != 0 {
		buf.Write(make([]byte, 512-rem))
	}
	imgDelivWriteRawUSTARBlock(buf, name, tar.TypeReg, int64(len(payload)), 0o644, gname)
	buf.Write(payload)
	if rem := len(payload) % 512; rem != 0 {
		buf.Write(make([]byte, 512-rem))
	}
}

func imgDelivOCIArchive(t testing.TB, path string, opts imgDelivOCIArchiveOpts) string {
	t.Helper()
	var img imgDelivImage
	rootMediaType := imgDelivManifest
	if opts.rootedImage != nil {
		img = *opts.rootedImage
		rootMediaType = imgDelivIndex
	} else {
		img = imgDelivOCIImage(t, opts.image)
	}
	root := imgDelivDescriptor(rootMediaType, img.manifest)
	for k, v := range opts.indexExtra {
		root[k] = v
	}
	manifests := []any{root}
	if opts.twoManifests {
		manifests = append(manifests, root)
	}
	var indexBytes []byte
	if opts.index != nil {
		indexBytes = append([]byte(nil), opts.index...)
	} else {
		indexBytes = imgDelivCompactJSONBytes(t, map[string]any{
			"schemaVersion": 2,
			"manifests":     manifests,
		})
	}
	if opts.indexTransform != nil {
		indexBytes = opts.indexTransform(indexBytes)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, dir := range []string{"blobs/", "blobs/sha256/"} {
		if err := tw.WriteHeader(&tar.Header{
			Name:     dir,
			Typeflag: tar.TypeDir,
			Mode:     0o755,
			Format:   tar.FormatPAX,
		}); err != nil {
			t.Fatalf("write dir header %s: %v", dir, err)
		}
	}

	files := map[string][]byte{}
	for d, data := range img.blobs {
		files["blobs/sha256/"+strings.TrimPrefix(d, "sha256:")] = data
	}
	if opts.dropBlob {
		delete(files, "blobs/sha256/"+strings.TrimPrefix(imgDelivDigest(opts.image.layer), "sha256:"))
	}
	if opts.corruptLayer {
		files["blobs/sha256/"+strings.TrimPrefix(imgDelivDigest(opts.image.layer), "sha256:")] = make([]byte, len(opts.image.layer))
	}
	files["index.json"] = indexBytes
	files["oci-layout"] = []byte(`{"imageLayoutVersion":"1.0.0"}`)
	for k, v := range opts.members {
		files[k] = v
	}

	type fileEntry struct {
		name string
		data []byte
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	entries := make([]fileEntry, 0, len(keys)+1)
	if opts.duplicate != "" {
		if _, ok := files[opts.duplicate]; !ok {
			t.Fatalf("duplicate entry %q not in files", opts.duplicate)
		}
		entries = append(entries, fileEntry{name: opts.duplicate, data: []byte("conflicting entry")})
	}
	for _, k := range keys {
		entries = append(entries, fileEntry{name: k, data: files[k]})
	}
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     e.name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(e.data)),
			Format:   tar.FormatPAX,
		}); err != nil {
			t.Fatalf("write file header %s: %v", e.name, err)
		}
		if _, err := tw.Write(e.data); err != nil {
			t.Fatalf("write file body %s: %v", e.name, err)
		}
	}
	if opts.link {
		if err := tw.WriteHeader(&tar.Header{
			Name:     "blobs/sha256/" + strings.Repeat("e", 64),
			Typeflag: tar.TypeSymlink,
			Linkname: "/etc/passwd",
			Mode:     0o777,
			Format:   tar.FormatPAX,
		}); err != nil {
			t.Fatalf("write symlink header: %v", err)
		}
	}
	if err := tw.Flush(); err != nil {
		t.Fatalf("flush tar: %v", err)
	}
	if opts.sparse > 0 {
		imgDelivWriteRawPAXEntry(&buf, "blobs/sha256/"+strings.Repeat("d", 64), "", []imgDelivPAXPair{
			{"GNU.sparse.size", strconv.FormatInt(opts.sparse, 10)},
			{"GNU.sparse.numblocks", "1"},
			{"GNU.sparse.map", "0,512"},
		}, make([]byte, 512))
	}
	if opts.stray != nil {
		imgDelivWriteRawPAXEntry(&buf, opts.stray.name, opts.stray.gname, []imgDelivPAXPair{
			{"mtime", "100000000000000000"},
		}, make([]byte, 4096))
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	raw := buf.Bytes()
	if opts.unreadable {
		copy(raw[148:156], "0000000\x00")
	}
	if opts.compressed {
		var gz bytes.Buffer
		w, err := gzip.NewWriterLevel(&gz, gzip.NoCompression)
		if err != nil {
			t.Fatalf("gzip writer: %v", err)
		}
		if _, err := w.Write(raw); err != nil {
			t.Fatalf("gzip write: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
		raw = gz.Bytes()
	}
	if opts.craftedCompressed {
		var gz bytes.Buffer
		w, err := gzip.NewWriterLevel(&gz, gzip.NoCompression)
		if err != nil {
			t.Fatalf("gzip writer: %v", err)
		}
		w.ModTime = time.Unix(0, 0)
		if _, err := w.Write(raw); err != nil {
			t.Fatalf("gzip write: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
		cb := gz.Bytes()
		extra := append(bytes.Repeat([]byte("x"), 245), append([]byte("ustar"), bytes.Repeat([]byte("x"), 262)...)...)
		var out bytes.Buffer
		out.Write(cb[:3])
		out.WriteByte(cb[3] | 4)
		out.Write(cb[4:10])
		var xlen [2]byte
		binary.LittleEndian.PutUint16(xlen[:], uint16(len(extra)))
		out.Write(xlen[:])
		out.Write(extra)
		out.Write(cb[10:])
		raw = out.Bytes()
	}
	infratest.WriteFile(t, path, raw, 0o644)
	return root["digest"].(string)
}

func imgDelivWriteLayout(t testing.TB, dir string, img imgDelivImage) string {
	t.Helper()
	blobsDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", blobsDir, err)
	}
	for d, data := range img.blobs {
		infratest.WriteFile(t, filepath.Join(blobsDir, strings.TrimPrefix(d, "sha256:")), data, 0o644)
	}
	infratest.WriteText(t, filepath.Join(dir, "oci-layout"), `{"imageLayoutVersion":"1.0.0"}`)
	index := map[string]any{
		"schemaVersion": 2,
		"manifests":     []any{imgDelivDescriptor(imgDelivManifest, img.manifest)},
	}
	infratest.WriteFile(t, filepath.Join(dir, "index.json"), imgDelivCompactJSONBytes(t, index), 0o644)
	return imgDelivDigest(img.manifest)
}

func imgDelivBlobOf(t testing.TB, layout string, desc map[string]any) []byte {
	t.Helper()
	d := desc["digest"].(string)
	data, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(d, "sha256:")))
	if err != nil {
		t.Fatalf("read blob %s in %s: %v", d, layout, err)
	}
	if imgDelivDigest(data) != d {
		t.Fatalf("blob digest mismatch: got %s want %s", imgDelivDigest(data), d)
	}
	return data
}

func imgDelivLayoutImage(t testing.TB, layout string) imgDelivImage {
	t.Helper()
	idx := infratest.ReadJSONMap(t, filepath.Join(layout, "index.json"))
	manifests := idx["manifests"].([]any)
	if len(manifests) != 1 {
		t.Fatalf("expected 1 manifest in %s/index.json, got %d", layout, len(manifests))
	}
	entry := manifests[0].(map[string]any)
	manifest := imgDelivBlobOf(t, layout, entry)
	entries, err := os.ReadDir(filepath.Join(layout, "blobs", "sha256"))
	if err != nil {
		t.Fatalf("readdir blobs in %s: %v", layout, err)
	}
	blobs := make(map[string][]byte, len(entries))
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", e.Name()))
		if err != nil {
			t.Fatalf("read blob %s: %v", e.Name(), err)
		}
		blobs["sha256:"+e.Name()] = data
	}
	return imgDelivImage{manifest: manifest, blobs: blobs}
}

// --- Native compiled fake tool binary (skopeo / curl / jq / tar) ---

const imgDelivFakeToolSrc = `package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func envNames() []string {
	raw := os.Environ()
	names := make([]string, 0, len(raw))
	for _, kv := range raw {
		k, _, _ := strings.Cut(kv, "=")
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func appendLine(path string, line []byte) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open log %s: %v\n", path, err)
		os.Exit(92)
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func mustMarshalNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "marshal json: %v\n", err)
		os.Exit(93)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "os.Executable: %v\n", err)
		os.Exit(94)
	}
	base := filepath.Base(exe)
	dir := filepath.Dir(exe)
	cfgPath := filepath.Join(dir, base+".json")
	switch base {
	case "skopeo":
		runSkopeo(dir, cfgPath, os.Args[1:])
	case "crane":
		runSkopeo(dir, filepath.Join(dir, "skopeo.json"), append([]string{"validate", "keys=" + os.Getenv("REGISTRY_AUTH_FILE")}, os.Args[2:]...))
	case "curl":
		runCurl(cfgPath, os.Args[1:])
	case "jq":
		runJQ(cfgPath, os.Args[1:])
	case "tar":
		runTar(cfgPath, os.Args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown fake tool role: %s\n", base)
		os.Exit(95)
	}
}

type skopeoConfig struct {
	Log                    string            ` + "`json:\"log\"`" + `
	Registries             string            ` + "`json:\"registries\"`" + `
	ManifestFailure        string            ` + "`json:\"manifest_failure\"`" + `
	Fail                   string            ` + "`json:\"fail,omitempty\"`" + `
	InspectFailure         string            ` + "`json:\"inspect_failure,omitempty\"`" + `
	InspectStatus          int               ` + "`json:\"inspect_status,omitempty\"`" + `
	InspectWarning         string            ` + "`json:\"inspect_warning,omitempty\"`" + `
	ListTwice              bool              ` + "`json:\"list_twice,omitempty\"`" + `
	ListAnswer             string            ` + "`json:\"list_answer,omitempty\"`" + `
	RetiredOnceListed      string            ` + "`json:\"retired_once_listed,omitempty\"`" + `
	CopyFailureDestination string            ` + "`json:\"copy_failure_destination,omitempty\"`" + `
	BeforeCopy             map[string]string ` + "`json:\"before_copy,omitempty\"`" + `
	AfterCopy              map[string]string ` + "`json:\"after_copy,omitempty\"`" + `
	Redigest               bool              ` + "`json:\"redigest,omitempty\"`" + `
	OmitOCIBlob            map[string]string ` + "`json:\"omit_oci_blob,omitempty\"`" + `
	OmitRegistryBlob       map[string]string ` + "`json:\"omit_registry_blob,omitempty\"`" + `
	Digestfile             string            ` + "`json:\"digestfile,omitempty\"`" + `
	Dropped                int               ` + "`json:\"dropped,omitempty\"`" + ` // connections each read loses before one holds
	CalledIndex            string            ` + "`json:\"called_index,omitempty\"`" + ` // the host that labels every image an index
}

func parseRef(text string) (host, repo, tag string, hasTag bool, dig string) {
	trimmed := strings.TrimPrefix(text, "docker://")
	var path string
	host, path, _ = strings.Cut(trimmed, "/")
	var hasDigest bool
	repo, dig, hasDigest = strings.Cut(path, "@")
	if !hasDigest {
		lastSlash := strings.LastIndex(path, "/")
		tail := path
		if lastSlash >= 0 {
			tail = path[lastSlash+1:]
		}
		if strings.Contains(tail, ":") {
			idx := strings.LastIndex(path, ":")
			repo = path[:idx]
			tag = path[idx+1:]
			hasTag = true
		}
	}
	return
}

func optVal(args []string, name string) (string, bool) {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == name {
			return args[i+1], true
		}
	}
	return "", false
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name {
			return true
		}
	}
	return false
}

func runSkopeo(dir, cfgPath string, args []string) {
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", cfgPath, err)
		os.Exit(91)
	}
	var cfg skopeoConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "parse %s: %v\n", cfgPath, err)
		os.Exit(91)
	}
	retries := 0
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--retry-times" {
			retries, _ = strconv.Atoi(args[i+1])
			args = append(append([]string{}, args[:i]...), args[i+2:]...)
			break
		}
	}
	argsNonNil := args
	if argsNonNil == nil {
		argsNonNil = []string{}
	}
	appendLine(cfg.Log, mustMarshalNoEscape(argsNonNil))
	appendLine(filepath.Join(dir, "skopeo.environment"), mustMarshalNoEscape(envNames()))

	fail := func(message string, status int) {
		fmt.Fprintln(os.Stderr, ` + "`time=\"2026-11-15T13:18:00Z\" level=info msg=\"skopeo fake\"`" + `)
		if len(args) > 0 && args[0] == "inspect" {
			host, repo, tag, hasTag, root := parseRef(args[len(args)-1])
			tagOrRoot := root
			if hasTag {
				tagOrRoot = tag
			}
			r := strings.NewReplacer(
				"{reference}", args[len(args)-1],
				"{tag}", tagOrRoot,
				"{image}", host+"/"+repo,
				"{answer}", message,
			)
			message = r.Replace(cfg.ManifestFailure)
		}
		fmt.Fprintln(os.Stderr, message)
		os.Exit(status)
	}

	tagsDir := func(host, repo string) string {
		return filepath.Join(cfg.Registries, host, "tags", strings.ReplaceAll(repo, "/", "%2F"))
	}
	holdsKey := func(host, authfile string, hasAuth bool) bool {
		if !hasAuth {
			return false
		}
		keyBytes, err := os.ReadFile(filepath.Join(cfg.Registries, host, "authfile-key"))
		if err != nil {
			return false
		}
		authBytes, err := os.ReadFile(authfile)
		if err != nil {
			return false
		}
		return strings.Contains(string(authBytes), strings.TrimSpace(string(keyBytes)))
	}
	mayRead := func(host, authfile string, hasAuth bool, token string, hasToken bool) bool {
		if hasToken {
			b, err := os.ReadFile(filepath.Join(cfg.Registries, host, "bearer"))
			if err != nil || strings.TrimSpace(string(b)) != token {
				return false
			}
		}
		if _, err := os.Stat(filepath.Join(cfg.Registries, host, "private")); err == nil {
			return holdsKey(host, authfile, hasAuth)
		}
		return true
	}
	readBlob := func(host, dig string) []byte {
		hexPart := strings.TrimPrefix(dig, "sha256:")
		p := filepath.Join(cfg.Registries, host, "blobs", hexPart)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			return nil
		}
		if _, err := os.Stat(filepath.Join(cfg.Registries, host, "lost", hexPart)); err == nil {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		return data
	}
	manifestOf := func(text, authfile string, hasAuth bool, token string, hasToken bool) (string, []byte) {
		host, repo, tag, hasTag, dig := parseRef(text)
		if !mayRead(host, authfile, hasAuth, token, hasToken) {
			fail("unauthorized: authentication required", 1)
		}
		if hasTag {
			d := tagsDir(host, repo)
			info, err := os.Stat(d)
			if err != nil || !info.IsDir() {
				if host == "harbor.example.test" {
					fail("unknown: repository "+repo+" not found", 1)
				}
				fail("name unknown", 1)
			}
			listed := filepath.Join(d, tag)
			info, err = os.Stat(listed)
			if err != nil || info.IsDir() {
				if host == "harbor.example.test" {
					fail("unknown: artifact "+repo+":"+tag+" not found", 1)
				}
				dig = ""
			} else {
				b, _ := os.ReadFile(listed)
				dig = strings.TrimSpace(string(b))
			}
		}
		var data []byte
		if dig != "" {
			data = readBlob(host, dig)
		}
		if data == nil {
			fail("manifest unknown", 2)
		}
		return host, data
	}
	var closure func(data []byte, read func(string) []byte) map[string][]byte
	closure = func(data []byte, read func(string) []byte) map[string][]byte {
		res := map[string][]byte{sha256Digest(data): data}
		var parsed any
		if err := json.Unmarshal(data, &parsed); err != nil {
			return res
		}
		manifest, ok := parsed.(map[string]any)
		if !ok {
			return res
		}
		var descs []map[string]any
		isIndex := false
		if children, ok := manifest["manifests"].([]any); ok && manifest["mediaType"] != "application/vnd.oci.image.manifest.v1+json" {
			isIndex = true
			for _, c := range children {
				if m, ok := c.(map[string]any); ok {
					descs = append(descs, m)
				}
			}
		} else {
			if c, ok := manifest["config"].(map[string]any); ok {
				descs = append(descs, c)
			}
			if layers, ok := manifest["layers"].([]any); ok {
				for _, l := range layers {
					if m, ok := l.(map[string]any); ok {
						descs = append(descs, m)
					}
				}
			}
		}
		for _, entry := range descs {
			d, _ := entry["digest"].(string)
			content := read(d)
			if content == nil || sha256Digest(content) != d {
				fail("Error copying blob "+d+": blob unknown to registry", 1)
			}
			if isIndex {
				for k, v := range closure(content, read) {
					res[k] = v
				}
			} else {
				res[d] = content
			}
		}
		return res
	}

	if len(args) == 0 {
		fail("unexpected skopeo operation: []", 91)
	}
	op := args[0]
	if op == "copy" && retries != 0 {
		fail("a copy tried again can replace a tag that another writer set meanwhile", 91)
	}
	if op != "validate" && op != "copy" && cfg.Dropped > retries {
		fail("pinging container registry: EOF", 1)
	}
	if cfg.Fail != "" {
		parts := strings.SplitN(cfg.Fail, ":", 3)
		if len(parts) == 3 && parts[0] == op {
			for _, a := range args {
				if strings.HasPrefix(a, "docker://") || op == "validate" && a == args[len(args)-1] {
					h, _, _, _, _ := parseRef(a)
					if h == parts[1] {
						fail(parts[2], 1)
					}
				}
			}
		}
	}

	switch op {
	case "list-tags":
		host, repo, _, _, _ := parseRef(args[len(args)-1])
		af, hasAF := optVal(args, "--authfile")
		tok, hasTok := optVal(args, "--registry-token")
		if !mayRead(host, af, hasAF, tok, hasTok) {
			fail("Error listing repository tags: fetching tags list: unauthorized", 1)
		}
		if cfg.ListAnswer != "" {
			fmt.Println(cfg.ListAnswer)
			return
		}
		d := tagsDir(host, repo)
		info, err := os.Stat(d)
		if err != nil || !info.IsDir() {
			tmpl, _ := os.ReadFile(filepath.Join(cfg.Registries, host, "absent"))
			msg := strings.ReplaceAll(strings.TrimSpace(string(tmpl)), "{repository}", repo)
			fail(msg, 1)
		}
		entries, _ := os.ReadDir(d)
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if cfg.ListTwice {
			names = append(names, names...)
		}
		sort.Strings(names)
		out := struct {
			Repository string   ` + "`json:\"Repository\"`" + `
			Tags       []string ` + "`json:\"Tags\"`" + `
		}{Repository: host + "/" + repo, Tags: names}
		fmt.Println(string(mustMarshalNoEscape(out)))
		// This image's deletion comes between the list and the reads: its record is marked, and it goes.
		if tag := cfg.RetiredOnceListed; tag != "" && host == "harbor.example.test" && os.Remove(filepath.Join(d, tag)) == nil {
			record, _ := os.ReadFile(filepath.Join(d, tag+".delivery"))
			_ = os.WriteFile(filepath.Join(d, tag+".retired"), record, 0o644)
		}

	case "inspect":
		if cfg.InspectWarning != "" {
			fmt.Fprintln(os.Stderr, cfg.InspectWarning)
		}
		if cfg.InspectFailure != "" && args[len(args)-1] == cfg.InspectFailure {
			st := cfg.InspectStatus
			if st == 0 {
				st = 1
			}
			fail("fixture inspect refused", st)
		}
		af, hasAF := optVal(args, "--authfile")
		tok, hasTok := optVal(args, "--registry-token")
		host, data := manifestOf(args[len(args)-1], af, hasAF, tok, hasTok)
		if hasFlag(args, "--config") {
			var parsed map[string]any
			_ = json.Unmarshal(data, &parsed)
			cfgObj, _ := parsed["config"].(map[string]any)
			cfgDig, _ := cfgObj["digest"].(string)
			data = readBlob(host, cfgDig)
			if data == nil {
				fail("Error reading blob "+cfgDig+": blob unknown to registry", 1)
			}
		}
		_, _ = os.Stdout.Write(data)

	case "validate":
		if !hasFlag(args, "--fast") {
			fail("a check of an image downloads its layers", 91)
		}
		keys := os.Getenv("REGISTRY_AUTH_FILE")
		host, data := manifestOf(args[len(args)-1], keys, keys != "", "", false)
		// As crane does: an index is checked whole, or its image of one platform alone; one without images passes.
		var index struct {
			MediaType string
			Manifests []struct {
				Digest   string
				Platform struct{ OS, Architecture string }
			}
		}
		_ = json.Unmarshal(data, &index)
		called := strings.HasSuffix(index.MediaType, ".index.v1+json") || cfg.CalledIndex == host
		platform, chosen := optVal(args, "--platform")
		if chosen && called {
			data = nil
			for _, image := range index.Manifests {
				if image.Platform.OS+"/"+image.Platform.Architecture == platform {
					data = readBlob(host, image.Digest)
				}
			}
			if data == nil {
				fail("reading image: no child with platform "+platform, 1)
			}
		} else if called && len(index.Manifests) == 0 {
			return
		}
		closure(data, func(d string) []byte { return readBlob(host, d) })

	case "copy":
		source := args[len(args)-2]
		destination := args[len(args)-1]
		if cfg.CopyFailureDestination != "" && destination == cfg.CopyFailureDestination {
			fail("fixture copy refused", 1)
		}
		if race, ok := cfg.BeforeCopy[destination]; ok && race != "" {
			delete(cfg.BeforeCopy, destination)
			_ = os.WriteFile(cfgPath, mustMarshalNoEscape(cfg), 0o644)
			h, r, tg, _, _ := parseRef(destination)
			listed := filepath.Join(tagsDir(h, r), tg)
			_ = os.MkdirAll(filepath.Dir(listed), 0o755)
			_ = os.WriteFile(listed, []byte(race), 0o644)
		}
		var srcHost string
		var data []byte
		var blobs map[string][]byte
		if strings.HasPrefix(source, "docker://") {
			saf, hasSAF := optVal(args, "--src-authfile")
			stok, hasSTok := optVal(args, "--src-registry-token")
			srcHost, data = manifestOf(source, saf, hasSAF, stok, hasSTok)
			blobs = closure(data, func(d string) []byte { return readBlob(srcHost, d) })
		} else {
			layout := strings.TrimPrefix(source, "oci:")
			idxBytes, _ := os.ReadFile(filepath.Join(layout, "index.json"))
			var idx struct {
				Manifests []struct {
					Digest string ` + "`json:\"digest\"`" + `
				} ` + "`json:\"manifests\"`" + `
			}
			_ = json.Unmarshal(idxBytes, &idx)
			rootDig := idx.Manifests[0].Digest
			data, _ = os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(rootDig, "sha256:")))
			blobs = closure(data, func(d string) []byte {
				b, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(d, "sha256:")))
				if err != nil {
					return nil
				}
				return b
			})
		}
		if strings.HasPrefix(destination, "oci:") {
			layout := strings.TrimPrefix(destination, "oci:")
			_ = os.MkdirAll(filepath.Join(layout, "blobs", "sha256"), 0o755)
			if cfg.Redigest {
				var parsed any
				_ = json.Unmarshal(data, &parsed)
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				enc.SetEscapeHTML(false)
				enc.SetIndent("", " ")
				_ = enc.Encode(parsed)
				data = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
				blobs[sha256Digest(data)] = data
			}
			omit := cfg.OmitOCIBlob[srcHost]
			for d, content := range blobs {
				if d != omit {
					_ = os.WriteFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(d, "sha256:")), content, 0o644)
				}
			}
			_ = os.WriteFile(filepath.Join(layout, "oci-layout"), []byte(` + "`{\"imageLayoutVersion\":\"1.0.0\"}`" + `), 0o644)
			var parsed map[string]any
			_ = json.Unmarshal(data, &parsed)
			mt, _ := parsed["mediaType"].(string)
			indexDoc := map[string]any{
				"schemaVersion": 2,
				"manifests": []map[string]any{{
					"mediaType": mt,
					"digest":    sha256Digest(data),
					"size":      len(data),
				}},
			}
			indexBytes := mustMarshalNoEscape(indexDoc)
			if prefix, err := os.ReadFile(filepath.Join(cfg.Registries, "copy-index-prefix")); err == nil {
				indexBytes = append(prefix, indexBytes[1:]...)
			}
			_ = os.WriteFile(filepath.Join(layout, "index.json"), indexBytes, 0o644)
		} else {
			host, repo, tag, hasTag, _ := parseRef(destination)
			daf, hasDAF := optVal(args, "--dest-authfile")
			if !hasDAF {
				daf, hasDAF = optVal(args, "--authfile")
			}
			if !holdsKey(host, daf, hasDAF) {
				fail("Error writing manifest: unauthorized: authentication required", 1)
			}
			_ = os.MkdirAll(filepath.Join(cfg.Registries, host, "blobs"), 0o755)
			omit := cfg.OmitRegistryBlob[host]
			for d, content := range blobs {
				if d != omit {
					hexPart := strings.TrimPrefix(d, "sha256:")
					_ = os.WriteFile(filepath.Join(cfg.Registries, host, "blobs", hexPart), content, 0o644)
					_ = os.Remove(filepath.Join(cfg.Registries, host, "lost", hexPart))
				}
			}
			if hasTag {
				listed := filepath.Join(tagsDir(host, repo), tag)
				_, existsErr := os.Stat(listed)
				_, immErr := os.Stat(filepath.Join(cfg.Registries, host, "immutable"))
				if existsErr == nil && immErr == nil {
					name := repo
					if idx := strings.LastIndex(repo, "/"); idx >= 0 {
						name = repo[idx+1:]
					}
					fail("Error writing manifest: Failed to process request due to '"+name+":"+tag+"' configured as immutable.", 1)
				}
				_ = os.MkdirAll(filepath.Dir(listed), 0o755)
				_ = os.WriteFile(listed, []byte(sha256Digest(data)), 0o644)
				if moved := cfg.AfterCopy[destination]; moved != "" {
					_ = os.WriteFile(listed, []byte(moved), 0o644)
				}
			}
			if df, hasDF := optVal(args, "--digestfile"); hasDF {
				val := cfg.Digestfile
				if val == "" {
					val = sha256Digest(data)
				}
				_ = os.WriteFile(df, []byte(val), 0o644)
			}
		}

	default:
		fail(fmt.Sprintf("unexpected skopeo operation: %v", args), 91)
	}
}

type curlConfig struct {
	Mode       string ` + "`json:\"mode,omitempty\"`" + `
	Log        string ` + "`json:\"log\"`" + `
	Real       string ` + "`json:\"real\"`" + `
	RoutesFile string ` + "`json:\"routes_file,omitempty\"`" + `
}

type offlineRoute struct {
	Status  int               ` + "`json:\"status\"`" + `
	Headers map[string]string ` + "`json:\"headers\"`" + `
	BodyB64 string            ` + "`json:\"body_b64\"`" + `
}

func runCurl(cfgPath string, args []string) {
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", cfgPath, err)
		os.Exit(91)
	}
	var cfg curlConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "parse %s: %v\n", cfgPath, err)
		os.Exit(91)
	}
	if hasFlag(args, "@-") {
		u, _ := url.Parse(args[len(args)-1])
		if cfg.Log != "" { appendLine(cfg.Log, mustMarshalNoEscape(map[string]any{"arguments":args})) }
		root := filepath.Join(filepath.Dir(cfgPath), "..", "registries", u.Host)
		if u.Hostname() == "127.0.0.1" {
			if ca := filepath.Join(root, "ca.crt"); u.Scheme == "https" { args = append(args, "--cacert", ca) }
			_ = syscall.Exec(cfg.Real, append([]string{cfg.Real}, args...), os.Environ())
			os.Exit(91)
		}
		out, batch := optVal(args, "--output-dir")
		if !batch {
			fmt.Println("{\"token\":\"fixture-token\"}\n200")
			return
		}
		for _, arg := range args {
			if !strings.Contains(arg, "/manifests/") { continue }
			path, tag, _ := strings.Cut(arg, "/manifests/")
			repo := strings.Split(path, "/v2/")[1]
			d, _ := os.ReadFile(filepath.Join(root, "tags", strings.ReplaceAll(repo, "/", "%2F"), tag))
			hex := strings.TrimPrefix(string(d), "sha256:")
			data, err := os.ReadFile(filepath.Join(root, "blobs", hex))
			if _, lost := os.Stat(filepath.Join(root, "lost", hex)); err != nil || lost == nil {
				fmt.Println(arg, "404 22 [] ")
			} else {
				if os.WriteFile(filepath.Join(out, tag), data, 0600) != nil { os.Exit(91) }
				fmt.Println(arg, "200 0 []", sha256Digest(data))
			}
		}
		return
	}
	if cfg.Mode == "offline" {
		stdinBytes, _ := io.ReadAll(os.Stdin)
		if !strings.Contains(string(stdinBytes), "fixture-read-token") {
			fmt.Fprintln(os.Stderr, "missing fixture-read-token on stdin")
			os.Exit(96)
		}
		rawRoutes, err := os.ReadFile(cfg.RoutesFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read routes %s: %v\n", cfg.RoutesFile, err)
			os.Exit(96)
		}
		var routes map[string]offlineRoute
		if err := json.Unmarshal(rawRoutes, &routes); err != nil {
			fmt.Fprintf(os.Stderr, "parse routes: %v\n", err)
			os.Exit(96)
		}
		u, err := url.Parse(args[len(args)-1])
		if err != nil || u.Hostname() != "api.github.com" {
			fmt.Fprintf(os.Stderr, "unexpected offline URL: %s\n", args[len(args)-1])
			os.Exit(96)
		}
		route, ok := routes[u.Path+"?"+u.RawQuery]
		if !ok {
			route, ok = routes[u.Path]
		}
		if !ok {
			route = offlineRoute{Status: 404, Headers: map[string]string{}, BodyB64: ""}
		}
		body, _ := base64.StdEncoding.DecodeString(route.BodyB64)
		outPath, _ := optVal(args, "-o")
		if err := os.WriteFile(outPath, body, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", outPath, err)
			os.Exit(96)
		}
		fmt.Printf("%d\n\n\n%s\n", route.Status, route.Headers["Link"])
		return
	}

	cmd := exec.Command(cfg.Real, args...)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err = cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	argsNonNil := args
	if argsNonNil == nil {
		argsNonNil = []string{}
	}
	entry := map[string]any{
		"arguments":   argsNonNil,
		"environment": envNames(),
		"code":        code,
		"writeout":    stdout.String(),
	}
	appendLine(cfg.Log, mustMarshalNoEscape(entry))
	_, _ = os.Stdout.Write(stdout.Bytes())
	os.Exit(code)
}

type jqConfig struct {
	Real   string ` + "`json:\"real\"`" + `
	Marker string ` + "`json:\"marker\"`" + `
}

func runJQ(cfgPath string, args []string) {
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		os.Exit(91)
	}
	var cfg jqConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		os.Exit(91)
	}
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--slurpfile" && args[i+1] == "delivery" {
			_ = os.WriteFile(cfg.Marker, nil, 0o644)
			break
		}
	}
	_ = syscall.Exec(cfg.Real, append([]string{cfg.Real}, args...), os.Environ())
	os.Exit(127)
}

type tarConfig struct {
	Real    string ` + "`json:\"real\"`" + `
	Log     string ` + "`json:\"log\"`" + `
	Archive string ` + "`json:\"archive\"`" + `
}

func runTar(cfgPath string, args []string) {
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		os.Exit(91)
	}
	var cfg tarConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		os.Exit(91)
	}
	archiveInput := false
	if expInfo, err := os.Stat(cfg.Archive); err == nil {
		if expSys, ok := expInfo.Sys().(*syscall.Stat_t); ok {
			var actSys syscall.Stat_t
			if err := syscall.Fstat(0, &actSys); err == nil {
				archiveInput = actSys.Dev == expSys.Dev && actSys.Ino == expSys.Ino
			}
		}
	}
	var posPtr *int64
	if pos, err := syscall.Seek(0, 0, io.SeekCurrent); err == nil {
		posPtr = &pos
	}
	argsNonNil := args
	if argsNonNil == nil {
		argsNonNil = []string{}
	}
	entry := map[string]any{
		"arguments":     argsNonNil,
		"position":      posPtr,
		"archive_input": archiveInput,
	}
	appendLine(cfg.Log, mustMarshalNoEscape(entry))
	_ = syscall.Exec(cfg.Real, append([]string{cfg.Real}, args...), os.Environ())
	os.Exit(127)
}
`

type imgDelivBuiltTool struct {
	bin string
	err error
}

var imgDelivCompileFakeTool = sync.OnceValue(func() imgDelivBuiltTool {
	dir, err := os.MkdirTemp("", "keroack-imgdeliv-tool-*")
	if err != nil {
		return imgDelivBuiltTool{err: fmt.Errorf("mktemp for imgdeliv tool: %w", err)}
	}
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		return imgDelivBuiltTool{err: fmt.Errorf("mkdir src: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module imgdelivtool\n\ngo 1.24\n"), 0o644); err != nil {
		return imgDelivBuiltTool{err: fmt.Errorf("write go.mod: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(imgDelivFakeToolSrc), 0o644); err != nil {
		return imgDelivBuiltTool{err: fmt.Errorf("write main.go: %w", err)}
	}
	exeName := "imgdelivtool"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	binPath := filepath.Join(dir, exeName)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-o", binPath, ".")
	cmd.Dir = srcDir
	env := infratest.SliceToEnv(os.Environ())
	for _, k := range []string{"GOOS", "GOARCH", "GOFLAGS", "GOEXPERIMENT", "GOAMD64", "GOARM64", "GOROOT"} {
		delete(env, k)
	}
	env["CGO_ENABLED"] = "0"
	env["GOENV"] = "off"
	env["GOWORK"] = "off"
	env["GOTOOLCHAIN"] = "local"
	cmd.Env = infratest.EnvToSlice(env)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return imgDelivBuiltTool{err: fmt.Errorf("go build imgdelivtool failed: %w\n%s", err, string(out))}
	}
	return imgDelivBuiltTool{bin: binPath}
})

func imgDelivInstallFakeTool(t testing.TB, dest string) {
	t.Helper()
	built := imgDelivCompileFakeTool()
	if built.err != nil {
		t.Fatal(built.err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dest), err)
	}
	_ = os.Remove(dest)
	if err := os.Link(built.bin, dest); err == nil {
		return
	}
	data, err := os.ReadFile(built.bin)
	if err != nil {
		t.Fatalf("read fake tool binary: %v", err)
	}
	infratest.WriteFile(t, dest, data, 0o755)
}

// --- Publisher harness ---

type imgDelivTableOpts struct {
	form            string
	staleAfter      int
	names           []string
	maxArchiveBytes int
	scheme          string
	reader          string
}

type imgDelivPublisher struct {
	t             testing.TB
	root          string
	work          string
	registries    string
	log           string
	curlLog       string
	skopeoFixture string
	authfiles     map[string]string
	token         string
	table         string
	environment   map[string]string
}

func imgDelivNewPublisher(t testing.TB) *imgDelivPublisher {
	t.Helper()
	infratest.RequireBash(t)
	infratest.RequireExecutable(t, "jq", "jq is required for deliver.sh tests")
	realCurl := infratest.RequireExecutable(t, "curl", "curl is required for deliver.sh tests")

	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatalf("eval symlinks %s: %v", rawRoot, err)
	}
	p := &imgDelivPublisher{
		t:             t,
		root:          root,
		work:          filepath.Join(root, "work"),
		registries:    filepath.Join(root, "registries"),
		log:           filepath.Join(root, "skopeo.jsonl"),
		curlLog:       filepath.Join(root, "curl.jsonl"),
		skopeoFixture: filepath.Join(root, "bin", "skopeo.json"),
		authfiles:     map[string]string{},
		token:         filepath.Join(root, "token"),
		table:         filepath.Join(root, "table"),
	}
	if err := os.MkdirAll(p.work, 0o755); err != nil {
		t.Fatalf("mkdir work: %v", err)
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	imgDelivInstallFakeTool(t, filepath.Join(binDir, "skopeo"))
	imgDelivInstallFakeTool(t, filepath.Join(binDir, "crane"))
	imgDelivInstallFakeTool(t, filepath.Join(binDir, "curl"))
	infratest.WriteFile(t, p.skopeoFixture, imgDelivCompactJSONBytes(t, map[string]any{
		"log":              p.log,
		"registries":       p.registries,
		"manifest_failure": imgDelivManifestFailure,
	}), 0o644)
	infratest.WriteFile(t, filepath.Join(binDir, "curl.json"), imgDelivCompactJSONBytes(t, map[string]any{
		"log":  p.curlLog,
		"real": realCurl,
	}), 0o644)

	for _, pair := range []struct{ host, marker string }{
		{imgDelivHarbor, "immutable"},
		{"ghcr.io", "private"},
	} {
		hostDir := filepath.Join(p.registries, pair.host)
		if err := os.MkdirAll(hostDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", hostDir, err)
		}
		sum := sha256.Sum256([]byte(pair.host))
		key := hex.EncodeToString(sum[:])
		infratest.WriteText(t, filepath.Join(hostDir, "authfile-key"), key)
		infratest.WriteText(t, filepath.Join(hostDir, pair.marker), "")
		infratest.WriteText(t, filepath.Join(hostDir, "absent"), imgDelivAbsent[pair.host])
		af := filepath.Join(root, pair.host+".authfile")
		p.authfiles[pair.host] = af
		infratest.WriteFile(t, af, imgDelivCompactJSONBytes(t, map[string]any{
			"auths": map[string]any{pair.host: map[string]any{"auth": key}},
		}), 0o644)
	}
	infratest.WriteText(t, filepath.Join(p.registries, "ghcr.io", "immutable"), "")
	infratest.WriteText(t, p.token, "fixture-read-token\n")
	p.writeTable(imgDelivTableOpts{})
	p.environment = map[string]string{
		"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	return p
}

func (p *imgDelivPublisher) skopeoControl(changes map[string]any) {
	p.t.Helper()
	cur := infratest.ReadJSONMap(p.t, p.skopeoFixture)
	for k, v := range changes {
		if v == nil {
			delete(cur, k)
		} else {
			cur[k] = v
		}
	}
	infratest.WriteFile(p.t, p.skopeoFixture, imgDelivCompactJSONBytes(p.t, cur), 0o644)
}

func (p *imgDelivPublisher) tableLines(opts imgDelivTableOpts) []string {
	p.t.Helper()
	form := opts.form
	if form == "" {
		form = "none"
	}
	staleAfter := opts.staleAfter
	if staleAfter == 0 {
		staleAfter = 1800
	}
	names := opts.names
	if len(names) == 0 {
		names = []string{imgDelivName}
	}
	maxArchive := opts.maxArchiveBytes
	if maxArchive == 0 {
		maxArchive = 1048576
	}
	scheme := opts.scheme
	if scheme == "" {
		scheme = "https"
	}
	reader := opts.reader
	if reader == "" {
		reader = "private"
	}
	tc := imgDelivToolchain(p.t)
	return []string{
		fmt.Sprintf("harbor %s://%s %s", scheme, imgDelivHarbor, imgDelivProject),
		fmt.Sprintf("mirror %s %s", imgDelivMirror, reader),
		fmt.Sprintf("max-archive-bytes %d", maxArchive),
		fmt.Sprintf("stale-after %d", staleAfter),
		fmt.Sprintf("cluster %s", imgDelivCluster),
		fmt.Sprintf("images %s %s", imgDelivFetchImage, tc["skopeo"]),
		fmt.Sprintf("%s %s", imgDelivRows[form], strings.Join(names, ",")),
	}
}

func (p *imgDelivPublisher) writeTable(opts imgDelivTableOpts) {
	p.t.Helper()
	lines := p.tableLines(opts)
	infratest.WriteText(p.t, p.table, strings.Join(lines, "\n")+"\n")
}

func (p *imgDelivPublisher) run(env map[string]string, args ...string) infratest.CmdResult {
	p.t.Helper()
	merged := make(map[string]string, len(p.environment)+len(env))
	for k, v := range p.environment {
		merged[k] = v
	}
	for k, v := range env {
		merged[k] = v
	}
	// Run deliver.sh directly by path so its #!/bin/bash -p shebang applies.
	return infratest.TryCmd(p.t, infratest.CmdOptions{
		Dir:     p.root,
		Env:     merged,
		Timeout: 5 * time.Minute,
	}, imgDelivDeliverPath(p.t), args...)
}

func (p *imgDelivPublisher) survey(env map[string]string, extra ...string) infratest.CmdResult {
	p.t.Helper()
	args := []string{"survey", "--table", p.table, "--work", p.work, "--mirror-authfile", p.authfiles["ghcr.io"]}
	args = append(args, extra...)
	return p.run(env, args...)
}

func (p *imgDelivPublisher) fetch(api string, env map[string]string, extra ...string) infratest.CmdResult {
	p.t.Helper()
	args := []string{"fetch", "--table", p.table, "--work", p.work, "--github-token-file", p.token, "--github-api", api}
	args = append(args, extra...)
	return p.run(env, args...)
}

func (p *imgDelivPublisher) importCmd(env map[string]string, extra ...string) infratest.CmdResult {
	p.t.Helper()
	args := []string{"import", "--table", p.table, "--work", p.work, "--harbor-authfile", p.authfiles[imgDelivHarbor]}
	args = append(args, extra...)
	return p.run(env, args...)
}

func (p *imgDelivPublisher) mirror(env map[string]string) infratest.CmdResult {
	p.t.Helper()
	return p.run(env, "mirror", "--table", p.table, "--work", p.work, "--mirror-authfile", p.authfiles["ghcr.io"])
}

func (p *imgDelivPublisher) freshPass() {
	p.t.Helper()
	matches, _ := filepath.Glob(filepath.Join(p.root, "work*"))
	p.work = filepath.Join(p.root, fmt.Sprintf("work-%d", len(matches)))
	if err := os.MkdirAll(p.work, 0o755); err != nil {
		p.t.Fatalf("mkdir %s: %v", p.work, err)
	}
}

func (p *imgDelivPublisher) tag(host, tagName string, nameOpt ...string) (string, bool) {
	p.t.Helper()
	name := imgDelivName
	if len(nameOpt) > 0 && nameOpt[0] != "" {
		name = nameOpt[0]
	}
	repo := imgDelivProject + "/" + name
	if host != imgDelivHarbor {
		repo = "keroack/" + imgDelivProject + "/" + name
	}
	path := filepath.Join(p.registries, host, "tags", strings.ReplaceAll(repo, "/", "%2F"), tagName)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func (p *imgDelivPublisher) calls() [][]string {
	p.t.Helper()
	data, err := os.ReadFile(p.log)
	if err != nil {
		return nil
	}
	var out [][]string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var row []string
		if err := json.Unmarshal(line, &row); err != nil {
			p.t.Fatalf("parse skopeo call line %q: %v", string(line), err)
		}
		out = append(out, row)
	}
	return out
}

func (p *imgDelivPublisher) curlCalls() []map[string]any {
	p.t.Helper()
	data, err := os.ReadFile(p.curlLog)
	if err != nil {
		return nil
	}
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		out = append(out, imgDelivParseJSONMap(p.t, line))
	}
	return out
}

func (p *imgDelivPublisher) document(step string) map[string]any {
	p.t.Helper()
	return infratest.ReadJSONMap(p.t, filepath.Join(p.work, step+".json"))
}

func (p *imgDelivPublisher) seed(host, tagName string, img imgDelivImage, lost bool, nameOpt ...string) string {
	p.t.Helper()
	name := imgDelivName
	if len(nameOpt) > 0 && nameOpt[0] != "" {
		name = nameOpt[0]
	}
	blobsDir := filepath.Join(p.registries, host, "blobs")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		p.t.Fatalf("mkdir blobs: %v", err)
	}
	for d, data := range img.blobs {
		infratest.WriteFile(p.t, filepath.Join(blobsDir, strings.TrimPrefix(d, "sha256:")), data, 0o644)
	}
	repo := imgDelivProject + "/" + name
	if host != imgDelivHarbor {
		repo = "keroack/" + imgDelivProject + "/" + name
	}
	listed := filepath.Join(p.registries, host, "tags", strings.ReplaceAll(repo, "/", "%2F"))
	if err := os.MkdirAll(listed, 0o755); err != nil {
		p.t.Fatalf("mkdir tags: %v", err)
	}
	root := imgDelivDigest(img.manifest)
	infratest.WriteText(p.t, filepath.Join(listed, tagName), root)
	if lost {
		lostDir := filepath.Join(p.registries, host, "lost")
		if err := os.MkdirAll(lostDir, 0o755); err != nil {
			p.t.Fatalf("mkdir lost: %v", err)
		}
		infratest.WriteText(p.t, filepath.Join(lostDir, strings.TrimPrefix(root, "sha256:")), "")
	}
	return root
}

func (p *imgDelivPublisher) writes(start int) [][]string {
	p.t.Helper()
	all := p.calls()
	if start >= len(all) {
		return nil
	}
	var out [][]string
	for _, c := range all[start:] {
		if len(c) > 0 && c[0] == "copy" && strings.HasPrefix(c[len(c)-1], "docker://") {
			out = append(out, c)
		}
	}
	return out
}

func (p *imgDelivPublisher) fetched(gh *imgDelivGitHub, extra ...string) map[string]any {
	p.t.Helper()
	res := p.fetch(gh.url, nil, extra...)
	if res.ExitCode != 0 {
		p.t.Fatalf("fetch failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	fetchPath := filepath.Join(p.work, "fetch.json")
	if info, err := os.Stat(fetchPath); err != nil || info.IsDir() {
		p.t.Fatalf("fetch.json missing: %s", res.Stderr)
	}
	return p.document("fetch")
}

func (p *imgDelivPublisher) imported(extra ...string) map[string]any {
	p.t.Helper()
	res := p.importCmd(nil, extra...)
	if res.ExitCode != 0 {
		p.t.Fatalf("import failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	return p.document("import")
}

func (p *imgDelivPublisher) mirrored() (infratest.CmdResult, map[string]any) {
	p.t.Helper()
	res := p.mirror(nil)
	mirrorPath := filepath.Join(p.work, "mirror.json")
	if info, err := os.Stat(mirrorPath); err != nil || info.IsDir() {
		p.t.Fatalf("mirror.json missing: %s", res.Stderr)
	}
	return res, p.document("mirror")
}

func (p *imgDelivPublisher) fullPass(gh *imgDelivGitHub) (infratest.CmdResult, map[string]any) {
	p.t.Helper()
	res := p.survey(nil)
	if res.ExitCode != 0 {
		p.t.Fatalf("survey failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	p.fetched(gh)
	p.imported()
	return p.mirrored()
}

// --- Word & document inspection helpers ---

type imgDelivWordPair struct {
	kind string
	text string
}

func imgDelivWords(doc map[string]any, kind string) []string {
	raw, _ := doc["words"].([]any)
	out := []string{}
	for _, item := range raw {
		m := item.(map[string]any)
		if kind == "" || m["kind"].(string) == kind {
			out = append(out, m["text"].(string))
		}
	}
	return out
}

func imgDelivSaid(doc map[string]any) []imgDelivWordPair {
	raw, _ := doc["words"].([]any)
	out := make([]imgDelivWordPair, 0, len(raw))
	for _, item := range raw {
		m := item.(map[string]any)
		out = append(out, imgDelivWordPair{kind: m["kind"].(string), text: m["text"].(string)})
	}
	return out
}

func imgDelivDeliveryOf(t testing.TB, bound map[string]any) map[string]any {
	t.Helper()
	rec := bound["record"].(map[string]any)
	layout := rec["layout"].(string)
	idx := infratest.ReadJSONMap(t, filepath.Join(layout, "index.json"))
	entry := idx["manifests"].([]any)[0].(map[string]any)
	manifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, layout, entry))
	layer0 := manifest["layers"].([]any)[0].(map[string]any)
	return imgDelivParseJSONMap(t, imgDelivBlobOf(t, layout, layer0))
}

// --- Fake GitHub dual HTTP/1.1 servers (API on 127.0.0.1, storage on localhost) ---

type imgDelivHTTPResponse struct {
	status  int
	headers map[string]string
	body    []byte
}

type imgDelivGitHubRequest struct {
	path    string
	query   string
	headers map[string]string
}

type imgDelivGitHub struct {
	t             testing.TB
	mu            sync.Mutex
	url           string
	storage       string
	routes        map[string]imgDelivHTTPResponse
	requests      []imgDelivGitHubRequest
	blobs         map[string][]byte
	storageRoutes map[string]imgDelivHTTPResponse
	downloads     []map[string]string
	token         string
	start         time.Time
}

func imgDelivWriteRawHTTPResponse(w http.ResponseWriter, resp imgDelivHTTPResponse) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	statusText := http.StatusText(resp.status)
	if statusText == "" {
		statusText = "Status"
	}
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 %d %s\r\n", resp.status, statusText)
	chunked := false
	hasContentLength := false
	keys := make([]string, 0, len(resp.headers))
	for k := range resp.headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := resp.headers[k]
		if strings.EqualFold(k, "Transfer-Encoding") && v == "chunked" {
			chunked = true
		}
		if strings.EqualFold(k, "Content-Length") {
			hasContentLength = true
		}
		_, _ = fmt.Fprintf(rw, "%s: %s\r\n", k, v)
	}
	if !chunked && !hasContentLength {
		_, _ = fmt.Fprintf(rw, "Content-Length: %d\r\n", len(resp.body))
	}
	_, _ = fmt.Fprintf(rw, "Connection: close\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}
	if chunked {
		for start := 0; start < len(resp.body); start += 65536 {
			end := min(start+65536, len(resp.body))
			chunk := resp.body[start:end]
			if _, err := fmt.Fprintf(rw, "%x\r\n", len(chunk)); err != nil {
				return
			}
			if _, err := rw.Write(chunk); err != nil {
				return
			}
			if _, err := rw.WriteString("\r\n"); err != nil {
				return
			}
			if err := rw.Flush(); err != nil {
				return
			}
		}
		_, _ = rw.WriteString("0\r\n\r\n")
		_ = rw.Flush()
	} else {
		_, _ = rw.Write(resp.body)
		_ = rw.Flush()
	}
}

func imgDelivFlattenHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}

func imgDelivNewGitHub(t testing.TB) *imgDelivGitHub {
	t.Helper()
	gh := &imgDelivGitHub{
		t:             t,
		routes:        map[string]imgDelivHTTPResponse{},
		blobs:         map[string][]byte{},
		storageRoutes: map[string]imgDelivHTTPResponse{},
		token:         "fixture-read-token",
		start:         time.Now().UTC(),
	}

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		query := r.URL.RawQuery
		full := path
		if query != "" {
			full = path + "?" + query
		}
		hdrs := imgDelivFlattenHeaders(r.Header)
		gh.mu.Lock()
		gh.requests = append(gh.requests, imgDelivGitHubRequest{
			path:    path,
			query:   query,
			headers: hdrs,
		})
		reply, ok := gh.routes[full]
		if !ok {
			reply, ok = gh.routes[path]
		}
		if !ok {
			reply = imgDelivHTTPResponse{status: 404, body: []byte(`{"message":"Not Found"}`)}
		}
		if hdrs["Authorization"] != "Bearer "+gh.token {
			reply = imgDelivHTTPResponse{status: 401, body: []byte(`{"message":"Bad credentials"}`)}
		}
		gh.mu.Unlock()
		imgDelivWriteRawHTTPResponse(w, reply)
	}))
	t.Cleanup(apiSrv.Close)

	storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdrs := imgDelivFlattenHeaders(r.Header)
		gh.mu.Lock()
		gh.downloads = append(gh.downloads, hdrs)
		blobID := strings.TrimPrefix(r.URL.Path, "/blob/")
		data, hasBlob := gh.blobs[blobID]
		_, hasAuth := hdrs["Authorization"]
		var reply imgDelivHTTPResponse
		if hasAuth || !hasBlob {
			st := 404
			if hasBlob {
				st = 400
			}
			reply = imgDelivHTTPResponse{status: st}
		} else if custom, ok := gh.storageRoutes[r.URL.Path]; ok {
			reply = custom
		} else {
			reply = imgDelivHTTPResponse{status: 200, body: data}
		}
		gh.mu.Unlock()
		imgDelivWriteRawHTTPResponse(w, reply)
	}))
	t.Cleanup(storageSrv.Close)

	apiPort := apiSrv.Listener.Addr().(*net.TCPAddr).Port
	storagePort := storageSrv.Listener.Addr().(*net.TCPAddr).Port
	gh.url = fmt.Sprintf("http://127.0.0.1:%d", apiPort)
	gh.storage = fmt.Sprintf("http://localhost:%d", storagePort)
	return gh
}

func imgDelivNewOfflineGitHub(t testing.TB) *imgDelivGitHub {
	t.Helper()
	return &imgDelivGitHub{
		t:             t,
		url:           "https://api.github.com",
		storage:       "https://artifact.example.test",
		routes:        map[string]imgDelivHTTPResponse{},
		blobs:         map[string][]byte{},
		storageRoutes: map[string]imgDelivHTTPResponse{},
		token:         "fixture-read-token",
		start:         time.Now().UTC(),
	}
}

func (g *imgDelivGitHub) stamp(ageSeconds float64) string {
	return g.start.Add(-time.Duration(ageSeconds * float64(time.Second))).UTC().Format("2006-01-02T15:04:05Z")
}

func (g *imgDelivGitHub) setJSON(path string, doc any) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[path] = imgDelivHTTPResponse{
		status:  200,
		headers: map[string]string{"Content-Type": "application/json"},
		body:    imgDelivCompactJSONBytes(g.t, doc),
	}
}

func (g *imgDelivGitHub) setRoute(path string, resp imgDelivHTTPResponse) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[path] = resp
}

func (g *imgDelivGitHub) deleteRoute(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.routes, path)
}

func (g *imgDelivGitHub) getRoute(path string) (imgDelivHTTPResponse, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, ok := g.routes[path]
	return r, ok
}

func (g *imgDelivGitHub) setStorageRoute(path string, resp imgDelivHTTPResponse) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.storageRoutes[path] = resp
}

func (g *imgDelivGitHub) download(artifact int, data []byte, builderOpt ...string) {
	builder := imgDelivBuilder
	if len(builderOpt) > 0 && builderOpt[0] != "" {
		builder = builderOpt[0]
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", builder, artifact)] = imgDelivHTTPResponse{
		status:  302,
		headers: map[string]string{"Location": fmt.Sprintf("%s/blob/%d", g.storage, artifact)},
	}
	g.blobs[strconv.Itoa(artifact)] = append([]byte(nil), data...)
}

func (g *imgDelivGitHub) paths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, len(g.requests))
	for i, r := range g.requests {
		out[i] = r.path
	}
	return out
}

func (g *imgDelivGitHub) snapshotRequests() []imgDelivGitHubRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *imgDelivGitHub) snapshotDownloads() []map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.downloads)
}

func (g *imgDelivGitHub) clearRequests() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = nil
}

func imgDelivOfflineDeliveryRoutes(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub) {
	t.Helper()
	gh.mu.Lock()
	routes := make(map[string]any, len(gh.routes))
	for path, resp := range gh.routes {
		st, hdrs, body := resp.status, resp.headers, resp.body
		if st == 302 {
			loc := hdrs["Location"]
			id := loc[strings.LastIndex(loc, "/")+1:]
			st, hdrs, body = 200, map[string]string{}, gh.blobs[id]
		}
		if hdrs == nil {
			hdrs = map[string]string{}
		}
		routes[path] = map[string]any{
			"status":   st,
			"headers":  hdrs,
			"body_b64": base64.StdEncoding.EncodeToString(body),
		}
	}
	gh.mu.Unlock()
	routesPath := filepath.Join(p.root, "bin", "github.json")
	infratest.WriteFile(t, routesPath, imgDelivCompactJSONBytes(t, routes), 0o644)
	infratest.WriteFile(t, filepath.Join(p.root, "bin", "curl.json"), imgDelivCompactJSONBytes(t, map[string]any{
		"mode":        "offline",
		"routes_file": routesPath,
	}), 0o644)
}

// --- Descriptor & Builds builder ---

type imgDelivTargetPair struct {
	target string
	name   string
}

func imgDelivDefaultTargets() []imgDelivTargetPair {
	return []imgDelivTargetPair{{target: imgDelivName, name: imgDelivName}}
}

func imgDelivDescriptorOf(targets []imgDelivTargetPair) map[string]any {
	images := make(map[string]any, len(targets))
	for _, pair := range targets {
		images[pair.target] = map[string]any{
			"repository":  fmt.Sprintf("%s/%s/%s", imgDelivHarbor, imgDelivProject, pair.name),
			"build_paths": []any{"Dockerfile"},
		}
	}
	return map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images":    images,
	}
}

type imgDelivArtifactEntry struct {
	meta map[string]any
	data []byte
}

type imgDelivBuilds struct {
	t             testing.TB
	github        *imgDelivGitHub
	directory     string
	form          string
	targets       []imgDelivTargetPair
	builder       string
	buildWorkflow string
	descriptor    any // map[string]any, []byte, or nil
	runs          map[string][]map[string]any
	artifacts     map[int][]imgDelivArtifactEntry
	archives      map[int][]byte
	roots         map[int]string
	receipts      map[int][]byte
	refs          []map[string]any
}

func imgDelivNewBuilds(t testing.TB, gh *imgDelivGitHub, dir, form string, targets []imgDelivTargetPair, builder, buildWorkflow string) *imgDelivBuilds {
	t.Helper()
	if form == "" {
		form = "none"
	}
	if len(targets) == 0 {
		targets = imgDelivDefaultTargets()
	}
	if builder == "" {
		builder = imgDelivBuilder
	}
	if buildWorkflow == "" {
		buildWorkflow = imgDelivBuild
	}
	runs := map[string][]map[string]any{buildWorkflow: {}}
	if form == "checks" {
		runs[imgDelivChecks] = []map[string]any{}
	}
	return &imgDelivBuilds{
		t:             t,
		github:        gh,
		directory:     dir,
		form:          form,
		targets:       targets,
		builder:       builder,
		buildWorkflow: buildWorkflow,
		descriptor:    imgDelivDescriptorOf(targets),
		runs:          runs,
		artifacts:     map[int][]imgDelivArtifactEntry{},
		archives:      map[int][]byte{},
		roots:         map[int]string{},
		receipts:      map[int][]byte{},
		refs:          []map[string]any{},
	}
}

type imgDelivRefSpec struct {
	name string
	kind string
	sha  string
}

func imgDelivRefs(entries ...imgDelivRefSpec) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"ref":     "refs/tags/" + e.name,
			"node_id": "n",
			"object":  map[string]any{"type": e.kind, "sha": e.sha, "url": "u"},
		})
	}
	return out
}

func (b *imgDelivBuilds) declare(label, sha string, kindOpt ...string) {
	kind := "commit"
	if len(kindOpt) > 0 && kindOpt[0] != "" {
		kind = kindOpt[0]
	}
	b.refs = append(b.refs, imgDelivRefs(imgDelivRefSpec{name: label, kind: kind, sha: sha})...)
}

func (b *imgDelivBuilds) addRun(runID int, commit, workflow string, age float64, changes map[string]any) map[string]any {
	stamp := b.github.stamp(age)
	listed := map[string]any{
		"id":              runID,
		"path":            workflow,
		"head_branch":     "main",
		"head_sha":        commit,
		"event":           imgDelivEvent[b.form],
		"status":          "completed",
		"conclusion":      "success",
		"created_at":      stamp,
		"updated_at":      stamp,
		"run_started_at":  stamp,
		"repository":      map[string]any{"full_name": b.builder},
		"head_repository": map[string]any{"full_name": b.builder},
	}
	for k, v := range changes {
		listed[k] = v
	}
	b.runs[workflow] = append(b.runs[workflow], listed)
	return listed
}

func (b *imgDelivBuilds) addArtifact(runID, ident int, commit, name string, data []byte, changes map[string]any) map[string]any {
	buildRuns := b.runs[b.buildWorkflow]
	createdAt := buildRuns[len(buildRuns)-1]["run_started_at"]
	listed := map[string]any{
		"id":            ident,
		"name":          name,
		"size_in_bytes": len(data),
		"expired":       false,
		"created_at":    createdAt,
		"digest":        imgDelivDigest(data),
		"workflow_run":  map[string]any{"id": runID, "head_sha": commit},
	}
	for k, v := range changes {
		listed[k] = v
	}
	b.artifacts[runID] = append(b.artifacts[runID], imgDelivArtifactEntry{meta: listed, data: append([]byte(nil), data...)})
	return listed
}

type imgDelivBuildOpts struct {
	age         float64
	hasAge      bool
	archive     *imgDelivOCIArchiveOpts
	artifact    map[string]any
	noArtifacts bool
	runChanges  map[string]any
}

func (b *imgDelivBuilds) build(runID int, commit string, opts imgDelivBuildOpts) map[string]any {
	b.t.Helper()
	age := 5.0
	if opts.hasAge || opts.age != 0 {
		age = opts.age
	}
	listed := b.addRun(runID, commit, b.buildWorkflow, age, opts.runChanges)
	if _, ok := b.artifacts[runID]; !ok {
		b.artifacts[runID] = []imgDelivArtifactEntry{}
	}
	if !opts.noArtifacts {
		for n, pair := range b.targets {
			archivePath := filepath.Join(b.directory, fmt.Sprintf("%d.%s.oci.tar", runID, pair.target))
			var ao imgDelivOCIArchiveOpts
			if opts.archive != nil {
				ao = *opts.archive
			}
			if ao.image.layer == nil {
				ao.image.layer = []byte(fmt.Sprintf("%s %d %s", commit, runID, pair.target))
			}
			root := imgDelivOCIArchive(b.t, archivePath, ao)
			data, err := os.ReadFile(archivePath)
			if err != nil {
				b.t.Fatalf("read archive %s: %v", archivePath, err)
			}
			ident := runID * 10
			if n > 0 {
				ident = runID*10 + n + 1
			}
			b.addArtifact(runID, ident, commit, pair.target+".oci.tar", data, opts.artifact)
			if n == 0 {
				b.roots[runID] = root
				b.archives[runID] = data
			}
		}
		receiptBytes := imgDelivCompactJSONBytes(b.t, map[string]any{
			"schema":        1,
			"source_commit": commit,
		})
		b.receipts[runID] = receiptBytes
		b.addArtifact(runID, runID*10+1, commit, "images-receipt.json", receiptBytes, nil)
	}
	return listed
}

func (b *imgDelivBuilds) check(runID int, commit string, age float64, hasAge bool, changes map[string]any) map[string]any {
	if !hasAge && age == 0 {
		age = 5
	}
	return b.addRun(runID, commit, imgDelivChecks, age, changes)
}

func (b *imgDelivBuilds) qualify(runID int, commit string, opts ...imgDelivBuildOpts) {
	b.t.Helper()
	var o imgDelivBuildOpts
	if len(opts) > 0 {
		o = opts[0]
	}
	b.build(runID, commit, o)
	if b.form == "checks" {
		b.check(runID+100, commit, 5, true, nil)
	}
}

func (b *imgDelivBuilds) serve(chain ...string) {
	b.t.Helper()
	if len(chain) == 0 {
		chain = []string{imgDelivC3, imgDelivC2, imgDelivC1}
	}
	gh := b.github
	gh.setJSON(fmt.Sprintf("/repos/%s/branches/main", b.builder), map[string]any{
		"commit": map[string]any{"sha": chain[0]},
	})
	commits := make([]map[string]any, 0, len(chain))
	for i, c := range chain {
		parents := []map[string]any{}
		if i+1 < len(chain) {
			parents = append(parents, map[string]any{"sha": chain[i+1]})
		}
		commits = append(commits, map[string]any{"sha": c, "parents": parents})
	}
	gh.setJSON(fmt.Sprintf("/repos/%s/commits", b.builder), commits)
	gh.setJSON(fmt.Sprintf("/repos/%s%s", b.builder, imgDelivDeclarations), b.refs)

	shas := map[string]bool{}
	for _, r := range b.refs {
		obj := r["object"].(map[string]any)
		if obj["type"] == "commit" {
			shas[obj["sha"].(string)] = true
		}
	}
	for workflow, listed := range b.runs {
		wfName := workflow[strings.LastIndex(workflow, "/")+1:]
		path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs", b.builder, wfName)
		gh.setJSON(path, map[string]any{"total_count": len(listed), "workflow_runs": listed})
		localShas := map[string]bool{}
		for s := range shas {
			localShas[s] = true
		}
		for _, r := range listed {
			localShas[r["head_sha"].(string)] = true
		}
		for sha := range localShas {
			own := []map[string]any{}
			for _, r := range listed {
				if r["head_sha"] == sha {
					own = append(own, r)
				}
			}
			gh.setJSON(
				fmt.Sprintf("%s?branch=main&head_sha=%s&per_page=100", path, sha),
				map[string]any{"total_count": len(own), "workflow_runs": own},
			)
		}
	}
	for runID, arts := range b.artifacts {
		listed := make([]map[string]any, 0, len(arts))
		for _, a := range arts {
			listed = append(listed, a.meta)
		}
		gh.setJSON(
			fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts", b.builder, runID),
			map[string]any{"total_count": len(listed), "artifacts": listed},
		)
		for _, a := range arts {
			id := imgDelivAsInt(a.meta["id"])
			gh.download(id, a.data, b.builder)
		}
	}
	if b.descriptor != nil {
		var body []byte
		if raw, ok := b.descriptor.([]byte); ok {
			body = raw
		} else {
			body = imgDelivCompactJSONBytes(b.t, b.descriptor)
		}
		gh.setRoute(fmt.Sprintf("/repos/%s/contents/.keroack/images.json", b.builder), imgDelivHTTPResponse{
			status: 200,
			body:   body,
		})
	}
}

func imgDelivAsInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case int64:
		return int(x)
	default:
		panic(fmt.Sprintf("unexpected int type %T", v))
	}
}

// --- Survey writer & common scenario fixtures ---

type imgDelivSurveyWord struct {
	kind string
	set  string
}

type imgDelivWriteSurveyOpts struct {
	harbor  map[string]map[string]any
	mirror  map[string]map[string]any
	records []map[string]any
	words   []imgDelivSurveyWord
}

func imgDelivWriteSurvey(t testing.TB, p *imgDelivPublisher, opts imgDelivWriteSurveyOpts) {
	t.Helper()
	harbor := map[string]map[string]any{imgDelivName: imgDelivDelivered()}
	for k, v := range opts.harbor {
		harbor[k] = v
	}
	mirror := map[string]map[string]any{imgDelivName: imgDelivDelivered()}
	for k, v := range opts.mirror {
		mirror[k] = v
	}
	nameSet := map[string]bool{}
	for k := range harbor {
		nameSet[k] = true
	}
	for k := range mirror {
		nameSet[k] = true
	}
	names := make([]string, 0, len(nameSet))
	for k := range nameSet {
		names = append(names, k)
	}
	sort.Strings(names)
	repos := make(map[string]any, len(names))
	for _, n := range names {
		h := harbor[n]
		if h == nil {
			h = map[string]any{}
		}
		m := mirror[n]
		if m == nil {
			m = map[string]any{}
		}
		repos[n] = map[string]any{"harbor": h, "mirror": m}
	}
	records := opts.records
	if records == nil {
		records = []map[string]any{}
	}
	words := make([]map[string]any, 0, len(opts.words))
	for _, w := range opts.words {
		words = append(words, map[string]any{
			"kind": w.kind,
			"set":  w.set,
			"text": fmt.Sprintf("%s is %s", w.set, w.kind),
		})
	}
	doc := map[string]any{
		"schema":       1,
		"mode":         "pass",
		"repositories": repos,
		"restores":     []any{},
		"records":      records,
		"words":        words,
	}
	infratest.WriteFile(t, filepath.Join(p.work, "survey.json"), imgDelivCompactJSONBytes(t, doc), 0o644)
}

type imgDelivWorldOpts struct {
	form            string
	staleAfter      int
	targets         []imgDelivTargetPair
	maxArchiveBytes int
}

func imgDelivWorld(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub, opts imgDelivWorldOpts) *imgDelivBuilds {
	t.Helper()
	form := opts.form
	if form == "" {
		form = "none"
	}
	targets := opts.targets
	if len(targets) == 0 {
		targets = imgDelivDefaultTargets()
	}
	seen := map[string]bool{}
	var names []string
	for _, pair := range targets {
		if !seen[pair.name] {
			seen[pair.name] = true
			names = append(names, pair.name)
		}
	}
	p.writeTable(imgDelivTableOpts{
		form:            form,
		staleAfter:      opts.staleAfter,
		names:           names,
		maxArchiveBytes: opts.maxArchiveBytes,
	})
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{})
	archives := filepath.Join(p.root, "archives")
	if err := os.MkdirAll(archives, 0o755); err != nil {
		t.Fatalf("mkdir archives: %v", err)
	}
	return imgDelivNewBuilds(t, gh, archives, form, targets, imgDelivBuilder, imgDelivBuild)
}

type imgDelivPrepareImportOpts struct {
	two    bool
	scheme string
	reader string
}

func imgDelivPrepareImport(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub, opts imgDelivPrepareImportOpts) *imgDelivBuilds {
	t.Helper()
	targets := imgDelivDefaultTargets()
	if opts.two {
		targets = []imgDelivTargetPair{{target: "api", name: imgDelivName}, {target: "worker", name: imgDelivWorker}}
	}
	names := make([]string, len(targets))
	for i, pair := range targets {
		names[i] = pair.name
	}
	p.writeTable(imgDelivTableOpts{names: names, scheme: opts.scheme, reader: opts.reader})
	if strings.HasPrefix(opts.reader, "public ") {
		_ = os.Remove(filepath.Join(p.registries, "ghcr.io", "private"))
		parts := strings.Fields(opts.reader)
		infratest.WriteText(t, filepath.Join(p.registries, "ghcr.io", "bearer"), parts[1])
	}
	archives := filepath.Join(p.root, "archives")
	if err := os.MkdirAll(archives, 0o755); err != nil {
		t.Fatalf("mkdir archives: %v", err)
	}
	builds := imgDelivNewBuilds(t, gh, archives, "none", targets, imgDelivBuilder, imgDelivBuild)
	builds.qualify(103, imgDelivC3)
	builds.serve(imgDelivC3)
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("prepare_import survey failed: %s", res.Stderr)
	}
	p.fetched(gh)
	return builds
}

func imgDelivTwoPendingSets(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub) {
	t.Helper()
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	for _, step := range []struct {
		run   int
		chain []string
	}{
		{102, []string{imgDelivC2, imgDelivC1}},
		{103, []string{imgDelivC3, imgDelivC2, imgDelivC1}},
	} {
		builds.qualify(step.run, step.chain[0])
		builds.serve(step.chain...)
		if res := p.survey(nil); res.ExitCode != 0 {
			t.Fatalf("survey failed: %s", res.Stderr)
		}
		p.fetched(gh)
		p.imported()
		p.freshPass()
	}
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("final survey failed: %s", res.Stderr)
	}
}

func imgDelivPendingBeforeCandidate(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub) {
	t.Helper()
	builds := imgDelivNewBuilds(t, gh, p.root, "none", nil, "", "")
	builds.qualify(102, imgDelivC2)
	builds.serve(imgDelivC2, imgDelivC1)
	p.skopeoControl(map[string]any{
		"copy_failure_destination": fmt.Sprintf("docker://%s:%s", imgDelivMirrorImage, imgDelivC2),
	})
	res, doc := p.fullPass(gh)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d: %s", res.ExitCode, res.Stderr)
	}
	if len(doc["delivered"].([]any)) != 0 {
		t.Fatalf("expected empty delivered, got %v", doc["delivered"])
	}
	if _, ok := p.tag(imgDelivHarbor, imgDelivC2+".delivery"); !ok {
		t.Fatalf("expected %s.delivery in harbor", imgDelivC2)
	}
	builds.qualify(103, imgDelivC3)
	builds.serve()
	p.freshPass()
}

func imgDelivNamedImport(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub, name string) map[string]any {
	t.Helper()
	p.writeTable(imgDelivTableOpts{names: []string{name}})
	builds := imgDelivNewBuilds(t, gh, p.root, "none", []imgDelivTargetPair{{target: imgDelivName, name: name}}, "", "")
	builds.qualify(103, imgDelivC3)
	builds.serve(imgDelivC3)
	listed := []string{
		filepath.Join(p.registries, imgDelivHarbor, "tags", strings.ReplaceAll(imgDelivProject+"/"+name, "/", "%2F")),
		filepath.Join(p.registries, "ghcr.io", "tags", strings.ReplaceAll("keroack/"+imgDelivProject+"/"+name, "/", "%2F")),
	}
	for _, d := range listed {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if res := p.survey(nil); res.ExitCode != 0 {
		t.Fatalf("survey failed: %s", res.Stderr)
	}
	p.fetched(gh)
	for _, d := range listed {
		if err := os.Remove(d); err != nil {
			t.Fatalf("rmdir %s: %v", d, err)
		}
	}
	return p.document("fetch")["sets"].([]any)[0].(map[string]any)
}

func imgDelivDeclarationBuilders(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub) map[string]*imgDelivBuilds {
	t.Helper()
	builders := map[string]*imgDelivBuilds{}
	baseLines := p.tableLines(imgDelivTableOpts{})
	lines := append([]string(nil), baseLines[:len(baseLines)-1]...)
	imgDelivWriteSurvey(t, p, imgDelivWriteSurveyOpts{})
	specs := []struct {
		runs    int
		builder string
	}{
		{100, "keroack/a"},
		{300, "keroack/b"},
		{500, "keroack/c"},
	}
	for _, sp := range specs {
		name := strings.TrimPrefix(sp.builder, "keroack/") + "-service"
		lines = append(lines, fmt.Sprintf("builder %s %s none workflow_dispatch %s", sp.builder, imgDelivBuild, name))
		dir := filepath.Join(p.root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		b := imgDelivNewBuilds(t, gh, dir, "none", []imgDelivTargetPair{{target: name, name: name}}, sp.builder, imgDelivBuild)
		b.qualify(sp.runs+2, imgDelivC2)
		b.qualify(sp.runs+3, imgDelivC3)
		b.serve()
		builders[sp.builder] = b
	}
	infratest.WriteText(t, p.table, strings.Join(lines, "\n")+"\n")
	return builders
}

// --- Pending record helpers ---

func imgDelivCandidateRecord(t testing.TB, p *imgDelivPublisher, gh *imgDelivGitHub) []imgDelivLayerSpec {
	t.Helper()
	doc := p.fetched(gh)
	rec := doc["sets"].([]any)[0].(map[string]any)["record"].(map[string]any)
	layout := rec["layout"].(string)
	manifest := imgDelivParseJSONMap(t, imgDelivBlobOf(t, layout, rec))
	rawLayers := manifest["layers"].([]any)
	layers := make([]imgDelivLayerSpec, 0, len(rawLayers))
	for _, item := range rawLayers {
		m := item.(map[string]any)
		layers = append(layers, imgDelivLayerSpec{
			mediaType: m["mediaType"].(string),
			data:      imgDelivBlobOf(t, layout, m),
		})
	}
	entries, err := os.ReadDir(p.work)
	if err != nil {
		t.Fatalf("readdir work: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			_ = os.Remove(filepath.Join(p.work, e.Name()))
		}
	}
	gh.clearRequests()
	return layers
}

func imgDelivEditedLayers(t testing.TB, layers []imgDelivLayerSpec, change func(map[string]any)) []imgDelivLayerSpec {
	t.Helper()
	doc := imgDelivParseJSONMap(t, layers[0].data)
	change(doc)
	out := make([]imgDelivLayerSpec, len(layers))
	out[0] = imgDelivLayerSpec{mediaType: imgDelivDelivery, data: imgDelivCompactJSONBytes(t, doc)}
	copy(out[1:], layers[1:])
	return out
}

func imgDelivPulled(t testing.TB, baseDir, name string, layers []imgDelivLayerSpec) map[string]any {
	t.Helper()
	layout := filepath.Join(baseDir, "pulled", name)
	img := imgDelivRecordImage(t, layers, nil)
	return map[string]any{
		"name":   name,
		"commit": imgDelivC3,
		"digest": imgDelivWriteLayout(t, layout, img),
		"layout": layout,
	}
}

// --- Dual receipt & staged helpers ---

func imgDelivDualReceipt(t testing.TB, commit, target, name string, img imgDelivImage, archive []byte) map[string]any {
	t.Helper()
	idx := imgDelivParseJSONMap(t, img.manifest)
	children := map[string]any{}
	for _, item := range idx["manifests"].([]any) {
		leaf := item.(map[string]any)
		plat := leaf["platform"].(map[string]any)
		children["linux/"+plat["architecture"].(string)] = leaf["digest"].(string)
	}
	seal := map[string]any{
		"digest":   imgDelivDigest(img.manifest),
		"sha256":   strings.TrimPrefix(imgDelivDigest(archive), "sha256:"),
		"children": children,
	}
	return map[string]any{
		"schema":        1,
		"source_commit": commit,
		"git_ref":       "refs/heads/main",
		"images": map[string]any{
			target: map[string]any{
				"repository":       fmt.Sprintf("%s/%s/%s", imgDelivHarbor, imgDelivProject, name),
				"container_client": "remote",
				"source":           "built",
				"published":        false,
				"digest":           nil,
				"reference":        nil,
				"platforms":        []string{"linux/amd64", "linux/arm64"},
			},
		},
		"export": map[string]any{
			"buildkit": "v0.34.2",
			"archives": map[string]any{target: seal},
		},
	}
}

func imgDelivAttachDualReceipt(t testing.TB, builds *imgDelivBuilds, runID int, commit, target string, img imgDelivImage, archive []byte) {
	t.Helper()
	desc := builds.descriptor.(map[string]any)
	imgs := desc["images"].(map[string]any)
	imgs[target].(map[string]any)["platforms"] = []string{"linux/amd64", "linux/arm64"}
	kept := make([]imgDelivArtifactEntry, 0, len(builds.artifacts[runID]))
	for _, entry := range builds.artifacts[runID] {
		if entry.meta["name"] != "images-receipt.json" {
			kept = append(kept, entry)
		}
	}
	builds.artifacts[runID] = kept
	var name string
	for _, pair := range builds.targets {
		if pair.target == target {
			name = pair.name
			break
		}
	}
	receipt := imgDelivDualReceipt(t, commit, target, name, img, archive)
	builds.addArtifact(runID, runID*10+1, commit, "images-receipt.json", imgDelivCompactJSONBytes(t, receipt), nil)
}

func imgDelivSeedStagedBlobs(t testing.TB, p *imgDelivPublisher, img imgDelivImage, repoPath, tag string) string {
	t.Helper()
	blobsDir := filepath.Join(p.registries, imgDelivHarbor, "blobs")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	for d, data := range img.blobs {
		infratest.WriteFile(t, filepath.Join(blobsDir, strings.TrimPrefix(d, "sha256:")), data, 0o644)
	}
	listed := filepath.Join(p.registries, imgDelivHarbor, "tags", strings.ReplaceAll(repoPath, "/", "%2F"))
	if err := os.MkdirAll(listed, 0o755); err != nil {
		t.Fatalf("mkdir tags: %v", err)
	}
	root := imgDelivDigest(img.manifest)
	infratest.WriteText(t, filepath.Join(listed, tag), root)
	return root
}

type imgDelivStagedEntry struct {
	target string
	name   string
	image  imgDelivImage
	source string
	isDual bool
}

func imgDelivStagedReceiptDoc(t testing.TB, commit, stagePrefix string, entries []imgDelivStagedEntry, buildkit any) map[string]any {
	t.Helper()
	imagesOut := map[string]any{}
	stagedOut := map[string]any{}
	for _, e := range entries {
		rootDigest := imgDelivDigest(e.image.manifest)
		sum := sha256.Sum256([]byte(commit + ":" + e.target))
		recipeSHA := hex.EncodeToString(sum[:])
		imgObj := map[string]any{
			"repository":       fmt.Sprintf("%s/%s/%s", imgDelivHarbor, imgDelivProject, e.name),
			"recipe_sha256":    recipeSHA,
			"source_tree":      strings.Repeat("1", 40),
			"container_client": "remote",
			"source":           e.source,
			"published":        false,
			"digest":           nil,
			"reference":        nil,
		}
		stObj := map[string]any{
			"ref":    fmt.Sprintf("%s/%s/%s/%s:build-v2-%s", imgDelivHarbor, stagePrefix, strings.ToLower(imgDelivBuilder), e.target, recipeSHA),
			"digest": rootDigest,
		}
		if e.isDual {
			imgObj["platforms"] = []string{"linux/amd64", "linux/arm64"}
			parsed := imgDelivParseJSONMap(t, e.image.manifest)
			children := map[string]any{}
			for _, item := range parsed["manifests"].([]any) {
				m := item.(map[string]any)
				plat := m["platform"].(map[string]any)
				children["linux/"+plat["architecture"].(string)] = m["digest"].(string)
			}
			stObj["children"] = children
		} else {
			imgObj["platform"] = "linux/amd64"
		}
		imagesOut[e.target] = imgObj
		stagedOut[e.target] = stObj
	}
	return map[string]any{
		"schema":        1,
		"source_commit": commit,
		"git_ref":       "refs/heads/main",
		"images":        imagesOut,
		"export": map[string]any{
			"buildkit": buildkit,
			"staged":   stagedOut,
		},
	}
}

// --- Diagnostic & owed-commit formatters ---

func imgDelivFormatManifestFailure(reference, tag, image, answer string) string {
	return strings.NewReplacer(
		"{reference}", reference,
		"{tag}", tag,
		"{image}", image,
		"{answer}", answer,
	).Replace(imgDelivManifestFailure)
}

func imgDelivUnreadableLine(line int) string {
	return fmt.Sprintf("line %d is not one the publisher reads: nothing read", line)
}

func imgDelivUnbound(field, value, expected string, runOpt ...int) string {
	run := 103
	if len(runOpt) > 0 {
		run = runOpt[0]
	}
	return fmt.Sprintf("%s run %d: its %s is %s where the table admits %s: not bound",
		imgDelivBuilder, run, field, value, expected)
}

func imgDelivF15(name, recorded, bound string) string {
	return fmt.Sprintf("%s/%s/%s:%s.delivery in Harbor binds %s and run 103 binds %s: held, nothing written; an operator decides whether the record stands",
		imgDelivHarbor, imgDelivProject, name, imgDelivC3, recorded, bound)
}

func imgDelivF16(commit, why string) string {
	return fmt.Sprintf("%s@%s: Harbor holds a delivery record the mirror lacks, and no run binds it again (%s): held, nothing written; an operator decides whether it stands",
		imgDelivBuilder, commit, why)
}

func imgDelivF17(who, status, path string) string {
	return fmt.Sprintf("%s: GitHub answered %s for %s: refused", who, status, path)
}

func imgDelivWaits(head, owed, labels string, builderOpt ...string) imgDelivWordPair {
	builder := imgDelivBuilder
	if len(builderOpt) > 0 && builderOpt[0] != "" {
		builder = builderOpt[0]
	}
	return imgDelivWordPair{
		kind: "notice",
		text: fmt.Sprintf("%s@%s: outside this pass's binding range, which ends at %s, tagged %s: it waits for that delivery",
			builder, head, owed, labels),
	}
}

func imgDelivOwedNotice(commit, labels, rest string, builderOpt ...string) imgDelivWordPair {
	if rest == "" {
		rest = "bound for this pass"
	}
	builder := imgDelivBuilder
	if len(builderOpt) > 0 && builderOpt[0] != "" {
		builder = builderOpt[0]
	}
	return imgDelivWordPair{
		kind: "notice",
		text: fmt.Sprintf("%s@%s: tagged %s, %s", builder, commit, labels, rest),
	}
}

func imgDelivLate(commit, labels, boundary string) imgDelivWordPair {
	return imgDelivWordPair{
		kind: "refused",
		text: fmt.Sprintf("%s@%s: tagged %s, it is late: main's first parents reach %s, which the mirror lists, first: refused while the tag stands; a new commit the owner accepts can carry its change, or the owner withdraws the tag",
			imgDelivBuilder, commit, labels, boundary),
	}
}

func imgDelivOutside(kind, sha, labels, head string) imgDelivWordPair {
	return imgDelivWordPair{
		kind: "notice",
		text: fmt.Sprintf("%s: the %s %s, tagged %s, lies outside main's first parents from %s: no delivery waits for it",
			imgDelivBuilder, kind, sha, labels, head),
	}
}

func imgDelivUnresolved(labels, gap, head, last string, builderOpt ...string) imgDelivWordPair {
	builder := imgDelivBuilder
	if len(builderOpt) > 0 && builderOpt[0] != "" {
		builder = builderOpt[0]
	}
	return imgDelivWordPair{
		kind: "refused",
		text: fmt.Sprintf("%s: the placement of %s is unresolved at %s, from %s verified to %s: nothing of %s is bound this pass: refused",
			builder, labels, gap, head, last, builder),
	}
}

func imgDelivIncomplete(builder, status, path string) string {
	return fmt.Sprintf("%s: GitHub answered %s for %s: its delivery tags are incomplete, and nothing of %s is bound this pass: refused",
		builder, status, path, builder)
}

func imgDelivTypeConflict(builder, sha, path, types string) string {
	return fmt.Sprintf("GitHub answered conflicting object types for %s@%s at %s (%s): nothing changed this pass",
		builder, sha, path, types)
}

func imgDelivTargeted(workflow string) string {
	return fmt.Sprintf("/repos/%s/actions/workflows/%s/runs%s",
		imgDelivBuilder, workflow[strings.LastIndex(workflow, "/")+1:], imgDelivQuery)
}

func imgDelivLookup(workflow string) string {
	return fmt.Sprintf("%s@%s: GitHub's runs of %s for it at %s are incomplete or contradict its listing: none is taken to be absent, and nothing of %s is bound this pass: refused",
		imgDelivBuilder, imgDelivC2, workflow, imgDelivTargeted(workflow), imgDelivBuilder)
}

func imgDelivObstructed(text string, kindOpt ...string) imgDelivWordPair {
	kind := "refused"
	if len(kindOpt) > 0 && kindOpt[0] != "" {
		kind = kindOpt[0]
	}
	return imgDelivWordPair{kind: kind, text: fmt.Sprintf("%s@%s: %s", imgDelivBuilder, imgDelivC2, text)}
}

func imgDelivHistory(rows ...[]string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		parents := make([]map[string]any, 0, len(row)-1)
		for _, p := range row[1:] {
			parents = append(parents, map[string]any{"sha": p})
		}
		out = append(out, map[string]any{"sha": row[0], "parents": parents})
	}
	return out
}

func imgDelivAnchored(sha string) string {
	return fmt.Sprintf("%s?sha=%s&per_page=100", imgDelivPage, sha)
}

func imgDelivAnswer(gh *imgDelivGitHub, path string, doc any) {
	if raw, ok := doc.([]byte); ok {
		gh.setRoute(path, imgDelivHTTPResponse{status: 200, body: raw})
	} else {
		gh.setJSON(path, doc)
	}
}

func imgDelivDeclared(gh *imgDelivGitHub, entries ...imgDelivRefSpec) {
	imgDelivAnswer(gh, fmt.Sprintf("/repos/%s%s", imgDelivBuilder, imgDelivDeclarations), imgDelivRefs(entries...))
}

func imgDelivTagObject(gh *imgDelivGitHub, sha, kind, target string) {
	imgDelivAnswer(gh, fmt.Sprintf("/repos/%s/git/tags/%s", imgDelivBuilder, sha), map[string]any{
		"sha":    sha,
		"tag":    "a",
		"object": map[string]any{"type": kind, "sha": target, "url": "u"},
	})
}

func imgDelivMatchEllipsis(text, pattern string) bool {
	parts := strings.Split(pattern, "…")
	escaped := make([]string, len(parts))
	for i, part := range parts {
		escaped[i] = regexp.QuoteMeta(part)
	}
	re := regexp.MustCompile(strings.Join(escaped, ".*"))
	return re.MatchString(text)
}

func imgDelivSplitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func imgDelivPathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func imgDelivMapMerge(base, extra map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func imgDelivSliceIndexOf(calls [][]string, target []string) int {
	for i, c := range calls {
		if slices.Equal(c, target) {
			return i
		}
	}
	return -1
}

func imgDelivGenericConfigs(t testing.TB) []struct {
	name  string
	image imgDelivImage
	fault string
} {
	t.Helper()
	return []struct {
		name  string
		image imgDelivImage
		fault string
	}{
		{
			name:  "a repeated key",
			image: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), configTransform: imgDelivRepeatedConfiguration}),
			fault: "its config is not one JSON object",
		},
		{
			name:  "an array root",
			image: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), configTransform: func([]byte) []byte { return []byte("[]") }}),
			fault: "its config is not one JSON object",
		},
		{
			name:  "another OCI case",
			image: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), configExtra: map[string]any{"OS": "windows"}}),
			fault: `its config has the key "OS", an OCI field in another case`,
		},
		{
			name:  "nested containers and a rewritten number",
			image: imgDelivOCIImage(t, imgDelivOCIImageOpts{layer: []byte("generic"), os: "linux", arch: "arm64", configTransform: imgDelivComplexConfiguration}),
			fault: "",
		},
	}
}
