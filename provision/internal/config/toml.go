package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// The configuration is a TOML subset: tables of bare keys whose values are strings,
// integers or booleans. Anything else fails, rather than being read the wrong way. Edits
// replace or add one line and keep every other line, comments included.

type Kind int

const (
	String Kind = iota
	Integer
	Boolean
)

var kindNames = [...]string{String: "string", Integer: "integer", Boolean: "boolean"}

func (k Kind) String() string { return kindNames[k] }

type Value struct {
	Kind    Kind
	Text    string
	Number  int64
	Boolean bool
}

func StringValue(text string) Value { return Value{Kind: String, Text: text} }

func (v Value) Literal() string {
	switch v.Kind {
	case Integer:
		return strconv.FormatInt(v.Number, 10)
	case Boolean:
		return strconv.FormatBool(v.Boolean)
	case String:
		var out strings.Builder
		_ = toml.NewEncoder(&out).Encode(map[string]string{"v": v.Text})
		return strings.TrimSuffix(strings.TrimPrefix(out.String(), "v = "), "\n")
	default:
		panic(fmt.Sprintf("unknown configuration value kind %d", v.Kind))
	}
}

// Plain is the value as a person or an environment variable spells it.
func (v Value) Plain() string {
	switch v.Kind {
	case Integer:
		return strconv.FormatInt(v.Number, 10)
	case Boolean:
		return strconv.FormatBool(v.Boolean)
	case String:
		return v.Text
	default:
		panic(fmt.Sprintf("unknown configuration value kind %d", v.Kind))
	}
}

func (v Value) JSON() any {
	switch v.Kind {
	case Integer:
		return v.Number
	case Boolean:
		return v.Boolean
	case String:
		return v.Text
	default:
		panic(fmt.Sprintf("unknown configuration value kind %d", v.Kind))
	}
}

type entry struct {
	value      Value
	line       int
	start, end int
}

type document struct {
	lines   []string
	final   bool
	entries map[string]entry
	tables  map[string]int
	last    map[string]int
}

var (
	bareKey  = `[A-Za-z0-9_-]+`
	headerRE = regexp.MustCompile(`^\[[ \t]*(` + bareKey + `(?:[ \t]*\.[ \t]*` + bareKey + `)*)[ \t]*\][ \t]*(#.*)?$`)
	keyRE    = regexp.MustCompile(`^(` + bareKey + `)[ \t]*=[ \t]*`)
)

func parseDocument(text string) (*document, error) {
	if !utf8.ValidString(text) {
		return nil, fmt.Errorf("configuration is not UTF-8")
	}
	doc := &document{entries: map[string]entry{}, tables: map[string]int{"": -1}, last: map[string]int{"": -1}}
	doc.final = strings.HasSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" && !doc.final {
		doc.lines = nil
	} else {
		doc.lines = strings.Split(text, "\n")
	}
	table := ""
	for index, raw := range doc.lines {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimLeft(line, " \t")
		indent := len(line) - len(trimmed)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			match := headerRE.FindStringSubmatch(trimmed)
			if match == nil {
				return nil, fmt.Errorf("line %d: unsupported table header", index+1)
			}
			name := strings.Join(strings.FieldsFunc(match[1], func(r rune) bool { return r == '.' || r == ' ' || r == '\t' }), ".")
			if _, seen := doc.tables[name]; seen {
				return nil, fmt.Errorf("line %d: table [%s] appears twice", index+1, name)
			}
			table = name
			doc.tables[name] = index
			doc.last[name] = index
			continue
		}
		match := keyRE.FindStringSubmatchIndex(trimmed)
		if match == nil {
			return nil, fmt.Errorf("line %d: expected a bare key and a value", index+1)
		}
		name := trimmed[match[2]:match[3]]
		valueText := trimmed[match[1]:]
		value, used, err := parseValue(valueText)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", index+1, err)
		}
		rest := strings.TrimLeft(valueText[used:], " \t")
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return nil, fmt.Errorf("line %d: unexpected text after the value", index+1)
		}
		key := name
		if table != "" {
			key = table + "." + name
		}
		if _, seen := doc.entries[key]; seen {
			return nil, fmt.Errorf("line %d: key %s appears twice", index+1, key)
		}
		if _, seen := doc.tables[key]; seen {
			return nil, fmt.Errorf("line %d: key %s is also a table", index+1, key)
		}
		start := indent + match[1]
		doc.entries[key] = entry{value: value, line: index, start: start, end: start + used}
		doc.last[table] = index
	}
	for key := range doc.entries {
		if _, clash := doc.tables[key]; clash {
			return nil, fmt.Errorf("key %s is also a table", key)
		}
	}
	return doc, nil
}

// parseValue reads the value text starts with, which ends before a comment or the line's end,
// and how long it is.
func parseValue(text string) (Value, int, error) {
	var err error
	for end := range len(text) + 1 {
		if end < len(text) && text[end] != '#' {
			continue
		}
		var decoded map[string]any
		if _, err = toml.Decode("v = "+text[:end], &decoded); err != nil {
			continue
		}
		used := len(strings.TrimRight(text[:end], " \t"))
		switch value := decoded["v"].(type) {
		case string:
			return StringValue(value), used, nil
		case int64:
			return Value{Kind: Integer, Number: value}, used, nil
		case bool:
			return Value{Kind: Boolean, Boolean: value}, used, nil
		}
		return Value{}, 0, fmt.Errorf("unsupported value: only strings, integers and booleans are read")
	}
	return Value{}, 0, err
}

func (d *document) values() map[string]Value {
	out := make(map[string]Value, len(d.entries))
	for key, item := range d.entries {
		out[key] = item.value
	}
	return out
}

func (d *document) text() string {
	text := strings.Join(d.lines, "\n")
	if d.final || len(d.lines) > 0 {
		text += "\n"
	}
	return text
}

func split(key string) (string, string) {
	if dot := strings.LastIndexByte(key, '.'); dot >= 0 {
		return key[:dot], key[dot+1:]
	}
	return "", key
}

// set replaces the key's value where it stands or adds a line for it at the end of its
// table, adding the table at the end of the document if it has none.
func (d *document) set(key string, value Value) string {
	if item, ok := d.entries[key]; ok {
		line := d.lines[item.line]
		d.lines[item.line] = line[:item.start] + value.Literal() + line[item.end:]
		return d.text()
	}
	table, name := split(key)
	assignment := name + " = " + value.Literal()
	if _, ok := d.tables[table]; ok {
		at := d.last[table] + 1
		d.lines = append(d.lines[:at], append([]string{assignment}, d.lines[at:]...)...)
		return d.text()
	}
	if len(d.lines) > 0 && strings.TrimSpace(d.lines[len(d.lines)-1]) != "" {
		d.lines = append(d.lines, "")
	}
	d.lines = append(d.lines, "["+table+"]", assignment)
	return d.text()
}

// unset removes the key's line; its table header stays.
func (d *document) unset(key string) (string, bool) {
	item, ok := d.entries[key]
	if !ok {
		return d.text(), false
	}
	d.lines = append(d.lines[:item.line], d.lines[item.line+1:]...)
	return d.text(), true
}
