package strategy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func directExecutableName(pkg catalog.Package, artifact catalog.Artifact, platformID string) (string, error) {
	name := pkg.ID
	if strings.HasPrefix(platformID, "windows-") {
		name += ".exe"
	}
	if artifact.InstalledExecutable != nil {
		name = filepath.FromSlash(*artifact.InstalledExecutable)
	}
	if !filepath.IsLocal(name) || name == "." || name == "receipt" {
		return "", fmt.Errorf("unsafe executable name: %q", name)
	}
	return name, nil
}

func physicalDirectory(path string, create bool) (*os.Root, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) && create {
		parent, err := physicalDirectory(filepath.Dir(path), true)
		if err != nil {
			return nil, err
		}
		defer parent.Close()
		name := filepath.Base(path)
		if err := parent.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, err = parent.Lstat(name)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("unsafe executable directory: %s", path)
		}
		opened, err := parent.OpenRoot(name)
		if err != nil {
			return nil, err
		}
		actual, err := opened.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			opened.Close()
			return nil, fmt.Errorf("executable directory changed: %s", path)
		}
		return opened, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("unsafe executable directory: %s", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, fmt.Errorf("executable directory changed: %s", path)
	}
	return root, nil
}

func requirePhysicalDirectory(path string, create bool) error {
	root, err := physicalDirectory(path, create)
	if err != nil {
		return err
	}
	return root.Close()
}

func directDirectory(root *os.Root, path string, create bool) (*os.Root, error) {
	if !filepath.IsLocal(path) {
		return nil, fmt.Errorf("unsafe executable directory: %s", path)
	}
	current, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	if path == "." {
		return current, nil
	}
	for _, part := range strings.Split(filepath.Clean(path), string(filepath.Separator)) {
		info, err := current.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) && create {
			if err = current.Mkdir(part, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				current.Close()
				return nil, err
			}
			info, err = current.Lstat(part)
		}
		if err != nil {
			current.Close()
			return nil, err
		}
		if !info.IsDir() {
			current.Close()
			return nil, fmt.Errorf("unsafe executable directory: %s", part)
		}
		next, err := current.OpenRoot(part)
		after, afterErr := current.Lstat(part)
		current.Close()
		if err != nil {
			return nil, err
		}
		actual, err := next.Stat(".")
		if err != nil || afterErr != nil || !after.IsDir() || !os.SameFile(info, actual) || !os.SameFile(info, after) {
			next.Close()
			return nil, fmt.Errorf("executable directory changed: %s", part)
		}
		current = next
	}
	return current, nil
}

func (p *Production) openDirectRoot(pkg catalog.Package, roots map[string]string, path string, create bool) (*os.Root, error) {
	authority := p.Layout.Packages
	if pkg.RootUnit == nil {
		authority = p.Layout.State
	} else if override := roots[*pkg.RootUnit]; override != "" {
		authority = override
	}
	relative, err := filepath.Rel(authority, path)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, fmt.Errorf("executable root is outside its install authority")
	}
	base, err := physicalDirectory(authority, create)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	return directDirectory(base, relative, create)
}

func directFile(root *os.Root, name string) (*os.File, error) {
	parent, err := directDirectory(root, filepath.Dir(name), false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	name = filepath.Base(name)
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("unsafe executable file: %s", name)
	}
	file, err := parent.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	current, currentErr := parent.Lstat(name)
	if err != nil || currentErr != nil || !current.Mode().IsRegular() || !os.SameFile(info, opened) || !os.SameFile(opened, current) {
		file.Close()
		return nil, fmt.Errorf("executable file changed: %s", name)
	}
	return file, nil
}

func directDigest(file *os.File) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func directReceipt(root *os.Root, expected string) (bool, error) {
	file, err := directFile(root, "receipt")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 66))
	return string(body) == expected+"\n", err
}

