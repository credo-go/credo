// Command releasegate verifies Credo's lockstep multi-module release contract.
package main

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const (
	rootModule              = "github.com/credo-go/credo"
	defaultCandidateVersion = "v0.0.0-releasegate.1"
)

// nestedModules lists, one per line, the directories of the modules released
// in lockstep with the root module. Each requires the root module at the
// release version, requires no other listed module, has a package at its
// directory, and is tagged <dir>/<version> on the root tag's commit. The
// workflows and the Makefile keep their own copy of this list;
// TestModuleListsAgree holds every copy equal to the modules in the tree.
var nestedModules = []string{
	"observability",
	"store/pglisten",
	"store/sqldb",
}

// modulePath is the import path of the nested module in dir.
func modulePath(dir string) string {
	return rootModule + "/" + dir
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "release gate:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: go run ./scripts/releasegate (candidate [vX.Y.Z] | prepared vX.Y.Z | tidy | workspace)")
	}

	mode := args[0]
	version := ""
	if len(args) == 2 {
		version = args[1]
	}

	switch mode {
	case "candidate":
		if version == "" {
			version = defaultCandidateVersion
		}
	case "prepared":
		if version == "" {
			return errors.New("prepared mode requires vX.Y.Z")
		}
	case "tidy":
		if version != "" {
			return errors.New("tidy mode does not accept a version")
		}
	case "workspace":
		if version != "" {
			return errors.New("workspace mode does not accept a version")
		}
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	if mode != "tidy" && mode != "workspace" && !isCanonicalVersion(version) {
		return fmt.Errorf("version must be canonical semver with a v prefix and no build metadata (got %q)", version)
	}

	repoRoot, err := output("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("find git checkout: %w", err)
	}

	if mode == "tidy" {
		return tidyNestedModules(repoRoot, nestedModules)
	}
	if mode == "workspace" {
		return createInTreeWorkspace(repoRoot, nestedModules)
	}
	if mode == "prepared" {
		if err := checkPreparedModules(repoRoot, version, nestedModules); err != nil {
			return err
		}
		fmt.Printf("release gate: %s prepared for %s\n", strings.Join(nestedModules, ", "), version)
		return nil
	}

	return checkCandidate(repoRoot, version, nestedModules)
}

func isCanonicalVersion(version string) bool {
	if !strings.HasPrefix(version, "v") || strings.Contains(version, "+") {
		return false
	}

	parts := strings.SplitN(strings.TrimPrefix(version, "v"), "-", 2)
	core := strings.Split(parts[0], ".")
	if len(core) != 3 {
		return false
	}
	for _, identifier := range core {
		if !isCanonicalNumericIdentifier(identifier) {
			return false
		}
	}

	if len(parts) == 1 {
		return true
	}
	for identifier := range strings.SplitSeq(parts[1], ".") {
		if identifier == "" || !isPrereleaseIdentifier(identifier) {
			return false
		}
		if isNumeric(identifier) && !isCanonicalNumericIdentifier(identifier) {
			return false
		}
	}
	return true
}

func isCanonicalNumericIdentifier(identifier string) bool {
	return isNumeric(identifier) && (identifier == "0" || identifier[0] != '0')
}

