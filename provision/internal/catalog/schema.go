package catalog

type CriticalFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   *int64 `json:"size,omitempty"`
}

type Agreement struct {
	ID         string            `json:"id"`
	Version    string            `json:"version"`
	URL        string            `json:"url"`
	Mechanisms map[string]string `json:"mechanisms"`
}

type Requirement struct {
	DiskBytes int64  `json:"disk_bytes"`
	Privilege string `json:"privilege"`
}

type DockerAptRepository struct {
	RepositoryURL      string            `json:"repository_url"`
	KeyURL             string            `json:"key_url"`
	KeySHA256          string            `json:"key_sha256"`
	PrimaryFingerprint string            `json:"primary_fingerprint"`
	Component          string            `json:"component"`
	Architecture       string            `json:"architecture"`
	Prerequisites      []string          `json:"prerequisites"`
	KeyringPath        string            `json:"keyring_path"`
	SourcePath         string            `json:"source_path"`
	Service            string            `json:"service"`
	Suites             map[string]string `json:"suites"`
}

type CommandProbe struct {
	Executable   string  `json:"executable"`
	Invocation   string  `json:"invocation"`
	Parser       string  `json:"parser"`
	ExpectedName *string `json:"expected_name"`
}

type NativeComponent struct {
	ID                 string   `json:"id"`
	Ownership          string   `json:"ownership"`
	RootUnit           string   `json:"root_unit"`
	ArtifactID         *string  `json:"artifact_id"`
	Destination        *string  `json:"destination"`
	IncludePaths       []string `json:"include_paths"`
	CriticalPaths      []string `json:"critical_paths"`
	Executable         *string  `json:"executable"`
	ManagerTarget      *string  `json:"manager_target"`
	ActivationRootUnit *string  `json:"activation_root_unit"`
	ActivationTarget   *string  `json:"activation_target"`
	DynamicLayout      string   `json:"dynamic_layout,omitempty"`
}