func (p *Production) probeDirectExecutable(pkg catalog.Package, platformID string, roots map[string]string, path string) engine.ProbeResult {
	result := engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked}
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		result.Detail = err.Error()
		return result
	}
	name, err := directExecutableName(pkg, artifact, platformID)
	if err != nil {
		result.Detail = err.Error()
		return result
	}
	root, err := p.openDirectRoot(pkg, roots, path, false)
	if errors.Is(err, fs.ErrNotExist) {
		result.State, result.Detail = engine.ProbeAbsent, "absent"
		return result
	}
	if err != nil {
		result.Detail = err.Error()
		return result
	}
	defer root.Close()
	receipt, err := directReceipt(root, artifact.SHA256)
	if err != nil {
		result.Detail = err.Error()
		return result
	}
	file, err := directFile(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		if _, receiptErr := root.Lstat("receipt"); receiptErr == nil && !receipt {
			result.Detail = "unowned receipt without a verified executable"
			return result
		}
		result.State, result.Detail = engine.ProbeAbsent, "executable absent"
		return result
	}
	if err != nil {
		result.Detail = err.Error()
		return result
	}
	defer file.Close()
	digest, err := directDigest(file)
	if err != nil {
		result.Detail = err.Error()
		return result
	}
	if digest != artifact.SHA256 {
		result.Detail = "unowned executable; checksum and receipt do not match the pin"
		if receipt {
			result.State, result.Detail = engine.ProbeMismatch, "executable checksum mismatch"
		}
		return result
	}
	result.State = engine.ProbeMismatch
	if !receipt {
		result.Detail = "receipt mismatch"
		return result
	}
	if err := directExecutableAccess(filepath.Join(path, name)); err != nil {
		result.Detail = fmt.Sprintf("executable permission/access check failed: %v", err)
		if !errors.Is(err, syscall.EACCES) {
			result.State = engine.ProbeBlocked
		}
		return result
	}
	if pkg.ID == "direnv" {
		if err := p.verifyDirenvVersion(file, artifact, packageVersion(pkg, platformID)); err != nil {
			result.Detail = err.Error()
			return result
		}
	}
	result.State, result.Detail = engine.ProbeReady, "checksum, receipt and executable verified"
	return result
}

