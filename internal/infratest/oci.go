package infratest

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// OCIIndexMediaType is the OCI image index media type.
	OCIIndexMediaType = "application/vnd.oci.image.index.v1+json"
	// OCIManifestMediaType is the OCI image manifest media type.
	OCIManifestMediaType = "application/vnd.oci.image.manifest.v1+json"
	// OCIEmptyMediaType is the OCI empty config media type.
	OCIEmptyMediaType = "application/vnd.oci.empty.v1+json"
)

var sha256DigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var dockerfileInputPattern = regexp.MustCompile(`(?m)^(?:# syntax=|ARG (?:PYTHON|UV)_IMAGE=)(\S+)$`)

// ServicePublisher describes an upstream OCI publisher and accepted index byte length
// for the python-service Dockerfile witness.
type ServicePublisher struct {
	Host      string
	Authority string
	Service   string
	IndexSize int64
}

// ServicePublishers maps accepted python-service upstream repositories to publisher coordinates.
var ServicePublishers = map[string]ServicePublisher{
	"docker/dockerfile": {Host: "registry-1.docker.io", Authority: "auth.docker.io", Service: "registry.docker.io", IndexSize: 9078},
	"library/python":    {Host: "registry-1.docker.io", Authority: "auth.docker.io", Service: "registry.docker.io", IndexSize: 10365},
	"astral-sh/uv":      {Host: "ghcr.io", Authority: "ghcr.io", Service: "ghcr.io", IndexSize: 2195},
}

// OCIPlatform identifies an OCI manifest platform.
type OCIPlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
}

// OCIDescriptor identifies a content-addressed OCI blob or manifest.
type OCIDescriptor struct {
	MediaType string       `json:"mediaType,omitempty"`
	Digest    string       `json:"digest"`
	Size      int64        `json:"size"`
	Platform  *OCIPlatform `json:"platform,omitempty"`
}

// Hex returns the lowercase hex digest without the "sha256:" prefix.
func (d OCIDescriptor) Hex() string {
	return strings.TrimPrefix(d.Digest, "sha256:")
}

// Validate checks that d carries a valid sha256 digest and positive byte length.
func (d OCIDescriptor) Validate() error {
	if !sha256DigestPattern.MatchString(d.Digest) {
		return fmt.Errorf("invalid sha256 digest %q", d.Digest)
	}
	if d.Size <= 0 {
		return fmt.Errorf("descriptor %s size must be positive, got %d", d.Digest, d.Size)
	}
	return nil
}

// VerifyFile asserts that path exists with exact byte size and SHA-256 matching d.
func (d OCIDescriptor) VerifyFile(t testing.TB, path string) {
	t.Helper()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Size() != d.Size {
		t.Fatalf("%s: expected %d bytes, got %d", path, d.Size, info.Size())
	}
	if actual := FileSHA256(t, path); actual != d.Hex() {
		t.Fatalf("%s: expected %s, got sha256:%s", path, d.Digest, actual)
	}
}

// ServiceInputImage represents one pinned base/frontend image parsed from a service Dockerfile.
type ServiceInputImage struct {
	Repository string
	Tag        string
	Index      OCIDescriptor
}

// StagedManifest pairs a repository with a staged OCI manifest/index descriptor.
type StagedManifest struct {
	Repository string
	Descriptor OCIDescriptor
}

// ParseServiceImageInputs parses `# syntax=` and `ARG PYTHON_IMAGE=`/`ARG UV_IMAGE=`
// references from dockerfile and validates them against ServicePublishers
// (matching service_image_inputs.image_inputs).
func ParseServiceImageInputs(t testing.TB, dockerfile string) []ServiceInputImage {
	t.Helper()
	matches := dockerfileInputPattern.FindAllStringSubmatch(dockerfile, -1)
	images := make([]ServiceInputImage, 0, len(matches))
	seen := make(map[string]bool, len(matches))
	for _, m := range matches {
		ref := m[1]
		name, digest, ok := strings.Cut(ref, "@")
		if !ok {
			t.Fatalf("service image reference %q has no digest", ref)
		}
		name = strings.TrimPrefix(name, "docker.io/")
		name = strings.TrimPrefix(name, "ghcr.io/")
		repo, tag, ok := strings.Cut(name, ":")
		if !ok {
			t.Fatalf("service image reference %q has no tag", ref)
		}
		pub, ok := ServicePublishers[repo]
		if !ok {
			t.Fatalf("unexpected service image repository %q", repo)
		}
		desc := OCIDescriptor{Digest: digest, Size: pub.IndexSize}
		if err := desc.Validate(); err != nil {
			t.Fatalf("invalid descriptor for %s: %v", ref, err)
		}
		images = append(images, ServiceInputImage{
			Repository: repo,
			Tag:        tag,
			Index:      desc,
		})
		seen[repo] = true
	}
	if len(images) != len(ServicePublishers) || len(seen) != len(ServicePublishers) {
		t.Fatalf("expected %d distinct service image publishers, got %d (%v)", len(ServicePublishers), len(images), seen)
	}
	return images
}

