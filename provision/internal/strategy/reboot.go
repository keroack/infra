package strategy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

const (
	pendingRebootSchema   = 2
	maxPendingRebootBytes = 64 * 1024
)

type bootIdentity struct {
	Marker            string `json:"marker"`
	StartedAtUnixNano int64  `json:"started_at_unix_nano"`
	UptimeMillis      uint64 `json:"uptime_millis"`
}

type pendingRebootRecord struct {
	Schema        int               `json:"schema"`
	PackageID     string            `json:"package_id"`
	PlatformID    string            `json:"platform_id"`
	User          string            `json:"user"`
	Home          string            `json:"home"`
	CatalogSHA256 string            `json:"catalog_sha256"`
	Roots         map[string]string `json:"roots"`
	Boot          bootIdentity      `json:"boot"`
}

type rebootStatus uint8

const (
	rebootAbsent rebootStatus = iota
	rebootWaiting
	rebootSatisfied
)

func isWindowsNativePackage(pkg catalog.Package, platformID string) bool {
	return strings.HasPrefix(platformID, "windows-") && (pkg.Strategy == "package-manager" || pkg.Strategy == "vendor-application")
}

func (p *Production) pendingRebootPath(pkg catalog.Package) (string, error) {
	if pkg.ID == "" || filepath.Base(pkg.ID) != pkg.ID || !filepath.IsLocal(pkg.ID) {
		return "", fmt.Errorf("unsafe pending reboot package identity")
	}
	return filepath.Join(p.Layout.State, "pending-reboot", pkg.ID+".json"), nil
}

func (p *Production) rebootContext(pkg catalog.Package, platformID string, roots map[string]string) (pendingRebootRecord, error) {
	if p.CurrentUser == nil {
		return pendingRebootRecord{}, fmt.Errorf("pending reboot user identity unavailable")
	}
	user, err := p.CurrentUser()
	if err != nil || strings.TrimSpace(user) == "" {
		if err == nil {
			err = fmt.Errorf("current user is empty")
		}
		return pendingRebootRecord{}, fmt.Errorf("pending reboot user identity unavailable: %w", err)
	}
	catalogBody, err := json.Marshal(p.Catalog)
	if err != nil {
		return pendingRebootRecord{}, fmt.Errorf("pending reboot catalog identity unavailable: %w", err)
	}
	normalizedRoots := make(map[string]string, len(roots))
	for unit, root := range roots {
		unitPackage := catalog.Package{RootUnit: &unit}
		if base, err := p.Layout.packageRoot(p.Catalog, unitPackage, platformID, nil); err == nil && base == root {
			continue
		}
		normalizedRoots[unit] = root
	}
	return pendingRebootRecord{
		Schema: pendingRebootSchema, PackageID: pkg.ID, PlatformID: platformID,
		User: user, Home: p.Layout.Home,
		CatalogSHA256: sha256String(catalogBody), Roots: normalizedRoots,
	}, nil
}

func (p *Production) pendingReboot(pkg catalog.Package, platformID string, roots map[string]string) (rebootStatus, string, error) {
	path, err := p.pendingRebootPath(pkg)
	if err != nil {
		return rebootAbsent, "", err
	}
	body, err := readPendingRebootFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rebootAbsent, "", nil
	}
	if err != nil {
		return rebootAbsent, "", fmt.Errorf("pending reboot state is unreadable: %w", err)
	}
	var saved pendingRebootRecord
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&saved); err != nil {
		return rebootAbsent, "", fmt.Errorf("pending reboot state is malformed: %w", err)
	}
	if err := ensureJSONEnd(decoder); err != nil {
		return rebootAbsent, "", fmt.Errorf("pending reboot state is malformed: %w", err)
	}
	if err := validatePendingRebootRecord(saved); err != nil {
		return rebootAbsent, "", err
	}
	want, err := p.rebootContext(pkg, platformID, roots)
	if err != nil {
		return rebootAbsent, "", err
	}
	if saved.Schema != want.Schema || saved.PackageID != want.PackageID || saved.PlatformID != want.PlatformID ||
		saved.User != want.User || saved.Home != want.Home ||
		saved.CatalogSHA256 != want.CatalogSHA256 || !reflect.DeepEqual(saved.Roots, want.Roots) {
		return rebootAbsent, "", fmt.Errorf("pending reboot state does not match the current provisioning identity")
	}
	current, err := p.currentBoot()
	if err != nil {
		return rebootAbsent, "", fmt.Errorf("current boot identity unavailable: %w", err)
	}
	if err := validateBootIdentity(current); err != nil {
		return rebootAbsent, "", fmt.Errorf("current boot identity is invalid: %w", err)
	}
	digest := sha256String(body)
	if current.Marker == saved.Boot.Marker || current.StartedAtUnixNano <= saved.Boot.StartedAtUnixNano {
		return rebootWaiting, digest, nil
	}
	return rebootSatisfied, digest, nil
}

