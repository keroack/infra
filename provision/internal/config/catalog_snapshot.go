package config

import (
	"crypto/sha256"
	"encoding/hex"
)

// A CatalogSnapshot is one live Infra catalog's exact bytes and where they came
// from: the bytes a checkout materializes in its working tree (dirty bytes
// included, which is what passive activation loads) or the ones a consumer
// HEAD's gitlink records, read from the exact Infra commit's Git object. The
// identities travel with the bytes so a later pass can resolve catalog-scoped
// roots and overrides against the checkout that holds the catalog.
type CatalogSnapshot struct {
	// Holder is the checkout the catalog keeps alive: the worktree whose pin
	// reads it.
	Holder string
	// Source names where the bytes came from: a materialized file's path, or
	// "<commit>:provision/catalog.json" for a recorded one.
	Source string
	// Bytes are the catalog's exact bytes as its holder reads them.
	Bytes []byte
}

// Digest is the snapshot's full raw-byte SHA-256: the identity catalog-scoped
// state keys itself by, whose first 16 hex digits key container toolchains.
func (s CatalogSnapshot) Digest() string {
	sum := sha256.Sum256(s.Bytes)
	return hex.EncodeToString(sum[:])
}
