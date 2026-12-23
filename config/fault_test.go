package config

import (
	"errors"
	"strings"
	"testing"
)

// chainText is the text of err and of every error it wraps.
func chainText(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	switch e := err.(type) { //nolint:errorlint // This walk unwraps the tree itself.
	case interface{ Unwrap() []error }:
		for _, sub := range e.Unwrap() {
			text += "\n" + chainText(sub)
		}
	case interface{ Unwrap() error }:
		text += "\n" + chainText(e.Unwrap())
	}
	return text
}

// A malformed source is reported by its line and the kind of fault, never by
// what it holds: s3cr3t stands for a value, wherever the parser stops.
func TestMalformedSourceQuotesNoInput(t *testing.T) {
	tests := []struct{ format, data, want string }{
		{"dotenv", "A=1\nkey-s3cr3t\n", "line 2: missing '='"},
		{"dotenv", "=s3cr3t", "line 1: empty key"},

		{"yaml", "a: 1\nb: s3cr3t: x", `yaml: line 2: a second ": " on one line`},
		{"yaml", "s3cr3t", "yaml: line 1: the file must hold one mapping"},
		{"yaml", "- s3cr3t", "yaml: line 1: the file must hold one mapping"},
		{"yaml", "-----BEGIN s3cr3t-----\nabc", "yaml: line 1: the file must hold one mapping"},
		{"yaml", "a: *s3cr3t", "yaml: an alias names an anchor"},
		{"yaml", "a: &s3cr3t [*s3cr3t]", "yaml: an anchor's value contains itself"},
		{"yaml", "a: !!int s3cr3t", "yaml: a value does not fit its explicit tag"},
		{"yaml", "a: !!int 's3cr3t did not find expected'", "yaml: a value does not fit its explicit tag"},
		{"yaml", "a: !!timestamp s3cr3t", "yaml: a value does not fit its explicit tag"},
		{"yaml", "a: !!binary '*s3cr3t*'", "yaml: a value does not fit its explicit tag"},
		{"yaml", "s3cr3t: 1\nb: 2\ns3cr3t: 3", "yaml: line 3: the key is already defined at line 1"},
		{"yaml", "a: \"s3cr3t", "yaml: an unclosed quote"},
		{"yaml", "a: @s3cr3t", "yaml: a value begins with a reserved character"},
		{"yaml", "a: b\n\ts3cr3t", "yaml: line 2: a tab in the indentation"},
		{"yaml", "a: \"\\s3cr3t\"", "yaml: an unknown escape"},
		{"yaml", "? {s3cr3t: 1}\n: 2", "yaml: line 1: a key is not a plain value"},
		{"yaml", "<<: s3cr3t", "yaml: a merge key needs a mapping"},
		{"yaml", "a: \xffs3cr3t", "yaml: the file is not UTF-8 text"},
		{"yaml", "a: \x01s3cr3t", "yaml: a control character"},
		{"yaml", "a: 1\ns3cr3t", `yaml: line 2: a line without ": "`},
		{"yaml", "a: [s3cr3t", "yaml: line 1: wrong indentation, or an unclosed"},
		{"yaml", "%s3cr3t\n---\na: 1", "yaml: invalid syntax"},
		{"yaml", "a: 1\n---\nb: s3cr3t: 1", `yaml: line 3: a second ": "`},

		{"json", "{\n\"a\": s3cr3t}", "json: line 2: invalid syntax"},
		{"json", `["s3cr3t"]`, "json: line 1: the file must hold one object"},
		{"json", `"s3cr3t"`, "json: line 1: the file must hold one object"},
		{"json", "{\"s3cr3t\":1,\n\"s3cr3t\":2}", "an object names the same member twice"},
		{"json", "{\n\"a\":\"s3cr3t", "json: line 2: the document ends early"},
		{"json", `{"a":"\s3cr3t"}`, "json: line 1: invalid syntax"},
		{"json", `{"a":1} s3cr3t`, "json: line 1: invalid syntax"},
		{"json", `{"a":"` + "\xffs3cr3t" + `"}`, "json: line 1: invalid syntax"},
		{"json", `{"p":{"s3cr3t":x}}`, "json: line 1: invalid syntax"},
		{"json", "", "json: line 1: the document ends early"},
	}
	for _, tt := range tests {
		t.Run(tt.format+"/"+tt.data, func(t *testing.T) {
			var err error
			if tt.format == "dotenv" {
				_, err = parseDotenv([]byte(tt.data))
			} else {
				_, err = parseConfig([]byte(tt.data), tt.format)
			}
			if err == nil {
				t.Fatal("the malformed source was accepted")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want %q in it", err, tt.want)
			}
			if text := chainText(err); strings.Contains(text, "s3cr3t") {
				t.Errorf("the error or one it wraps quotes the input: %q", text)
			}
		})
	}
}

func TestYAMLFault_UnknownTextIsNotQuoted(t *testing.T) {
	err := yamlFault(errors.New("yaml: line 7: a new message about s3cr3t"))
	if err.Error() != "yaml: line 7: invalid syntax" {
		t.Errorf("error = %q", err)
	}
}