func isNumeric(identifier string) bool {
	if identifier == "" {
		return false
	}
	for _, char := range identifier {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func isPrereleaseIdentifier(identifier string) bool {
	for _, char := range identifier {
		if (char < '0' || char > '9') &&
			(char < 'A' || char > 'Z') &&
			(char < 'a' || char > 'z') &&
			char != '-' {
			return false
		}
	}
	return true
}

type moduleFile struct {
	Require []struct {
		Path    string
		Version string
	}
	Replace []struct {
		Old struct {
			Path    string
			Version string
		}
		New struct {
			Path    string
			Version string
		}
	}
}

var isolatedGoEnvironment = []string{
	"GOWORK=off",
	"GOFLAGS=",
}

// readModuleFile reads the go.mod of the nested module in dir.
func readModuleFile(repoRoot, dir string) (moduleFile, error) {
	raw, err := output(repoRoot, isolatedGoEnvironment, "go", "mod", "edit", "-json", dir+"/go.mod")
	if err != nil {
		return moduleFile{}, fmt.Errorf("read %s/go.mod: %w", dir, err)
	}

	var mod moduleFile
	if err := jsonv2.Unmarshal([]byte(raw), &mod); err != nil {
		return moduleFile{}, fmt.Errorf("decode %s/go.mod: %w", dir, err)
	}
	return mod, nil
}

// rootRequirement returns the root module version mod requires, or "".
func (mod moduleFile) rootRequirement() string {
	for _, requirement := range mod.Require {
		if requirement.Path == rootModule {
			return requirement.Version
		}
	}
	return ""
}

// rootRelativePath is the path from the nested module in dir back to the
// repository root, the target of its bootstrap replacement: "../.." for
// store/sqldb.
func rootRelativePath(dir string) string {
	return strings.TrimSuffix(strings.Repeat("../", strings.Count(dir, "/")+1), "/")
}

func tidyNestedModules(repoRoot string, modules []string) error {
	for _, dir := range modules {
		if err := tidyNestedModule(repoRoot, dir); err != nil {
			return err
		}
	}
	return nil
}

func tidyNestedModule(repoRoot, dir string) (err error) {
	moduleDir := filepath.Join(repoRoot, filepath.FromSlash(dir))
	inTreeRoot := rootRelativePath(dir)
	mod, err := readModuleFile(repoRoot, dir)
	if err != nil {
		return err
	}

	rootReplacementIndex := -1
	rootReplacementCount := 0
	for index, replacement := range mod.Replace {
		if replacement.Old.Path == rootModule {
			rootReplacementIndex = index
			rootReplacementCount++
		}
	}

	temporaryReplace := false
	switch {
	case rootReplacementCount == 0:
		if editErr := command(moduleDir, isolatedGoEnvironment, "go", "mod", "edit", "-replace="+rootModule+"="+inTreeRoot); editErr != nil {
			return fmt.Errorf("add temporary in-tree root replacement: %w", editErr)
		}
		temporaryReplace = true
	case rootReplacementCount == 1 &&
		mod.Replace[rootReplacementIndex].Old.Version == "" &&
		mod.Replace[rootReplacementIndex].New.Path == inTreeRoot &&
		mod.Replace[rootReplacementIndex].New.Version == "":
		// Preserve the bootstrap replacement already committed in go.mod.
	default:
		return fmt.Errorf("%s/go.mod has an unexpected replacement for %s", dir, rootModule)
	}

	if temporaryReplace {
		defer func() {
			cleanupErr := command(moduleDir, isolatedGoEnvironment, "go", "mod", "edit", "-dropreplace="+rootModule)
			if cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove temporary in-tree root replacement: %w", cleanupErr))
			}
			if err == nil {
				fmt.Printf("release gate: %s module is tidy against the in-tree root module\n", dir)
			}
		}()
	}

	if tidyErr := command(moduleDir, isolatedGoEnvironment, "go", "mod", "tidy"); tidyErr != nil {
		return fmt.Errorf("tidy %s: %w", dir, tidyErr)
	}

	if !temporaryReplace {
		fmt.Printf("release gate: %s module is tidy against the in-tree root module\n", dir)
	}
	return nil
}

// createInTreeWorkspace writes a go.work that uses the root module and every
// nested module, and maps each root version a nested module requires to the
// in-tree root module.
func createInTreeWorkspace(repoRoot string, modules []string) (err error) {
	workFile := filepath.Join(repoRoot, "go.work")
	if _, statErr := os.Stat(workFile); statErr == nil {
		return errors.New("go.work already exists; refusing to overwrite it")
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect go.work: %w", statErr)
	}

	var rootVersions []string
	for _, dir := range modules {
		mod, readErr := readModuleFile(repoRoot, dir)
		if readErr != nil {
			return readErr
		}
		rootVersion := mod.rootRequirement()
		if rootVersion == "" {
			return fmt.Errorf("%s/go.mod does not require %s", dir, rootModule)
		}
		if !slices.Contains(rootVersions, rootVersion) {
			rootVersions = append(rootVersions, rootVersion)
		}
	}

	use := []string{"work", "init", "."}
	for _, dir := range modules {
		use = append(use, "./"+dir)
	}
	if initErr := command(repoRoot, isolatedGoEnvironment, "go", use...); initErr != nil {
		return fmt.Errorf("create in-tree module workspace: %w", initErr)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(workFile))
		}
	}()

	workspaceEnvironment := []string{
		"GOWORK=" + workFile,
		"GOFLAGS=",
	}
	for _, rootVersion := range rootVersions {
		if editErr := command(repoRoot, workspaceEnvironment, "go", "work", "edit", "-replace="+rootModule+"@"+rootVersion+"=."); editErr != nil {
			return fmt.Errorf("map the required root version into the workspace: %w", editErr)
		}
		fmt.Printf("release gate: workspace maps %s %s to the in-tree root module\n", rootModule, rootVersion)
	}
	return nil
}

