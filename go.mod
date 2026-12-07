module github.com/keroack/infra

go 1.27.3

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	github.com/ulikunitz/xz v0.5.17
	go.yaml.in/yaml/v3 v3.0.6
	// v0.49.0 removes LandlockRulesetAttr.Access_fs used by Linux confinement.
	// Upgrade when upstream restores it or the confinement caller is migrated and validated.
	golang.org/x/sys v0.48.0
)

require golang.org/x/text v0.43.0 // indirect
