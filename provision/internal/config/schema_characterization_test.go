package config

import "testing"

// A layer is checked key by key: one naming a single valid key passes, though a whole file needs
// more; an unknown key, a value of another type, another schema version or a string off its
// pattern fails.
func TestALayerIsCheckedKeyByKey(t *testing.T) {
	schema, err := LoadSchema()
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(map[string]Value{"cache.uv.path": StringValue("/uv")}, false); err != nil {
		t.Errorf("a partial layer: %v", err)
	}
	for _, bad := range []map[string]Value{
		{"cache.nope": StringValue("")},
		{"cache.offline": StringValue("true")},
		{"schema": {Kind: Integer, Number: 2}},
		{"schema": StringValue("1")},
		{"cache.ruff.max-age": StringValue("1w")},
	} {
		if err := schema.Validate(bad, false); err == nil {
			t.Errorf("validated %v", bad)
		}
	}
}

// Parse reads a person's spelling by the key's type: 1 and 0 as booleans, an integer as TOML
// spells it, and any text as a string.
func TestParseReadsASpellingByTheKeysType(t *testing.T) {
	schema, err := LoadSchema()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		key, text string
		want      Value
	}{
		{"cache.offline", "1", Value{Kind: Boolean, Boolean: true}},
		{"cache.offline", "0", Value{Kind: Boolean}},
		{"cache.offline", "false", Value{Kind: Boolean}},
		{"schema", "+1", Value{Kind: Integer, Number: 1}},
		{"cache.uv.path", "", StringValue("")},
	} {
		if got, err := schema.Parse(test.key, test.text); err != nil || got != test.want {
			t.Errorf("%s=%q: %#v %v", test.key, test.text, got, err)
		}
	}
	for _, bad := range [][2]string{{"schema", "1 # one"}, {"schema", "one"}, {"cache.offline", "on"}} {
		if _, err := schema.Parse(bad[0], bad[1]); err == nil {
			t.Errorf("parsed %s=%q", bad[0], bad[1])
		}
	}
}

// A key takes its own description, beneath a referenced definition too.
func TestAKeyTakesItsOwnDescription(t *testing.T) {
	schema, err := LoadSchema()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"schema":        "The configuration schema version.",
		"cache.uv.path": "An absolute directory; empty places the family beneath the cache root.",
	} {
		if key, ok := schema.Key(name); !ok || key.Description != want || key.Kind.String() == "" {
			t.Errorf("%s: %#v", name, key)
		}
	}
}
