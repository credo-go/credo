package config

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// A parser's error quotes the input it stopped at, which in a configuration
// file may be a password. The faults below name the line and the kind of fault
// in words of their own and do not wrap the parser's error, whose text would
// reach a log through Unwrap.

// jsonFault describes a json/v2 error over data.
func jsonFault(data []byte, err error) error {
	kind := "invalid syntax"
	var offset int64
	if syntactic, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		offset = syntactic.ByteOffset
	}
	if semantic, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		offset = semantic.ByteOffset
		kind = "the file must hold one object, and its numbers must fit a float64"
	}
	switch {
	case errors.Is(err, jsontext.ErrDuplicateName):
		kind = "an object names the same member twice"
	case errors.Is(err, io.ErrUnexpectedEOF):
		kind = "the document ends early; look for an unclosed quote, bracket or brace"
		offset = int64(len(data))
	}
	offset = min(max(offset, 0), int64(len(data)))
	return fmt.Errorf("json: line %d: %s", 1+bytes.Count(data[:offset], []byte{'\n'}), kind)
}

// yamlLine finds the line in a yaml.v3 error, which is text alone: "yaml: line
// 3: …", or "line 3: …" for each entry of a type error.
var yamlLine = regexp.MustCompile(`^(?:yaml: unmarshal errors:\s+|yaml: )?line (\d+): `)

// yamlDuplicate finds the first line of a key defined twice.
var yamlDuplicate = regexp.MustCompile(` already defined at line (\d+)$`)

// yamlKinds maps a part of yaml.v3's text to the fault it reports. The parts
// are constants of the library, so one it changes falls back to "invalid
// syntax"; the first match wins.
var yamlKinds = []struct{ text, kind string }{
	{"mapping values are not allowed", "a second \": \" on one line, or wrong indentation; quote a value that holds one"},
	{"tab character", "a tab in the indentation; indent with spaces"},
	{"cannot start any token", "a value begins with a reserved character or a tab; quote it"},
	{"end of stream", "an unclosed quote"},
	{"escape", "an unknown escape in a double-quoted value; use single quotes for a literal backslash"},
	{"could not find expected ':'", "a line without \": \" after its key"},
	{"did not find expected", "wrong indentation, or an unclosed quote, bracket or brace"},
	{"UTF-8", "the file is not UTF-8 text"},
	{"control characters", "a control character outside a quoted value"},
	{"into map[string]", "the file must hold one mapping of keys to values"},
	{"cannot unmarshal", "a key is not a plain value"},
	{"cannot decode", "a value does not fit its explicit tag"},
	{"base64", "a value does not fit its explicit tag"},
	{"unknown anchor", "an alias names an anchor the file does not define before it"},
	{"contains itself", "an anchor's value contains itself"},
	{"aliasing", "the aliases expand to too much"},
	{"map merge", "a merge key needs a mapping or a list of mappings"},
}

// yamlFault describes a yaml.v3 error.
func yamlFault(err error) error {
	text := err.Error()
	line := ""
	if m := yamlLine.FindStringSubmatch(text); m != nil {
		line = "line " + m[1] + ": "
	}
	first, _, _ := strings.Cut(text[len(yamlLine.FindString(text)):], "\n")
	if m := yamlDuplicate.FindStringSubmatch(first); m != nil {
		return fmt.Errorf("yaml: %sthe key is already defined at line %s", line, m[1])
	}
	for _, k := range yamlKinds {
		if strings.Contains(yamlQuoted.ReplaceAllString(first, ""), k.text) {
			return fmt.Errorf("yaml: %s%s", line, k.kind)
		}
	}
	return fmt.Errorf("yaml: %sinvalid syntax", line)
}

// yamlQuoted matches the input a yaml.v3 error quotes, so that it is not taken
// for the library's words.
var yamlQuoted = regexp.MustCompile("`[^`]*`")
