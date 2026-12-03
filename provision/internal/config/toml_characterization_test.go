package config

import (
	"strings"
	"testing"
)

// The subset reads each scalar as TOML spells it: every basic-string escape, literal strings,
// Unicode as written, and integers within int64 with underscores and a sign.
func TestDocumentReadsEachScalarAsTOMLSpellsIt(t *testing.T) {
	for text, want := range map[string]Value{
		`a = "\b\t\n\f\r\"\\"`:              StringValue("\b\t\n\f\r\"\\"),
		`a = "\u00e9\U0001F600"`:            StringValue("é😀"),
		`a = "\x41"`:                        StringValue("A"),
		"a = \"tab\there\"":                 StringValue("tab\there"),
		`a = "é # not a comment" # comment`: StringValue("é # not a comment"),
		`a = 'C:\path "x"'`:                 StringValue(`C:\path "x"`),
		"a = 9223372036854775807":           {Kind: Integer, Number: 9223372036854775807},
		"a = -9223372036854775808":          {Kind: Integer, Number: -9223372036854775808},
		"a = +1_000":                        {Kind: Integer, Number: 1000},
		"a = -0":                            {Kind: Integer},
		"a = false # off":                   {Kind: Boolean},
	} {
		doc, err := parseDocument(text + "\n")
		if err != nil || doc.values()["a"] != want {
			t.Errorf("%s: %#v %v", text, doc, err)
		}
	}
}

// What the subset does not read fails: a value of another type, an integer past int64, a
// string with a raw control character, an escape TOML lacks, a value spanning lines, a quoted
// or dotted key, and text that is not UTF-8.
func TestDocumentRefusesWhatTheSubsetDoesNotRead(t *testing.T) {
	for _, text := range []string{
		"a = 9223372036854775808",
		"a = 1979-05-27",
		"a = inf",
		"a = { b = 1 }",
		"a = \"x\x01\"",
		`a = "\ud800"`,
		"a = \"\"\"\nx\"\"\"",
		"a = '''\nx'''",
		`"a" = 1`,
		"a = 1_",
		"a = \"x\xff\"",
	} {
		if _, err := parseDocument(text + "\n"); err == nil {
			t.Errorf("parsed %q", text)
		}
	}
}

// An edit rewrites only its value's span: a CRLF line keeps its CR and its comment, and every
// other line stays byte for byte.
func TestAnEditRewritesOnlyItsValuesSpan(t *testing.T) {
	text := "# head\r\n[cache]\r\n  root = \"/a # b\"   # kept\r\nother = 'x'\r\n"
	doc, err := parseDocument(text)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := doc.set("cache.root", StringValue("é\x7f")), strings.Replace(text, `"/a # b"`, `"é\u007f"`, 1); got != want {
		t.Errorf("set:\n%q, want\n%q", got, want)
	}
}

// A string's literal is a basic string that reads back as the same text.
func TestALiteralReadsBackAsItsText(t *testing.T) {
	for _, text := range []string{"", "plain", "a\"b\\c", "\b\f\n\r\t\x00\x1f\x7f", "é😀", "#"} {
		doc, err := parseDocument("a = " + StringValue(text).Literal() + "\n")
		if err != nil || doc.values()["a"] != StringValue(text) {
			t.Errorf("%q: %#v %v", text, doc, err)
		}
	}
}
