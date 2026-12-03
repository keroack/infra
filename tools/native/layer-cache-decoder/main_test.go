package main

import (
	"strings"
	"testing"
)

func TestConfigAgreement(t *testing.T) {
	const authority = "registry.example.invalid"
	const good = `{"auths":{"registry.example.invalid":{"auth":"dTpw"}},"currentContext":"default"}`
	for _, test := range []struct {
		name, document string
		want           bool
	}{
		{"ordinary", good, true},
		{"mistyped context", strings.Replace(good, `"default"`, "42", 1), false},
		{"empty exact override", good[:len(good)-1] + `,"credsStore":"unused","credHelpers":{"registry.example.invalid":""}}`, true},
		{"effective helper", good[:len(good)-1] + `,"credsStore":"unused"}`, false},
		{"ambiguous control", strings.Replace(good, `"auth":"dTpw"`, `"auth":"dTpw","Auth":"dTpw"`, 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			header, err := auth([]byte(test.document), authority)
			if (err == nil) != test.want || (header == "dTpw") != test.want {
				t.Fatal("unexpected native config decision")
			}
		})
	}
}

func TestEnvelopeAgreement(t *testing.T) {
	const manifest = `{"schemaVersion":2,"config":{"size":0,"mediaType":"application/vnd.buildkit.cacheconfig.v0","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"layers":[]}`
	for _, test := range []struct {
		name, from, to string
		want           bool
	}{
		{"ordinary", "", "", true},
		{"decimal schema", `"schemaVersion":2`, `"schemaVersion":2.0`, false},
		{"max size", `"size":0`, `"size":9223372036854775807`, true},
		{"overflow size", `"size":0`, `"size":9223372036854775808`, false},
		{"null size", `"size":0`, `"size":null`, false},
		{"omitted size", `"size":0,`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := strings.Replace(manifest, test.from, test.to, 1)
			if (envelope([]byte(document)) == nil) != test.want {
				t.Fatal("unexpected native envelope decision")
			}
		})
	}
}