// checkPreparedModules verifies that every nested module requires the root
// module at exactly version, replaces it nowhere, and leaves the other listed
// modules alone: the gate prepares, tags and resolves only the root
// requirement.
func checkPreparedModules(repoRoot, version string, modules []string) error {
	for _, dir := range modules {
		mod, err := readModuleFile(repoRoot, dir)
		if err != nil {
			return err
		}

		if rootVersion := mod.rootRequirement(); rootVersion != version {
			return fmt.Errorf("%s/go.mod requires %s %s, want %s", dir, rootModule, rootVersion, version)
		}
		for _, replacement := range mod.Replace {
			if replacement.Old.Path == rootModule {
				return fmt.Errorf("%s/go.mod must not replace %s for a release", dir, rootModule)
			}
		}
		for _, other := range modules {
			otherPath := modulePath(other)
			for _, requirement := range mod.Require {
				if requirement.Path == otherPath {
					return fmt.Errorf("%s/go.mod requires %s; a listed module may require only the root module", dir, otherPath)
				}
			}
			for _, replacement := range mod.Replace {
				if replacement.Old.Path == otherPath {
					return fmt.Errorf("%s/go.mod replaces %s; a listed module may require only the root module", dir, otherPath)
				}
			}
		}
	}
	return nil
}

func checkCandidate(repoRoot, version string, modules []string) error {
	tmp, tempErr := os.MkdirTemp("", "credo-release-gate-")
	if tempErr != nil {
		return fmt.Errorf("create temporary directory: %w", tempErr)
	}
	defer os.RemoveAll(tmp)

	repo := filepath.Join(tmp, "credo")
	consumer := filepath.Join(tmp, "consumer")
	if err := os.MkdirAll(consumer, 0o755); err != nil {
		return fmt.Errorf("create consumer directory: %w", err)
	}

	sourceHead, headErr := output(repoRoot, nil, "git", "rev-parse", "HEAD")
	if headErr != nil {
		return fmt.Errorf("resolve candidate HEAD: %w", headErr)
	}
	if err := command("", nil, "git", "clone", "--quiet", "--no-hardlinks", "--no-checkout", repoRoot, repo); err != nil {
		return fmt.Errorf("clone candidate HEAD: %w", err)
	}
	gitEnv := repositoryGitEnv(repo)
	if err := command(repo, gitEnv, "git", "checkout", "--quiet", "--detach", sourceHead); err != nil {
		return fmt.Errorf("check out candidate HEAD: %w", err)
	}
	if err := command(repo, gitEnv, "git", "config", "user.name", "Credo release gate"); err != nil {
		return err
	}
	if err := command(repo, gitEnv, "git", "config", "user.email", "release-gate@credo.invalid"); err != nil {
		return err
	}

	for _, dir := range modules {
		moduleDir := filepath.Join(repo, filepath.FromSlash(dir))
		if err := command(moduleDir, nil, "go", "mod", "edit", "-require="+rootModule+"@"+version); err != nil {
			return fmt.Errorf("set candidate root requirement of %s: %w", dir, err)
		}
		if err := command(moduleDir, nil, "go", "mod", "edit", "-dropreplace="+rootModule); err != nil {
			return fmt.Errorf("drop candidate root replacement of %s: %w", dir, err)
		}
		if err := command(repo, gitEnv, "git", "add", dir+"/go.mod"); err != nil {
			return err
		}
	}
	if _, err := commitStagedChanges(repo, "chore: prepare synthetic release "+version); err != nil {
		return err
	}
	if err := setCandidateTags(repo, version, modules); err != nil {
		return err
	}

	consumerMod, consumerMain := consumerSource(version, modules)
	if err := os.WriteFile(filepath.Join(consumer, "go.mod"), []byte(consumerMod), 0o644); err != nil {
		return fmt.Errorf("write consumer go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(consumer, "main.go"), []byte(consumerMain), 0o644); err != nil {
		return fmt.Errorf("write consumer main.go: %w", err)
	}

	repoURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(repo)}).String()
	env := candidateEnvironment(tmp, repoURL)
	if err := command(consumer, env, "go", "mod", "tidy"); err != nil {
		return fmt.Errorf("resolve replace-free consumer: %w", err)
	}
	if err := command(consumer, env, "go", "build", "./..."); err != nil {
		return fmt.Errorf("build replace-free consumer: %w", err)
	}

	paths := []string{rootModule}
	for _, dir := range modules {
		paths = append(paths, modulePath(dir))
	}
	for _, path := range paths {
		state, err := output(consumer, env, "go", "list", "-m", "-f", "{{.Version}} {{if .Replace}}replace{{end}}", path)
		if err != nil {
			return fmt.Errorf("inspect resolved module %s: %w", path, err)
		}
		if state != version {
			return fmt.Errorf("consumer resolved %s as %q, want %q without replace", path, state, version)
		}
	}

	fmt.Printf("release gate: external consumer built %s %s without replace\n", strings.Join(paths[1:], ", "), version)
	return nil
}