func (p *Production) writePendingReboot(pkg catalog.Package, platformID string, roots map[string]string) (string, error) {
	record, err := p.rebootContext(pkg, platformID, roots)
	if err != nil {
		return "", err
	}
	record.Boot, err = p.currentBoot()
	if err != nil {
		return "", fmt.Errorf("current boot identity unavailable: %w", err)
	}
	if err := validateBootIdentity(record.Boot); err != nil {
		return "", fmt.Errorf("current boot identity is invalid: %w", err)
	}
	body, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	body = append(body, '\n')
	path, err := p.pendingRebootPath(pkg)
	if err != nil {
		return "", err
	}
	if err := requirePhysicalDirectory(filepath.Dir(path), true); err != nil {
		return "", err
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name := filepath.Base(path)
	before, err := snapshotDirectFile(root, name)
	if err != nil {
		return "", err
	}
	if before.info != nil {
		return "", fmt.Errorf("pending reboot state already exists")
	}
	digest := sha256String(body)
	if err := replaceDirectFile(root, name, io.NopCloser(bytes.NewReader(body)), digest, maxPendingRebootBytes, 0o600, before); err != nil {
		return "", err
	}
	return digest, nil
}

func (p *Production) removePendingReboot(pkg catalog.Package, expectedDigest string) error {
	path, err := p.pendingRebootPath(pkg)
	if err != nil {
		return err
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	file, err := directFile(root, name)
	if err != nil {
		return err
	}
	digest, digestErr := directDigest(file)
	closeErr := file.Close()
	if digestErr != nil {
		return digestErr
	}
	if closeErr != nil {
		return closeErr
	}
	if digest != expectedDigest {
		return fmt.Errorf("pending reboot state changed before removal")
	}
	return root.Remove(name)
}

func validatePendingRebootRecord(record pendingRebootRecord) error {
	if record.Schema != pendingRebootSchema || record.PackageID == "" || record.PlatformID == "" ||
		record.User == "" || record.Home == "" || len(record.CatalogSHA256) != sha256.Size*2 || record.Roots == nil {
		return fmt.Errorf("pending reboot state is malformed")
	}
	if _, err := hex.DecodeString(record.CatalogSHA256); err != nil {
		return fmt.Errorf("pending reboot state is malformed")
	}
	if err := validateBootIdentity(record.Boot); err != nil {
		return fmt.Errorf("pending reboot state is malformed: %w", err)
	}
	return nil
}

func validateBootIdentity(identity bootIdentity) error {
	if identity.Marker == "" || identity.StartedAtUnixNano <= 0 {
		return fmt.Errorf("boot identity fields are incomplete")
	}
	return nil
}

func (p *Production) currentBoot() (bootIdentity, error) {
	if p.CurrentBoot == nil {
		return bootIdentity{}, fmt.Errorf("boot identity source is unavailable")
	}
	return p.CurrentBoot()
}

func readPendingRebootFile(path string) ([]byte, error) {
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxPendingRebootBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxPendingRebootBytes {
		return nil, fmt.Errorf("pending reboot state exceeds size limit")
	}
	return body, nil
}

func ensureJSONEnd(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("trailing JSON value")
		}
		return err
	}
	return nil
}

func sha256String(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
