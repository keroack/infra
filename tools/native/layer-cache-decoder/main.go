package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/containerd/containerd/v2/core/images"
	"github.com/docker/cli/cli/config"
	"github.com/moby/buildkit/util/imageutil"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

var version = "unstamped"
var refused = errors.New("layer cache decoder refused input")
var canonicalDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	data, err := io.ReadAll(os.Stdin)
	if err == nil {
		switch {
		case len(os.Args) == 3 && os.Args[1] == "auth":
			var header string
			header, err = auth(data, os.Args[2])
			if err == nil {
				_, err = fmt.Fprintf(os.Stdout, "header = \"Authorization: Basic %s\"\n", header)
			}
		case len(os.Args) == 2 && os.Args[1] == "envelope":
			err = envelope(data)
		default:
			err = refused
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, refused)
		os.Exit(1)
	}
}

// controls preserves original key occurrences for fields that affect admission.
func controls(raw []byte, names ...string) (map[string]json.RawMessage, error) {
	result := make(map[string]json.RawMessage)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, refused
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, refused
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, refused
		}
		for _, name := range names {
			if !strings.EqualFold(key, name) {
				continue
			}
			if key != name || result[name] != nil {
				return nil, refused
			}
			result[name] = value
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, refused
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, refused
	}
	return result, nil
}

// mapEntry compares exact authority keys. Docker's map keys are not struct fields.
func mapEntry(raw json.RawMessage, authority string) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, refused
	}
	var entry json.RawMessage
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, refused
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, refused
		}
		if token == authority {
			if entry != nil {
				return nil, refused
			}
			entry = value
		}
	}
	return entry, nil
}

func auth(data []byte, authority string) (string, error) {
	cfg, err := config.LoadFromReader(bytes.NewReader(data))
	if err != nil {
		return "", refused
	}
	root, err := controls(data, "auths", "credsStore", "credHelpers")
	if err != nil {
		return "", refused
	}
	store := cfg.CredentialsStore
	if raw := root["credsStore"]; raw != nil && !isString(raw) {
		return "", refused
	}
	if raw := root["credHelpers"]; raw != nil {
		if _, err := mapEntry(raw, authority); err != nil {
			return "", refused
		}
		var helpers map[string]json.RawMessage
		if err := json.Unmarshal(raw, &helpers); err != nil {
			return "", refused
		}
		for _, value := range helpers {
			if !isString(value) {
				return "", refused
			}
		}
		if helper, exists := cfg.CredentialHelpers[authority]; exists {
			store = helper
		}
	}
	entry, err := mapEntry(root["auths"], authority)
	if err != nil || store != "" {
		return "", refused
	}
	fields, err := controls(entry, "auth", "username", "password", "serveraddress", "identitytoken", "registrytoken")
	if err != nil {
		return "", refused
	}
	for _, raw := range fields {
		if !isString(raw) {
			return "", refused
		}
	}
	var encoded string
	if err := json.Unmarshal(fields["auth"], &encoded); err != nil {
		return "", refused
	}
	wire, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || !utf8.Valid(wire) || base64.StdEncoding.EncodeToString(wire) != encoded ||
		bytes.ContainsFunc(wire, func(r rune) bool { return r < 32 || r == 127 }) {
		return "", refused
	}
	user, password, ok := strings.Cut(string(wire), ":")
	native := cfg.AuthConfigs[authority]
	if !ok || user == "" || password == "" || native.Username != user || native.Password != password ||
		native.IdentityToken != "" || native.RegistryToken != "" {
		return "", refused
	}
	return encoded, nil
}

func isString(raw json.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '"'
}

func envelope(data []byte) error {
	media, err := imageutil.DetectManifestBlobMediaType(data)
	if err != nil {
		return refused
	}
	root, err := controls(data, "schemaVersion", "mediaType", "config", "layers", "manifests")
	if err != nil {
		return refused
	}
	switch media {
	case images.MediaTypeDockerSchema2Manifest, oci.MediaTypeImageManifest:
		var manifest oci.Manifest
		if err := json.Unmarshal(data, &manifest); err != nil || manifest.SchemaVersion != 2 ||
			root["manifests"] != nil || !descriptor(root["config"], manifest.Config) ||
			!descriptors(root["layers"], manifest.Layers) {
			return refused
		}
	case images.MediaTypeDockerSchema2ManifestList, oci.MediaTypeImageIndex:
		var index oci.Index
		if err := json.Unmarshal(data, &index); err != nil || index.SchemaVersion != 2 ||
			root["config"] != nil || root["layers"] != nil || len(index.Manifests) == 0 ||
			!descriptors(root["manifests"], index.Manifests) {
			return refused
		}
	default:
		return refused
	}
	return nil
}

func descriptors(raw json.RawMessage, native []oci.Descriptor) bool {
	var fields []json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil || len(fields) != len(native) {
		return false
	}
	for i, field := range fields {
		if !descriptor(field, native[i]) {
			return false
		}
	}
	return true
}

func descriptor(raw json.RawMessage, native oci.Descriptor) bool {
	fields, err := controls(raw, "mediaType", "size", "digest")
	return err == nil && isString(fields["mediaType"]) && native.MediaType != "" &&
		fields["size"] != nil && !bytes.Equal(fields["size"], []byte("null")) &&
		native.Size >= 0 && isString(fields["digest"]) && canonicalDigest.MatchString(native.Digest.String())
}