// consumerSource returns the go.mod and main.go of the synthetic consumer: it
// requires every nested module at version and imports the package at each
// module's directory, so the build compiles each one as the tags publish it.
func consumerSource(version string, modules []string) (goMod, mainGo string) {
	var mod, imports strings.Builder
	mod.WriteString("module credo.release.gate/consumer\n\ngo 1.27\n\nrequire (\n")
	for _, dir := range modules {
		fmt.Fprintf(&mod, "\t%s %s\n", modulePath(dir), version)
		fmt.Fprintf(&imports, "\t_ %q\n", modulePath(dir))
	}
	mod.WriteString(")\n")
	return mod.String(), "package main\n\nimport (\n" + imports.String() + ")\n\nfunc main() {}\n"
}

func commitStagedChanges(repo, message string) (bool, error) {
	gitEnv := repositoryGitEnv(repo)
	cmd := exec.Command("git", "diff", "--cached", "--quiet")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), gitEnv...)
	raw, err := cmd.CombinedOutput()
	if err == nil {
		return false, nil
	}

	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 1 {
		detail := strings.TrimSpace(string(raw))
		if detail != "" {
			return false, fmt.Errorf("inspect staged release changes: %s: %w", detail, err)
		}
		return false, fmt.Errorf("inspect staged release changes: %w", err)
	}

	if err := command(repo, gitEnv, "git", "commit", "--quiet", "-m", message); err != nil {
		return false, fmt.Errorf("commit synthetic release: %w", err)
	}
	return true, nil
}

func setCandidateTags(repo, version string, modules []string) error {
	if err := setSyntheticTag(repo, version); err != nil {
		return fmt.Errorf("tag synthetic root module: %w", err)
	}
	for _, dir := range modules {
		if err := setSyntheticTag(repo, dir+"/"+version); err != nil {
			return fmt.Errorf("tag synthetic %s module: %w", dir, err)
		}
	}
	return nil
}

// setSyntheticTag points tag at the temporary clone's HEAD. The invariant the
// gate relies on: before consumer resolution begins, the requested-version tags
// of the root and of every nested module point at the exact synthetic HEAD,
// whether or not the tag existed before and whether or not preparing the
// candidate produced a new commit. Rejected alternatives: skipping a tag that
// already exists can validate the wrong candidate through a stale tag; a
// --no-tags clone keeps the invariant only indirectly, tied to clone depth,
// object reachability and future clone mechanics; git tag -f moves the tag
// less directly than git update-ref and prints a needless force-update
// warning.
func setSyntheticTag(repo, tag string) error {
	return command(repo, repositoryGitEnv(repo), "git", "update-ref", "refs/tags/"+tag, "HEAD")
}

// repositoryGitEnv confines git's repository discovery to repo: a command run
// in repo acts on the repository rooted there or fails. The gate commits, tags
// and configures a throwaway clone; without the bound, a directory that is not
// a repository root resolves to whichever work tree contains it, and those
// writes land there. An inherited GIT_DIR still takes precedence.
func repositoryGitEnv(repo string) []string {
	if abs, err := filepath.Abs(repo); err == nil {
		repo = abs
	}
	return []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo)}
}

// candidateEnvironment is the environment of the synthetic consumer's go
// commands. Credo's modules resolve only from the temporary clone: git
// rewrites the repository URL to it, GONOPROXY makes the go command fetch them
// directly and never through the proxy, and GONOSUMDB exempts them from the
// checksum database, which cannot know the clone's versions. Every other
// module comes from the module proxy and is checked against the checksum
// database, so the gate reaches the Go module mirror and checksum database
// and no third-party module's own host. Rejected alternatives: GOPROXY=direct
// fetched every module from its own host, so one unreachable vanity host
// failed the gate; a direct fallback after the proxy would resolve a Credo
// module that GONOPROXY stopped matching from the clone once the proxy missed
// it, so the loss would show only when the proxy held a published copy of the
// requested version and the gate checked that copy instead of the candidate.
func candidateEnvironment(tmp, repoURL string) []string {
	return []string{
		"GOPROXY=https://proxy.golang.org",
		"GONOPROXY=github.com/credo-go/credo*",
		"GONOSUMDB=github.com/credo-go/credo*",
		"GOSUMDB=sum.golang.org",
		"GOMODCACHE=" + filepath.Join(tmp, "gomodcache"),
		"GOCACHE=" + filepath.Join(tmp, "gocache"),
		"GOWORK=off",
		"GOFLAGS=",
		"GIT_ALLOW_PROTOCOL=file:https",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url." + repoURL + ".insteadOf",
		"GIT_CONFIG_VALUE_0=https://github.com/credo-go/credo",
	}
}

func command(dir string, extraEnv []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func output(dir string, extraEnv []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w", strings.TrimSpace(string(raw)), err)
	}
	return strings.TrimSpace(string(raw)), nil
}
