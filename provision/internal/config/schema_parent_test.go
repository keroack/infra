package config

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

// A schema's constraint above a key, such as an allOf over its object, holds the configuration
// its layers assemble, which no key's own subschema sees.
func TestHeavyAParentConstraintHoldsTheAssembledConfiguration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("foreign lexical rendering requires a non-Windows process")
	}
	defer func(saved []byte) { schemaJSON = saved }(schemaJSON)
	schemaJSON = bytes.Replace(schemaJSON, []byte(`"required": ["schema"],`), []byte(`"required": ["schema"], "allOf": [{"properties": {"schema": {"const": 2}}}],`), 1)
	facts := Facts{Platform: "windows-arm64", LocalAppData: `C:/local/`, ProgramData: `\\server\machine`}
	if _, err := Load(facts, nil); err == nil || !strings.Contains(err.Error(), "allOf") {
		t.Errorf("a configuration against its schema's parent constraint loaded: %v", err)
	}
}