// DownloadCacheDir resolves KEROACK_DOWNLOAD_CACHE from the environment or by
// querying the compiled engine (`cache env --format json`).
func DownloadCacheDir(t testing.TB) string {
	t.Helper()
	if value := os.Getenv("KEROACK_DOWNLOAD_CACHE"); value != "" {
		return value
	}
	res := RunEngine(t, nil, RepoRoot(t), "cache", "env", "--format", "json")
	var payload struct {
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &payload); err != nil {
		t.Fatalf("decode cache env json: %v\nstdout: %s", err, res.Stdout)
	}
	dir := payload.Variables["KEROACK_DOWNLOAD_CACHE"]
	if dir == "" {
		t.Fatalf("engine cache env returned empty KEROACK_DOWNLOAD_CACHE")
	}
	return dir
}

// PrepareServiceWheels stages verified wheels from provision/internal/contract/testdata/python-service
// into projectDir/fixture-wheels and returns pip/uv constraint pins.
func PrepareServiceWheels(t testing.TB, projectDir string, offline bool) []string {
	t.Helper()
	return PrepareServiceWheelsFrom(t, RepoPath(t, "provision", "internal", "contract", "testdata", "python-service"), projectDir, offline)
}

// PrepareServiceWheelsFrom stages verified wheels declared in fixtureDir/.keroack/project.toml
// into projectDir/fixture-wheels and returns `name==version` constraints.
func PrepareServiceWheelsFrom(t testing.TB, fixtureDir, projectDir string, offline bool) []string {
	t.Helper()
	args := []string{"project", "artifacts", "--root", fixtureDir}
	if offline {
		args = append(args, "--offline")
	}
	res := TryEngine(t, nil, RepoRoot(t), args...)
	if res.ExitCode != 0 {
		t.Fatalf("service wheels need project artifacts prepared: %s", res.Stderr)
	}
	cached := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimRight(res.Stdout, "\r\n"), "\n") {
		if line == "" {
			continue
		}
		name, path, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("unexpected project artifacts output line: %q", line)
		}
		cached[name] = path
	}
	var manifest struct {
		Artifacts []struct {
			Name   string `toml:"name"`
			URL    string `toml:"url"`
			SHA256 string `toml:"sha256"`
			Size   int64  `toml:"size"`
		} `toml:"artifacts"`
	}
	manifest = ReadTOML[struct {
		Artifacts []struct {
			Name   string `toml:"name"`
			URL    string `toml:"url"`
			SHA256 string `toml:"sha256"`
			Size   int64  `toml:"size"`
		} `toml:"artifacts"`
	}](t, filepath.Join(fixtureDir, ".keroack", "project.toml"))

	wheelhouse := filepath.Join(projectDir, "fixture-wheels")
	if err := os.MkdirAll(wheelhouse, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", wheelhouse, err)
	}
	constraints := make([]string, 0, len(manifest.Artifacts))
	for _, entry := range manifest.Artifacts {
		idx := strings.LastIndex(entry.URL, "/")
		filename := entry.URL[idx+1:]
		src, ok := cached[entry.Name]
		if !ok {
			t.Fatalf("missing cached artifact %q", entry.Name)
		}
		dst := filepath.Join(wheelhouse, filename)
		copyRegularFile(t, src, dst)
		OCIDescriptor{Digest: "sha256:" + entry.SHA256, Size: entry.Size}.VerifyFile(t, dst)
		parts := strings.SplitN(filename, "-", 3)
		if len(parts) < 2 {
			t.Fatalf("unexpected wheel filename %q", filename)
		}
		constraints = append(constraints, strings.ReplaceAll(parts[0], "_", "-")+"=="+parts[1])
	}
	return constraints
}

func copyRegularFile(t testing.TB, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir parent of %s: %v", dst, err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
}

func newStrictHTTPSClient() *http.Client {
	return &http.Client{
		Timeout: 120 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing non-https redirect to %s", req.URL)
			}
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			return nil
		},
	}
}

