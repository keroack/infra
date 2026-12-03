package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

type publicationAuthority struct {
	Schema      int                     `json:"schema"`
	Package     string                  `json:"package"`
	Platform    string                  `json:"platform"`
	Catalog     string                  `json:"catalog,omitempty"`
	Version     string                  `json:"version,omitempty"`
	Token       string                  `json:"token"`
	Roots       []replacementRoot       `json:"roots"`
	Target      PublisherTarget         `json:"target"`
	Publication *replacementPublication `json:"publication"`
}

func publicationContextChanged(original *replacementPublication) error {
	paths := []string{}
	for _, file := range original.Files {
		paths = append(paths, file.Path)
	}
	return fmt.Errorf("publication context changed from %s; preserving prior publication targets and pending transaction; retry in that publisher/profile/GitHub event-file context or explicitly resolve the preserved transaction", strings.Join(paths, ", "))
}

func samePublicationFiles(left, right []fileMutation) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i].path != right[i].path || !sameFileState(left[i].before, right[i].before) || !bytes.Equal(left[i].after, right[i].after) || left[i].mode != right[i].mode {
			return false
		}
	}
	return true
}

func (p *Production) validatePreparedPublication(transaction *managedReplacement, request PublicationRequest, rootFiles, files []fileMutation, registry []registryMutation) error {
	if request.Owner != transaction.Package {
		return fmt.Errorf("publication package authority mismatch")
	}
	roots := map[string]string{}
	for _, root := range transaction.Roots {
		roots[root.Unit] = root.Active
	}
	identity := PublicationIdentity{Catalog: transaction.Catalog, Platform: transaction.Platform, Version: transaction.Version, Roots: roots}
	if !reflect.DeepEqual(request.Identity, identity) {
		return fmt.Errorf("publication payload identity mismatch")
	}
	pkg, ok := p.Catalog.Packages[transaction.Package]
	if !ok {
		return fmt.Errorf("unknown publication package")
	}
	wantRoots, _, err := p.prepareRootBases(pkg, transaction.Platform, roots)
	if err != nil {
		return err
	}
	if len(rootFiles) == 0 {
		wantRoots = nil
	}
	if !samePublicationFiles(rootFiles, wantRoots) {
		return fmt.Errorf("publication root-base authority mismatch")
	}
	wantFiles, wantRegistry, err := p.Publisher.prepareReversiblePublication(request)
	if err != nil {
		return err
	}
	wantFiles = append(wantFiles, wantRoots...)
	if !samePublicationFiles(files, wantFiles) || len(registry) != len(wantRegistry) {
		return fmt.Errorf("publication mutations do not match publisher authority")
	}
	for i := range registry {
		if registry[i].name != wantRegistry[i].name || registry[i].before != wantRegistry[i].before || registry[i].after != wantRegistry[i].after {
			return fmt.Errorf("publication registry authority mismatch")
		}
	}
	return nil
}

func (p *Production) publicationAuthorityPath(transaction *managedReplacement) string {
	return filepath.Join(p.Layout.State, "publication-authority", transaction.Platform+"-"+transaction.Package+"-"+transaction.Token+".json")
}

func (p *Production) publicationAuthority(transaction *managedReplacement, publication *replacementPublication) publicationAuthority {
	roots := append([]replacementRoot{}, transaction.Roots...)
	for i := range roots {
		roots[i].Rollback = ""
	}
	target := p.Publisher.Target
	if publication != nil && publication.RunnerFiles != nil {
		target = PublisherRunnerFiles
	}
	return publicationAuthority{Schema: transaction.Schema, Package: transaction.Package, Platform: transaction.Platform, Catalog: transaction.Catalog, Version: transaction.Version, Token: transaction.Token, Roots: roots, Target: target, Publication: publication}
}

func (p *Production) writePublicationAuthority(transaction *managedReplacement, publication *replacementPublication) error {
	path := p.publicationAuthorityPath(transaction)
	if err := requirePhysicalDirectory(filepath.Dir(path), true); err != nil {
		return err
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer root.Close()
	body, err := json.Marshal(p.publicationAuthority(transaction, publication))
	if err != nil || len(body) > maxPublicationJournalBytes {
		return fmt.Errorf("invalid publication authority size")
	}
	file, err := root.OpenFile(filepath.Base(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("publication authority must be new: %w", err)
	}
	_, writeErr := file.Write(append(body, '\n'))
	syncErr := file.Sync()
	return errors.Join(writeErr, syncErr, file.Close())
}

func (p *Production) validatePublicationAuthority(transaction *managedReplacement) error {
	var authority publicationAuthority
	err := readManagedJSON(p.publicationAuthorityPath(transaction), &authority, maxPublicationJournalBytes)
	if errors.Is(err, fs.ErrNotExist) && transaction.Publication == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("publication recovery authority unavailable; preserving transaction: %w", err)
	}
	if authority.Target != p.Publisher.Target && authority.Publication != nil && authority.Publication.RunnerFiles == nil {
		return publicationContextChanged(authority.Publication)
	}
	publication := transaction.Publication
	if publication == nil && transaction.Phase == "swapping" {
		publication = authority.Publication
	}
	if !reflect.DeepEqual(authority, p.publicationAuthority(transaction, publication)) || publication == nil {
		return fmt.Errorf("publication recovery authority mismatch; preserving transaction")
	}
	if err := validateReplacementPublication(publication); err != nil {
		return err
	}
	rootPath, err := p.rootBasesPath(transaction.Platform)
	if err != nil {
		return err
	}
	allowed := map[string]bool{rootPath: true}
	switch authority.Target {
	case PublisherRunnerFiles:
		if publication.RunnerFiles == nil {
			return fmt.Errorf("runner publication intent is missing")
		}
	case PublisherGitHub:
		for _, name := range actionsChannels {
			allowed[os.Getenv(name)] = true
		}
	case PublisherUser:
		ownershipPath, err := p.Publisher.publicationOwnershipPath(transaction.Package)
		if err != nil {
			return err
		}
		allowed[ownershipPath] = true
		for _, profile := range p.Publisher.Layout.Profiles {
			allowed[profile.Path] = true
		}
	}
	for _, file := range publication.Files {
		if !allowed[file.Path] {
			return publicationContextChanged(publication)
		}
	}
	transaction.Publication = publication
	return nil
}

func (p *Production) removePublicationAuthority(transaction *managedReplacement) error {
	path := p.publicationAuthorityPath(transaction)
	state, err := readBoundedFileState(path, maxPublicationJournalBytes)
	if err != nil || !state.exists {
		return err
	}
	body, err := json.Marshal(p.publicationAuthority(transaction, transaction.Publication))
	if err != nil || !bytes.Equal(bytes.TrimSpace(state.data), body) {
		return fmt.Errorf("publication authority changed; preserving record")
	}
	current, err := readBoundedFileState(path, maxPublicationJournalBytes)
	if err != nil || !sameFileState(state, current) {
		return fmt.Errorf("publication authority changed before removal")
	}
	return os.Remove(path)
}
