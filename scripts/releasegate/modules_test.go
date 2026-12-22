package main

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repositoryRoot is the checkout this package's tests run in: go test runs
// them in scripts/releasegate.
const repositoryRoot = "../.."

// moduleListFiles are the files that keep their own copy of nestedModules, each
// in the one form its reader parses.
var moduleListFiles = map[string]func(t *testing.T, contents string) []string{
	".github/workflows/ci.yml":             workflowModuleList,
	".github/workflows/codeql.yml":         workflowModuleList,
	".github/workflows/release.yml":        workflowModuleList,
	".github/workflows/upstream-watch.yml": workflowModuleList,
	".github/dependabot.yml":               dependabotModuleList,
	"Makefile":                             makefileModuleList,
}

// TestModuleListsAgree pins that adding a module is one line in each list and
// that no list is forgotten: every nested module in the tree outside examples/
// is in nestedModules, and every copy of the list names the same modules.
func TestModuleListsAgree(t *testing.T) {
	want := slices.Sorted(slices.Values(nestedModules))
	if len(slices.Compact(slices.Clone(want))) != len(want) {
		t.Fatalf("nestedModules lists a module twice: %q", nestedModules)
	}

	if got := discoverNestedModules(t); !slices.Equal(got, want) {
		t.Errorf("nested modules in the tree = %q, nestedModules = %q: add each released module to every list (CONTRIBUTING.md#adding-a-module)", got, want)
	}

	for file, parse := range moduleListFiles {
		raw, err := os.ReadFile(filepath.Join(repositoryRoot, filepath.FromSlash(file)))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		got := parse(t, string(raw))
		if len(got) == 0 {
			t.Errorf("%s: no module list found", file)
			continue
		}
		if sorted := slices.Sorted(slices.Values(got)); !slices.Equal(sorted, want) {
			t.Errorf("%s lists %q, nestedModules = %q", file, got, want)
		}
	}
}

// discoverNestedModules returns, sorted, the directory of every go.mod below
// the repository root except the root's own and those of the examples, which
// are not released.
func discoverNestedModules(t *testing.T) []string {
	t.Helper()

	var found []string
	err := filepath.WalkDir(repositoryRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != repositoryRoot && (strings.HasPrefix(name, ".") || name == "tmp" || name == "testdata" || name == "examples") {
				return filepath.SkipDir
			}
			return nil
		}
		if name := d.Name(); name != "go.mod" {
			return nil
		}
		rel, relErr := filepath.Rel(repositoryRoot, filepath.Dir(p))
		if relErr != nil {
			return relErr
		}
		if rel != "." {
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the repository: %v", err)
	}
	slices.Sort(found)
	return found
}

// workflowModuleList reads the workflow-level block scalar
//
//	NESTED_MODULES: |-
//	  store/sqldb
func workflowModuleList(t *testing.T, contents string) []string {
	t.Helper()
	return indentedBlockAfter(t, contents, "NESTED_MODULES: |-", func(line string) (string, bool) {
		return line, line != "" && !strings.ContainsAny(line, " \t:#")
	})
}

// dependabotModuleList reads the directories of the nested modules' update
// entry:
//
//	directories:
//	  - "/store/sqldb"
func dependabotModuleList(t *testing.T, contents string) []string {
	t.Helper()
	return indentedBlockAfter(t, contents, "directories:", func(line string) (string, bool) {
		item, ok := strings.CutPrefix(line, `- "/`)
		if !ok {
			return "", false
		}
		item, ok = strings.CutSuffix(item, `"`)
		return item, ok && item != ""
	})
}

// indentedBlockAfter returns the items of the lines indented below the one
// line whose trimmed text is header. Every such line must be an item.
func indentedBlockAfter(t *testing.T, contents, header string, item func(line string) (string, bool)) []string {
	t.Helper()

	var items []string
	headerIndent := -1
	headers := 0
	scanner := bufio.NewScanner(strings.NewReader(contents))
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if trimmed == header {
			headers++
			headerIndent = indent
			continue
		}
		if headerIndent < 0 {
			continue
		}
		if trimmed == "" || indent <= headerIndent {
			headerIndent = -1
			continue
		}
		value, ok := item(trimmed)
		if !ok {
			t.Errorf("line %q under %q is not a module directory", trimmed, header)
			continue
		}
		items = append(items, value)
	}
	if headers != 1 {
		t.Errorf("found %d lines %q, want exactly one", headers, header)
	}
	return items
}

// makefileModuleList reads the lines
//
//	NESTED_MODULES += store/sqldb
func makefileModuleList(t *testing.T, contents string) []string {
	t.Helper()

	var items []string
	for line := range strings.Lines(contents) {
		item, ok := strings.CutPrefix(strings.TrimSpace(line), "NESTED_MODULES += ")
		if !ok {
			continue
		}
		if item == "" || strings.ContainsAny(item, " \t") {
			t.Errorf("Makefile line %q adds other than one module", strings.TrimSpace(line))
			continue
		}
		items = append(items, item)
	}
	return items
}