func fetchHTTPSBounded(t testing.TB, client *http.Client, rawURL string, headers map[string]string, maxBytes int64) []byte {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("build request %s: %v", rawURL, err)
	}
	if req.URL.Scheme != "https" {
		t.Fatalf("refusing non-https request %s", rawURL)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		t.Fatalf("GET %s: status %d: %s", rawURL, resp.StatusCode, string(body))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		t.Fatalf("read %s: %v", rawURL, err)
	}
	if int64(len(data)) > maxBytes {
		t.Fatalf("GET %s exceeded max size %d bytes", rawURL, maxBytes)
	}
	return data
}

// StageServiceRegistry stages a sparse OCI Distribution v2 filesystem store under
// rootDir/docker/registry/v2 for images, reading from or populating cacheDir
// (matching service_image_inputs.stage_registry).
func StageServiceRegistry(t testing.TB, rootDir, cacheDir string, images []ServiceInputImage, offline bool) []StagedManifest {
	t.Helper()
	store := filepath.Join(rootDir, "docker", "registry", "v2")
	client := newStrictHTTPSClient()
	tokens := map[string]string{}

	authHeader := func(repo string) string {
		if tok, ok := tokens[repo]; ok {
			return tok
		}
		pub := ServicePublishers[repo]
		query := url.Values{
			"service": {pub.Service},
			"scope":   {"repository:" + repo + ":pull"},
		}.Encode()
		raw := fetchHTTPSBounded(t, client, fmt.Sprintf("https://%s/token?%s", pub.Authority, query), nil, 65536)
		var resp struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.Token == "" {
			t.Fatalf("decode bearer token for %s: %v", repo, err)
		}
		tok := "Bearer " + resp.Token
		tokens[repo] = tok
		return tok
	}

	stage := func(img ServiceInputImage, kind string, desc OCIDescriptor) string {
		if err := desc.Validate(); err != nil {
			t.Fatal(err)
		}
		saved := filepath.Join(cacheDir, "service-oci-"+desc.Hex())
		target := filepath.Join(store, "blobs", "sha256", desc.Hex()[:2], desc.Hex(), "data")
		if info, err := os.Lstat(saved); err == nil && info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected a regular cache file, got symlink: %s", saved)
		}
		if _, err := os.Stat(saved); errors.Is(err, os.ErrNotExist) {
			if offline {
				t.Fatalf("missing %s: prepare the service fixture in ordinary mode", saved)
			}
			if err := os.MkdirAll(cacheDir, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", cacheDir, err)
			}
			scratch, err := os.MkdirTemp(cacheDir, ".service-oci-*")
			if err != nil {
				t.Fatalf("mktemp in %s: %v", cacheDir, err)
			}
			defer os.RemoveAll(scratch)
			pub := ServicePublishers[img.Repository]
			endpoint := fmt.Sprintf("https://%s/v2/%s/%s/%s", pub.Host, img.Repository, kind, desc.Digest)
			headers := map[string]string{
				"Authorization": authHeader(img.Repository),
				"Accept":        OCIIndexMediaType + ", " + OCIManifestMediaType,
			}
			data := fetchHTTPSBounded(t, client, endpoint, headers, desc.Size)
			fetched := filepath.Join(scratch, "blob")
			WriteFile(t, fetched, data, 0o644)
			desc.VerifyFile(t, fetched)
			if err := os.Rename(fetched, saved); err != nil {
				t.Fatalf("publish cached blob %s: %v", saved, err)
			}
		}
		desc.VerifyFile(t, saved)
		copyRegularFile(t, saved, target)
		desc.VerifyFile(t, target)
		return target
	}

	writeLink := func(path string, desc OCIDescriptor) {
		WriteText(t, path, desc.Digest)
	}

	var manifests []StagedManifest
	for _, img := range images {
		repoDir := filepath.Join(store, "repositories", filepath.FromSlash(img.Repository))
		indexPath := stage(img, "manifests", img.Index)
		var index struct {
			MediaType string          `json:"mediaType"`
			Manifests []OCIDescriptor `json:"manifests"`
		}
		index = ReadJSON[struct {
			MediaType string          `json:"mediaType"`
			Manifests []OCIDescriptor `json:"manifests"`
		}](t, indexPath)
		if index.MediaType != OCIIndexMediaType {
			t.Fatalf("%s index mediaType = %q, want %q", img.Repository, index.MediaType, OCIIndexMediaType)
		}
		var selected []OCIDescriptor
		for _, entry := range index.Manifests {
			if entry.Platform != nil && entry.Platform.OS == "linux" && entry.Platform.Architecture == "amd64" {
				selected = append(selected, entry)
			}
		}
		if len(selected) != 1 || selected[0].MediaType != OCIManifestMediaType {
			t.Fatalf("%s: expected 1 linux/amd64 OCI manifest, got %+v", img.Repository, selected)
		}
		child := selected[0]
		manifestPath := stage(img, "manifests", child)
		var manifest struct {
			MediaType string          `json:"mediaType"`
			Config    OCIDescriptor   `json:"config"`
			Layers    []OCIDescriptor `json:"layers"`
		}
		manifest = ReadJSON[struct {
			MediaType string          `json:"mediaType"`
			Config    OCIDescriptor   `json:"config"`
			Layers    []OCIDescriptor `json:"layers"`
		}](t, manifestPath)
		if manifest.MediaType != OCIManifestMediaType {
			t.Fatalf("%s child manifest mediaType = %q, want %q", img.Repository, manifest.MediaType, OCIManifestMediaType)
		}
		records := append([]OCIDescriptor{manifest.Config}, manifest.Layers...)
		for _, blob := range records {
			stage(img, "blobs", blob)
			writeLink(filepath.Join(repoDir, "_layers", "sha256", blob.Hex(), "link"), blob)
		}
		for _, desc := range []OCIDescriptor{img.Index, child} {
			writeLink(filepath.Join(repoDir, "_manifests", "revisions", "sha256", desc.Hex(), "link"), desc)
			manifests = append(manifests, StagedManifest{Repository: img.Repository, Descriptor: desc})
		}
		tagDir := filepath.Join(repoDir, "_manifests", "tags", img.Tag)
		writeLink(filepath.Join(tagDir, "current", "link"), img.Index)
		writeLink(filepath.Join(tagDir, "index", "sha256", img.Index.Hex(), "link"), img.Index)
	}
	return manifests
}

