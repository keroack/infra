package config

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed schema.json
var schemaJSON []byte

//go:embed defaults.toml
var defaultsTOML string

// schemaURL names the schema to its compiler, which resolves each key's subschema in it.
const schemaURL = "keroack:configuration/schema.json"

// node is what indexing the schema's keys reads of it: its objects' properties, through $ref to
// $defs, down to each key's type and description; jsonschema/v6 validates the values.
type node struct {
	Ref         string           `json:"$ref"`
	Type        string           `json:"type"`
	Const       *int64           `json:"const"`
	Description string           `json:"description"`
	Properties  map[string]*node `json:"properties"`
	Defs        map[string]*node `json:"$defs"`
}

type Key struct {
	Name        string
	Kind        Kind
	Description string
	schema      *jsonschema.Schema
}

type Schema struct {
	keys map[string]Key
	root *jsonschema.Schema
}

func SchemaJSON() []byte { return schemaJSON }

func DefaultsTOML() string { return defaultsTOML }

// LoadSchema indexes each key of the schema with its own compiled subschema, so a layer holding
// any of the keys validates key by key.
func LoadSchema() (*Schema, error) {
	var root node
	if err := json.Unmarshal(schemaJSON, &root); err != nil {
		return nil, fmt.Errorf("configuration schema: %w", err)
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
	if err != nil {
		return nil, fmt.Errorf("configuration schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(schemaURL, document); err != nil {
		return nil, fmt.Errorf("configuration schema: %w", err)
	}
	schema := &Schema{keys: map[string]Key{}}
	if schema.root, err = compiler.Compile(schemaURL); err != nil {
		return nil, fmt.Errorf("configuration schema: %w", err)
	}
	return schema, schema.walk(compiler, &root, root.Defs, "", "#")
}

// Assembled checks the configuration every key's value assembles against the whole schema,
// whose constraints above a key no key's own subschema holds.
func (s *Schema) Assembled(values map[string]Value) error {
	document := map[string]any{}
	for name, value := range values {
		object, path := document, strings.Split(name, ".")
		for _, parent := range path[:len(path)-1] {
			if _, ok := object[parent]; !ok {
				object[parent] = map[string]any{}
			}
			object = object[parent].(map[string]any)
		}
		object[path[len(path)-1]] = value.JSON()
	}
	if err := s.root.Validate(document); err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	return nil
}

func (s *Schema) walk(compiler *jsonschema.Compiler, n *node, defs map[string]*node, prefix, pointer string) error {
	description := n.Description
	if n.Ref != "" {
		name, _ := strings.CutPrefix(n.Ref, "#/$defs/")
		if n, pointer = defs[name], "#/$defs/"+name; n == nil {
			return fmt.Errorf("configuration schema: unknown reference %s", pointer)
		}
	}
	if n.Properties != nil {
		for name, child := range n.Properties {
			key := name
			if prefix != "" {
				key = prefix + "." + name
			}
			if err := s.walk(compiler, child, defs, key, pointer+"/properties/"+name); err != nil {
				return err
			}
		}
		return nil
	}
	compiled, err := compiler.Compile(schemaURL + pointer)
	if err != nil {
		return fmt.Errorf("configuration schema: %s: %w", prefix, err)
	}
	key := Key{Name: prefix, Description: cmp.Or(description, n.Description), schema: compiled}
	switch {
	case n.Const != nil, n.Type == "integer":
		key.Kind = Integer
	case n.Type == "string":
		key.Kind = String
	case n.Type == "boolean":
		key.Kind = Boolean
	default:
		return fmt.Errorf("configuration schema: %s has an unsupported type %q", prefix, n.Type)
	}
	s.keys[prefix] = key
	return nil
}

func (s *Schema) Keys() []string {
	names := make([]string, 0, len(s.keys))
	for name := range s.keys {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s *Schema) Key(name string) (Key, bool) {
	key, ok := s.keys[name]
	return key, ok
}

func (s *Schema) Check(name string, value Value) error {
	key, ok := s.keys[name]
	if !ok {
		return fmt.Errorf("unknown configuration key: %s", name)
	}
	if err := key.schema.Validate(value.JSON()); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Parse reads a value as a person or an environment variable spells it, by the key's type.
func (s *Schema) Parse(name, text string) (Value, error) {
	key, ok := s.keys[name]
	if !ok {
		return Value{}, fmt.Errorf("unknown configuration key: %s", name)
	}
	var value Value
	switch key.Kind {
	case Boolean:
		switch text {
		case "true", "1":
			value = Value{Kind: Boolean, Boolean: true}
		case "false", "0":
			value = Value{Kind: Boolean}
		default:
			return Value{}, fmt.Errorf("%s must be true or false", name)
		}
	case Integer:
		parsed, used, err := parseValue(text)
		if err != nil || used != len(text) || parsed.Kind != Integer {
			return Value{}, fmt.Errorf("%s must be an integer", name)
		}
		value = parsed
	case String:
		value = StringValue(text)
	}
	return value, s.Check(name, value)
}

// Validate checks every key of one layer and that a file names its schema.
func (s *Schema) Validate(values map[string]Value, file bool) error {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := s.Check(name, values[name]); err != nil {
			return err
		}
	}
	if _, ok := values["schema"]; file && !ok {
		return fmt.Errorf("a configuration file must declare schema = 1")
	}
	return nil
}