func (p *Production) verifyDirenvVersion(file *os.File, artifact catalog.Artifact, version string) error {
	// Execute a private verified copy so replacement of the installed pathname
	// cannot turn the version check into execution of different bytes.
	temp, err := os.MkdirTemp("", "keroack-direnv-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	name := "direnv"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(temp, name)
	copyFile, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	_, err = file.Seek(0, io.SeekStart)
	hash := sha256.New()
	if err == nil {
		_, err = io.Copy(io.MultiWriter(copyFile, hash), file)
	}
	closeErr := copyFile.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return fmt.Errorf("direnv executable changed during verification")
	}
	run := p.RunProbe
	if run == nil {
		run = boundedProbe
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := run(ctx, path, []string{"version"})
	if err != nil || result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != version {
		return fmt.Errorf("direnv version probe failed (expected %s)", version)
	}
	return nil
}

type probeOutput struct{ buffer bytes.Buffer }

func (output *probeOutput) Write(body []byte) (int, error) {
	size := len(body)
	if remaining := 4096 - output.buffer.Len(); remaining > 0 {
		output.buffer.Write(body[:min(remaining, size)])
	}
	return size, nil
}

func boundedProbe(ctx context.Context, name string, args []string) (CommandResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	var stdout, stderr probeOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	result := CommandResult{Stdout: stdout.buffer.String(), Stderr: stderr.buffer.String()}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	return result, err
}

type directSnapshot struct {
	info os.FileInfo
	hash string
}

func snapshotDirectFile(root *os.Root, name string) (directSnapshot, error) {
	file, err := directFile(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return directSnapshot{}, nil
	}
	if err != nil {
		return directSnapshot{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return directSnapshot{}, err
	}
	hash, err := directDigest(file)
	return directSnapshot{info: info, hash: hash}, err
}

func unchangedDirectFile(root *os.Root, name string, before directSnapshot) error {
	now, err := snapshotDirectFile(root, name)
	if err != nil {
		return err
	}
	if before.info == nil && now.info == nil {
		return nil
	}
	if before.info == nil || now.info == nil || !os.SameFile(before.info, now.info) || before.hash != now.hash || before.info.Mode() != now.info.Mode() {
		return fmt.Errorf("executable destination changed: %s", name)
	}
	return nil
}

func (p *Production) installVerifiedExecutable(pkg catalog.Package, artifact catalog.Artifact, platformID string, roots map[string]string, path string) error {
	probe := p.probeDirectExecutable(pkg, platformID, roots, path)
	if probe.State == engine.ProbeBlocked {
		return fmt.Errorf("%s", probe.Detail)
	}
	name, err := directExecutableName(pkg, artifact, platformID)
	if err != nil {
		return err
	}
	root, err := p.openDirectRoot(pkg, roots, path, true)
	if err != nil {
		return err
	}
	defer root.Close()
	parent, err := directDirectory(root, filepath.Dir(name), true)
	if err != nil {
		return err
	}
	parent.Close()
	before, err := snapshotDirectFile(root, name)
	if err != nil {
		return err
	}
	receiptBefore, err := snapshotDirectFile(root, "receipt")
	if err != nil {
		return err
	}
	receipt, err := directReceipt(root, artifact.SHA256)
	if err != nil {
		return err
	}
	if before.hash != artifact.SHA256 && !receipt && (before.info != nil || receiptBefore.info != nil) {
		return fmt.Errorf("unowned executable or receipt; preserving existing bytes")
	}
	if before.hash == artifact.SHA256 {
		if accessErr := directExecutableAccess(filepath.Join(path, name)); accessErr != nil {
			if !errors.Is(accessErr, syscall.EACCES) {
				return fmt.Errorf("executable access verification failed: %w", accessErr)
			}
			file, err := directFile(root, name)
			if err != nil {
				return err
			}
			if err := replaceDirectFile(root, name, file, artifact.SHA256, maxArchiveBytes, 0o755, before); err != nil {
				return err
			}
		}
	} else {
		response, err := p.HTTP.Get(artifact.URL)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("download returned HTTP %d", response.StatusCode)
		}
		limit := artifactDownloadLimit(artifact)
		if response.ContentLength > limit {
			return fmt.Errorf("download exceeds artifact size limit")
		}
		if err := replaceDirectFile(root, name, response.Body, artifact.SHA256, limit, 0o755, before); err != nil {
			return err
		}
	}
	installed, err := snapshotDirectFile(root, name)
	if err != nil {
		return err
	}
	if installed.hash != artifact.SHA256 {
		return fmt.Errorf("executable changed before receipt publication")
	}
	body := artifact.SHA256 + "\n"
	sum := sha256.Sum256([]byte(body))
	return replaceDirectFile(root, "receipt", io.NopCloser(strings.NewReader(body)), hex.EncodeToString(sum[:]), int64(len(body)), 0o644, receiptBefore)
}

func replaceDirectFile(root *os.Root, name string, source io.ReadCloser, expected string, limit int64, mode os.FileMode, before directSnapshot) error {
	defer source.Close()
	if limit <= 0 {
		return fmt.Errorf("invalid download size limit")
	}
	parent, err := directDirectory(root, filepath.Dir(name), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	name = filepath.Base(name)
	staged := ".keroack-download-" + rand.Text()
	file, err := parent.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer parent.Remove(staged)
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(source, limit+1))
	source.Close()
	if err == nil && written > limit {
		err = fmt.Errorf("download exceeds artifact size limit")
	}
	if err == nil && hex.EncodeToString(hash.Sum(nil)) != expected {
		err = fmt.Errorf("download checksum mismatch")
	}
	if err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := unchangedDirectFile(parent, name, before); err != nil {
		return err
	}
	if before.info == nil {
		return archiveRenameNoReplace(parent, staged, name)
	}
	return parent.Rename(staged, name)
}

// fileDigests hashes each file at most once in one environment run: a later check of the same
// file, unchanged in size and modification time, takes the digest of the first.
type fileDigests struct {
	mu      sync.Mutex
	entries []fileDigest
}

type fileDigest struct {
	info   os.FileInfo
	digest func() (string, error)
}

func (p *Production) digest(file *os.File) (string, error) {
	if p.digests == nil {
		return directDigest(file)
	}
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	p.digests.mu.Lock()
	i := slices.IndexFunc(p.digests.entries, func(entry fileDigest) bool {
		return os.SameFile(entry.info, info) && entry.info.Size() == info.Size() && entry.info.ModTime().Equal(info.ModTime())
	})
	if i < 0 {
		i = len(p.digests.entries)
		p.digests.entries = append(p.digests.entries, fileDigest{info, sync.OnceValues(func() (string, error) { return directDigest(file) })})
	}
	digest := p.digests.entries[i].digest
	p.digests.mu.Unlock()
	return digest()
}