// RecordedOCIRequest captures one HTTP request received by FakeOCIRegistry.
type RecordedOCIRequest struct {
	Method string
	Path   string
	Query  string
	Header http.Header
}

type storedManifest struct {
	mediaType string
	digest    string
	body      []byte
}

// FakeOCIRegistry is an in-memory httptest.Server implementing OCI Distribution
// v2 manifest, blob, tag-list, and optional Basic/Bearer auth endpoints.
type FakeOCIRegistry struct {
	server *httptest.Server

	mu          sync.Mutex
	blobs       map[string][]byte
	manifests   map[string]map[string]storedManifest // repo -> ref (tag or digest) -> manifest
	tags        map[string]map[string]bool           // repo -> set of tags
	requests    []RecordedOCIRequest
	basicUser   string
	basicPass   string
	bearerToken string
	custom      http.HandlerFunc
}

// NewFakeOCIRegistry starts a local FakeOCIRegistry closed automatically via t.Cleanup.
func NewFakeOCIRegistry(t testing.TB) *FakeOCIRegistry {
	t.Helper()
	reg := &FakeOCIRegistry{
		blobs:     map[string][]byte{},
		manifests: map[string]map[string]storedManifest{},
		tags:      map[string]map[string]bool{},
	}
	reg.server = httptest.NewServer(http.HandlerFunc(reg.serveHTTP))
	t.Cleanup(reg.server.Close)
	return reg
}

// URL returns the base HTTP URL (e.g. "http://127.0.0.1:12345").
func (r *FakeOCIRegistry) URL() string { return r.server.URL }

// Host returns the "host:port" authority without scheme.
func (r *FakeOCIRegistry) Host() string {
	return strings.TrimPrefix(strings.TrimPrefix(r.server.URL, "http://"), "https://")
}

// SetAuth configures optional Basic and/or Bearer authentication on all endpoints.
// Empty strings disable that credential mechanism; if all are empty, anonymous access is allowed.
func (r *FakeOCIRegistry) SetAuth(basicUser, basicPass, bearerToken string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.basicUser = basicUser
	r.basicPass = basicPass
	r.bearerToken = bearerToken
}

// SetHandler installs an optional override handler called before built-in OCI routing.
// Pass nil to restore default routing.
func (r *FakeOCIRegistry) SetHandler(fn http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.custom = fn
}

// PutBlob stores a blob by SHA-256 digest and returns its OCIDescriptor.
func (r *FakeOCIRegistry) PutBlob(data []byte) OCIDescriptor {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := append([]byte(nil), data...)
	digest := "sha256:" + BytesSHA256(copied)
	r.blobs[digest] = copied
	return OCIDescriptor{Digest: digest, Size: int64(len(copied))}
}

