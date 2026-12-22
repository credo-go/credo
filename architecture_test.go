package credo_test

import (
	"bytes"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

const modulePath = "github.com/credo-go/credo"

// importPolicy describes what a package inside the root module may import
// beyond the standard library. Every non-test source file of the package is
// checked; test files are exempt because they may pull in third-party
// libraries to exercise adapters (jwt, go-limiter, coder/websocket).
type importPolicy struct {
	// credo lists allowed in-module packages as paths relative to modulePath.
	// "" is the root package. "internal/*" allows every internal package.
	credo []string
	// external lists allowed non-stdlib, non-module import path prefixes.
	// A nil list means the package must stay stdlib-only.
	external []string
}

// modulePolicies is the dependency allowlist described in CONTRIBUTING.md
// (Coding Standards). Each row is an explicit allowance; anything not listed
// is a violation. The table is also checked in the other direction: a package
// directory without a row, or a row without a directory, fails the test so
// the matrix cannot silently drift.
var modulePolicies = map[string]importPolicy{
	// Root package: adapted core. Its own imports are the standard library
	// and in-module packages; the modules it links through them are the
	// rootGraphModules allowlist. The three feature imports are documented
	// exceptions (RawConfig alias, transport-neutral fault contract,
	// parse-don't-validate error types).
	"": {credo: []string{"config", "fault", "validation", "internal/*"}},

	"auth": {credo: []string{"", "internal/credential"}},
	"auth/jwtauth": {
		credo:    []string{"internal/credential"},
		external: []string{"github.com/golang-jwt/jwt/v5"},
	},
	"cache":           {credo: []string{"", "store", "internal/appcall"}},
	"cache/cachetest": {credo: []string{"cache"}},
	"config":          {credo: []string{"internal/startbuild"}, external: []string{"github.com/go-viper/mapstructure/v2", "go.yaml.in/yaml/v3"}},
	"fault":           {credo: []string{"internal/machinecode"}},
	"httpclient":      {}, // stdlib-only AND must not import credo (documented in its spec)
	"middleware": {
		credo: []string{
			"", "validation",
			"internal/host", "internal/httpheader", "internal/httpwriter", "internal/origin",
			"internal/observe", "internal/pattern", "internal/requestid", "internal/wirepath",
		},
	},

	"middleware/ratelimit": {credo: []string{"", "middleware"}, external: []string{"github.com/sethvargo/go-limiter"}},

	"pagination": {},
	"store":      {credo: []string{"fault"}},
	"testutil":   {credo: []string{"", "config"}},
	"validation": {},
	"websocket":  {credo: []string{"", "internal/httpwriter", "internal/lognode", "internal/origin"}, external: []string{"github.com/coder/websocket"}},

	"internal/appcall":     {credo: []string{""}},
	"internal/di":          {credo: []string{"internal/observe", "internal/resourceid", "internal/startbuild"}},
	"internal/faultstatus": {credo: []string{"fault"}},
	"internal/lognode":     {},
	"internal/machinecode": {},
	"internal/health":      {},
	"internal/host":        {},
	"internal/httpheader":  {},
	"internal/httpwriter":  {},
	"internal/i18n":        {external: []string{"golang.org/x/text"}},
	"internal/credential":  {},
	"internal/observe":     {},
	"internal/origin":      {},
	"internal/pattern":     {credo: []string{"internal/wirepath"}},
	"internal/proxy":       {},
	"internal/radix":       {credo: []string{"internal/pattern", "internal/wirepath"}},
	"internal/requestid":   {},
	"internal/resourceid":  {},
	"internal/startbuild":  {},
	"internal/static":      {},
	"internal/wirepath":    {},
	"internal/worker":      {},

	"scripts/releasegate": {}, // release tooling, stdlib-only
}

// TestImportBoundary_ModulePolicy is an architectural fitness test: it parses
// the import lists of every non-test Go file in the root module and checks
// them against modulePolicies. Nested modules (examples/*, store/sqldb) have
// their own go.mod and are skipped; the scratch directory is ignored.
func TestImportBoundary_ModulePolicy(t *testing.T) {
	packages := collectModulePackages(t)

	var violations []string
	seen := make(map[string]bool, len(packages))

	for _, pkg := range packages {
		seen[pkg.rel] = true
		policy, ok := modulePolicies[pkg.rel]
		if !ok {
			violations = append(violations, pkg.rel+": no import policy row in modulePolicies (add one)")
			continue
		}
		for _, imp := range pkg.imports {
			if err := checkImport(pkg.rel, imp, policy); err != "" {
				violations = append(violations, err)
			}
		}
	}

	for rel := range modulePolicies {
		if !seen[rel] {
			violations = append(violations, rel+": policy row exists but no such package directory (remove the stale row)")
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Errorf("module import policy violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

// rootGraphModules is every module the root package links in: what an
// application gets by importing github.com/credo-go/credo and nothing else.
// The root package imports no external package itself; these arrive through
// config and internal/i18n.
var rootGraphModules = []string{
	modulePath,
	"github.com/go-viper/mapstructure/v2", // config: decoding into typed values
	"go.yaml.in/yaml/v3",                  // config: YAML documents
	"golang.org/x/text",                   // internal/i18n: BCP 47 language tags
}

// TestImportBoundary_RootPackageGraph checks the transitive side of the
// dependency policy. modulePolicies constrains what each package imports
// directly; this test constrains what the root package ends up linking, which
// is what every application pays for. A dependency added to config,
// validation or an internal package the root imports has to be added to
// rootGraphModules in the same change, and a module that left the graph has
// to be removed from it.
func TestImportBoundary_RootPackageGraph(t *testing.T) {
	linked := linkedModules(t, ".")
	if _, ok := linked[modulePath]; !ok {
		t.Fatal("go list -deps did not report the root module itself")
	}

	var violations []string
	for module, importPath := range linked {
		if !slices.Contains(rootGraphModules, module) {
			violations = append(violations, module+": linked by the root package (through "+importPath+
				") but not in rootGraphModules; `go mod why -m "+module+"` shows the path")
		}
	}
	for _, module := range rootGraphModules {
		if _, ok := linked[module]; !ok {
			violations = append(violations, module+": in rootGraphModules but no longer linked by the root package (remove the stale entry)")
		}
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Errorf("root package module graph violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

// TestImportBoundary_AuthGraphExcludesJWT pins why the JWT authenticator has
// a package of its own: an application that authenticates with API keys or
// HTTP Basic imports auth and must not compile golang-jwt, while auth/jwtauth
// is where it arrives.
func TestImportBoundary_AuthGraphExcludesJWT(t *testing.T) {
	const jwtModule = "github.com/golang-jwt/jwt/v5"
	if importPath, ok := linkedModules(t, "./auth")[jwtModule]; ok {
		t.Errorf("auth links %s (through %s); the JWT authenticator belongs in auth/jwtauth", jwtModule, importPath)
	}
	if _, ok := linkedModules(t, "./auth/jwtauth")[jwtModule]; !ok {
		t.Errorf("auth/jwtauth no longer links %s; update this test and the import policy", jwtModule)
	}
}

// linkedModules returns every module outside the standard library that the
// package pkg links, each with the first package of it seen, which names the
// way in. The workspace is switched off so that the answer is the root
// module's own.
func linkedModules(t *testing.T, pkg string) map[string]string {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the go tool is needed to list %s's dependencies: %v", pkg, err)
	}

	// One line per package of the graph: import path, then its module. The
	// standard library is left out by the template.
	cmd := exec.CommandContext(t.Context(), goTool, "list", "-deps",
		"-f", "{{if not .Standard}}{{.ImportPath}}\t{{with .Module}}{{.Path}}{{end}}{{end}}", pkg)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", pkg, err, stderr.String())
	}

	linked := make(map[string]string)
	for line := range strings.Lines(string(out)) {
		importPath, module, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !ok {
			continue // a standard-library package: the template printed nothing
		}
		if module == "" {
			t.Errorf("%s: go list reported no module for a package outside the standard library", importPath)
			continue
		}
		if _, seen := linked[module]; !seen {
			linked[module] = importPath
		}
	}
	return linked
}

// checkImport returns a violation message, or "" when imp is allowed for pkg.
func checkImport(pkg, imp string, policy importPolicy) string {
	display := pkg
	if display == "" {
		display = "(root)"
	}

	if imp == modulePath || strings.HasPrefix(imp, modulePath+"/") {
		sub := strings.TrimPrefix(strings.TrimPrefix(imp, modulePath), "/")
		if sub == pkg {
			return "" // a package never imports itself; tolerate for symmetry
		}
		for _, allowed := range policy.credo {
			if allowed == sub {
				return ""
			}
			if strings.HasSuffix(allowed, "/*") && strings.HasPrefix(sub, strings.TrimSuffix(allowed, "*")) {
				return ""
			}
		}
		return display + ": imports " + imp + " (not in policy.credo)"
	}

	if isStdlib(imp) {
		return ""
	}
	for _, allowed := range policy.external {
		if imp == allowed || strings.HasPrefix(imp, allowed+"/") {
			return ""
		}
	}
	return display + ": imports " + imp + " (not in policy.external)"
}

// isStdlib reports whether an import path belongs to the standard library:
// the first path element carries no dot (no host name).
func isStdlib(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return !strings.Contains(first, ".")
}

type modulePackage struct {
	rel     string   // directory relative to the module root, "" for root
	imports []string // sorted, unique import paths of non-test files
}

// collectModulePackages walks the root module and returns one entry per
// directory that holds at least one non-test Go file.
func collectModulePackages(t *testing.T) []modulePackage {
	t.Helper()

	fset := token.NewFileSet()
	byDir := make(map[string]map[string]bool)

	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == "." {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "tmp" || name == "testdata" || name == "docs" {
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(p, "go.mod")); statErr == nil {
				return filepath.SkipDir // nested module
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, parseErr := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse %s: %v", p, parseErr)
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(p))
		if dir == "." {
			dir = ""
		}
		set := byDir[dir]
		if set == nil {
			set = make(map[string]bool)
			byDir[dir] = set
		}
		for _, imp := range f.Imports {
			set[strings.Trim(imp.Path.Value, `"`)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	out := make([]modulePackage, 0, len(byDir))
	for dir, set := range byDir {
		imports := make([]string, 0, len(set))
		for imp := range set {
			imports = append(imports, imp)
		}
		slices.Sort(imports)
		out = append(out, modulePackage{rel: path.Clean(dir), imports: imports})
	}
	slices.SortFunc(out, func(a, b modulePackage) int { return strings.Compare(a.rel, b.rel) })
	for i := range out {
		if out[i].rel == "." {
			out[i].rel = ""
		}
	}
	return out
}