// PutManifest stores a manifest under repo by digest (and by tag if tag != "")
// and returns its OCIDescriptor.
func (r *FakeOCIRegistry) PutManifest(repo, tag, mediaType string, data []byte) OCIDescriptor {
	r.mu.Lock()
	defer r.mu.Unlock()
	if mediaType == "" {
		mediaType = OCIManifestMediaType
	}
	copied := append([]byte(nil), data...)
	digest := "sha256:" + BytesSHA256(copied)
	entry := storedManifest{mediaType: mediaType, digest: digest, body: copied}
	if r.manifests[repo] == nil {
		r.manifests[repo] = map[string]storedManifest{}
	}
	r.manifests[repo][digest] = entry
	if tag != "" {
		r.manifests[repo][tag] = entry
		if r.tags[repo] == nil {
			r.tags[repo] = map[string]bool{}
		}
		r.tags[repo][tag] = true
	}
	return OCIDescriptor{MediaType: mediaType, Digest: digest, Size: int64(len(copied))}
}

// Requests returns a snapshot of all HTTP requests received so far.
func (r *FakeOCIRegistry) Requests() []RecordedOCIRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RecordedOCIRequest, len(r.requests))
	copy(out, r.requests)
	return out
}

func (r *FakeOCIRegistry) checkAuthLocked(req *http.Request) bool {
	if r.basicUser == "" && r.basicPass == "" && r.bearerToken == "" {
		return true
	}
	auth := req.Header.Get("Authorization")
	if r.bearerToken != "" && auth == "Bearer "+r.bearerToken {
		return true
	}
	if (r.basicUser != "" || r.basicPass != "") && strings.HasPrefix(auth, "Basic ") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "Basic "))
		if err == nil && string(raw) == r.basicUser+":"+r.basicPass {
			return true
		}
	}
	return false
}

func (r *FakeOCIRegistry) serveHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests = append(r.requests, RecordedOCIRequest{
		Method: req.Method,
		Path:   req.URL.Path,
		Query:  req.URL.RawQuery,
		Header: req.Header.Clone(),
	})
	custom := r.custom
	r.mu.Unlock()

	if custom != nil {
		custom(w, req)
		return
	}

	r.mu.Lock()
	authed := r.checkAuthLocked(req)
	r.mu.Unlock()
	if !authed {
		w.Header().Set("WWW-Authenticate", `Basic realm="fake-oci"`)
		http.Error(w, "unauthorized: authentication required", http.StatusUnauthorized)
		return
	}

	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	if req.URL.Path == "/v2/" || req.URL.Path == "/v2" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if !strings.HasPrefix(req.URL.Path, "/v2/") {
		http.NotFound(w, req)
		return
	}
	rest := strings.TrimPrefix(req.URL.Path, "/v2/")
	if repo, ok := strings.CutSuffix(rest, "/tags/list"); ok {
		r.handleTagsList(w, repo)
		return
	}
	if idx := strings.LastIndex(rest, "/manifests/"); idx > 0 {
		repo := rest[:idx]
		ref := rest[idx+len("/manifests/"):]
		r.handleManifest(w, req, repo, ref)
		return
	}
	if idx := strings.LastIndex(rest, "/blobs/"); idx > 0 {
		digest := rest[idx+len("/blobs/"):]
		r.handleBlob(w, req, digest)
		return
	}
	http.NotFound(w, req)
}

func (r *FakeOCIRegistry) handleTagsList(w http.ResponseWriter, repo string) {
	r.mu.Lock()
	tagSet, ok := r.tags[repo]
	var list []string
	for tag := range tagSet {
		list = append(list, tag)
	}
	r.mu.Unlock()
	if !ok {
		http.Error(w, fmt.Sprintf("unknown: repository %s not found", repo), http.StatusNotFound)
		return
	}
	slices.Sort(list)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": list})
}

func (r *FakeOCIRegistry) handleManifest(w http.ResponseWriter, req *http.Request, repo, ref string) {
	if req.Method == http.MethodPut {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		tag := ""
		if !strings.HasPrefix(ref, "sha256:") {
			tag = ref
		}
		desc := r.PutManifest(repo, tag, req.Header.Get("Content-Type"), body)
		w.Header().Set("Docker-Content-Digest", desc.Digest)
		w.WriteHeader(http.StatusCreated)
		return
	}
	r.mu.Lock()
	repoManifests := r.manifests[repo]
	entry, ok := repoManifests[ref]
	r.mu.Unlock()
	if !ok {
		http.Error(w, "manifest unknown", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", entry.mediaType)
	w.Header().Set("Docker-Content-Digest", entry.digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(entry.body)))
	w.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		_, _ = w.Write(entry.body)
	}
}

func (r *FakeOCIRegistry) handleBlob(w http.ResponseWriter, req *http.Request, digest string) {
	r.mu.Lock()
	body, ok := r.blobs[digest]
	r.mu.Unlock()
	if !ok {
		http.Error(w, "blob unknown", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
