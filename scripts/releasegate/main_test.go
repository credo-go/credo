package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIsCanonicalVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    bool
	}{
		{name: "stable", version: "v0.1.0", want: true},
		{name: "prerelease", version: "v0.1.0-beta.1", want: true},
		{name: "default candidate", version: defaultCandidateVersion, want: true},
		{name: "numeric zero prerelease", version: "v1.2.3-0", want: true},
		{name: "alphanumeric leading zero", version: "v1.2.3-01alpha", want: true},
		{name: "build metadata", version: "v1.2.3+build.1", want: false},
		{name: "prerelease with build metadata", version: "v1.2.3-beta.1+build", want: false},
		{name: "empty prerelease", version: "v1.2.3-", want: false},
		{name: "empty prerelease identifier", version: "v1.2.3-beta..1", want: false},
		{name: "leading empty prerelease identifier", version: "v1.2.3-.beta", want: false},
		{name: "trailing empty prerelease identifier", version: "v1.2.3-beta.", want: false},
		{name: "numeric prerelease leading zero", version: "v1.2.3-beta.01", want: false},
		{name: "major leading zero", version: "v01.2.3", want: false},
		{name: "minor leading zero", version: "v1.02.3", want: false},
		{name: "patch leading zero", version: "v1.2.03", want: false},
		{name: "missing prefix", version: "1.2.3", want: false},
		{name: "extra core identifier", version: "v1.2.3.4", want: false},
		{name: "invalid prerelease character", version: "v1.2.3-beta_1", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isCanonicalVersion(tt.version); got != tt.want {
				t.Fatalf("isCanonicalVersion(%q) = %t, want %t", tt.version, got, tt.want)
			}
		})
	}
}

func TestRunArgumentValidation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "no arguments", args: nil, wantErr: "usage:"},
		{name: "too many arguments", args: []string{"candidate", "v0.1.0", "extra"}, wantErr: "usage:"},
		{name: "unknown mode", args: []string{"frobnicate"}, wantErr: `unknown mode "frobnicate"`},
		{name: "prepared without version", args: []string{"prepared"}, wantErr: "prepared mode requires"},
		{name: "tidy with version", args: []string{"tidy", "v0.1.0"}, wantErr: "tidy mode does not accept"},
		{name: "workspace with version", args: []string{"workspace", "v0.1.0"}, wantErr: "workspace mode does not accept"},
		{name: "candidate without v prefix", args: []string{"candidate", "1.2.3"}, wantErr: "must be canonical semver"},
		{name: "candidate with build metadata", args: []string{"candidate", "v1.2.3+build.1"}, wantErr: "must be canonical semver"},
		{name: "prepared with leading zero", args: []string{"prepared", "v01.2.3"}, wantErr: "must be canonical semver"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(tt.args)
			if err == nil {
				t.Fatalf("run(%q) succeeded, want error containing %q", tt.args, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("run(%q) error = %q, want it to contain %q", tt.args, err, tt.wantErr)
			}
		})
	}
}

func TestCheckPreparedModules(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not available")
	}
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "toxic-go.work"))
	t.Setenv("GOFLAGS", "-mod=vendor")

	t.Run("prepared module passes", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "", false)

		if err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb"}); err != nil {
			t.Fatalf("check prepared module: %v", err)
		}
	})

	t.Run("version mismatch fails", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.10.0", "", false)

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "want v0.11.0") {
			t.Fatalf("error = %v, want root-requirement mismatch", err)
		}
	})

	t.Run("missing root requirement fails", func(t *testing.T) {
		repo := t.TempDir()
		sqldbDir := filepath.Join(repo, "store", "sqldb")
		if err := os.MkdirAll(sqldbDir, 0o755); err != nil {
			t.Fatalf("create store/sqldb: %v", err)
		}
		mustWriteFile(t, filepath.Join(sqldbDir, "go.mod"), "module "+modulePath("store/sqldb")+"\n\ngo 1.27\n")

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "want v0.11.0") {
			t.Fatalf("error = %v, want root-requirement mismatch", err)
		}
	})

	t.Run("leftover bootstrap replacement fails", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "replace "+rootModule+" => ../..\n", false)

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "must not replace") {
			t.Fatalf("error = %v, want replacement rejection", err)
		}
	})

	t.Run("leftover foreign replacement fails", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "replace "+rootModule+" v0.11.0 => "+rootModule+" v0.10.0\n", false)

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "must not replace") {
			t.Fatalf("error = %v, want replacement rejection", err)
		}
	})

	t.Run("every listed module passes", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "", false)
		writeNestedModule(t, repo, "second", "v0.11.0", "", false)

		if err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb", "second"}); err != nil {
			t.Fatalf("check prepared modules: %v", err)
		}
	})

	t.Run("a later listed module is checked", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "", false)
		writeNestedModule(t, repo, "second", "v0.10.0", "", false)

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb", "second"})
		if err == nil || !strings.Contains(err.Error(), "second/go.mod requires") || !strings.Contains(err.Error(), "want v0.11.0") {
			t.Fatalf("error = %v, want the second module's root-requirement mismatch", err)
		}
	})

	t.Run("a listed module requiring another fails", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "", false)
		writeNestedModule(t, repo, "second", "v0.11.0", "require "+modulePath("store/sqldb")+" v0.11.0\n", false)

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb", "second"})
		if err == nil || !strings.Contains(err.Error(), "may require only the root module") {
			t.Fatalf("error = %v, want listed-module dependency rejection", err)
		}
	})

	t.Run("a listed module replacing another fails", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.11.0", "", false)
		writeNestedModule(t, repo, "second", "v0.11.0", "replace "+modulePath("store/sqldb")+" => ../store/sqldb\n", false)

		err := checkPreparedModules(repo, "v0.11.0", []string{"store/sqldb", "second"})
		if err == nil || !strings.Contains(err.Error(), "may require only the root module") {
			t.Fatalf("error = %v, want listed-module replacement rejection", err)
		}
	})
}

func TestReadModuleFileErrors(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not available")
	}

	t.Run("missing module file", func(t *testing.T) {
		_, err := readModuleFile(t.TempDir(), "store/sqldb")
		if err == nil || !strings.Contains(err.Error(), "read store/sqldb/go.mod") {
			t.Fatalf("error = %v, want read failure", err)
		}
	})

	t.Run("malformed module file", func(t *testing.T) {
		repo := t.TempDir()
		sqldbDir := filepath.Join(repo, "store", "sqldb")
		if err := os.MkdirAll(sqldbDir, 0o755); err != nil {
			t.Fatalf("create store/sqldb: %v", err)
		}
		mustWriteFile(t, filepath.Join(sqldbDir, "go.mod"), "not a module file\n")

		_, err := readModuleFile(repo, "store/sqldb")
		if err == nil || !strings.Contains(err.Error(), "read store/sqldb/go.mod") {
			t.Fatalf("error = %v, want read failure", err)
		}
	})
}

func TestCommitStagedChanges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	repo := t.TempDir()
	mustCommand(t, repo, "git", "init", "--quiet")
	mustCommand(t, repo, "git", "config", "user.name", "Credo release gate test")
	mustCommand(t, repo, "git", "config", "user.email", "release-gate-test@credo.invalid")

	tracked := filepath.Join(repo, "tracked.txt")
	if err := os.WriteFile(tracked, []byte("initial\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	mustCommand(t, repo, "git", "add", "tracked.txt")
	mustCommand(t, repo, "git", "commit", "--quiet", "-m", "initial")

	t.Run("no staged changes keeps HEAD", func(t *testing.T) {
		before := mustOutput(t, repo, "git", "rev-parse", "HEAD")

		committed, err := commitStagedChanges(repo, "synthetic release")
		if err != nil {
			t.Fatalf("commit staged changes: %v", err)
		}
		if committed {
			t.Fatal("commitStagedChanges reported a commit for a clean index")
		}
		after := mustOutput(t, repo, "git", "rev-parse", "HEAD")
		if after != before {
			t.Fatalf("HEAD changed from %s to %s", before, after)
		}
	})

	t.Run("staged changes create one commit", func(t *testing.T) {
		before := mustOutput(t, repo, "git", "rev-parse", "HEAD")
		if err := os.WriteFile(tracked, []byte("prepared\n"), 0o644); err != nil {
			t.Fatalf("write prepared file: %v", err)
		}
		mustCommand(t, repo, "git", "add", "tracked.txt")

		committed, err := commitStagedChanges(repo, "synthetic release")
		if err != nil {
			t.Fatalf("commit staged changes: %v", err)
		}
		if !committed {
			t.Fatal("commitStagedChanges did not report the staged commit")
		}
		after := mustOutput(t, repo, "git", "rev-parse", "HEAD")
		if after == before {
			t.Fatalf("HEAD remained at %s", before)
		}
		if status := mustOutput(t, repo, "git", "status", "--porcelain"); status != "" {
			t.Fatalf("repository is not clean after commit: %q", status)
		}
	})

	t.Run("git inspection errors are returned", func(t *testing.T) {
		committed, err := commitStagedChanges(t.TempDir(), "synthetic release")
		if err == nil {
			t.Fatal("commitStagedChanges succeeded outside a git repository")
		}
		if committed {
			t.Fatal("commitStagedChanges reported a commit after git inspection failed")
		}
		if !strings.Contains(err.Error(), "inspect staged release changes") {
			t.Fatalf("error = %q, want staged-change inspection context", err)
		}
	})
}

func TestCandidateTagsFollowHEAD(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	const version = "v0.11.0"
	moduleLists := map[string][]string{
		"one nested module":  {"store/sqldb"},
		"two nested modules": {"store/sqldb", "second"},
	}
	tests := []struct {
		name        string
		prepareHEAD func(*testing.T, string) string
		wantCommit  bool
	}{
		{
			name: "synthetic commit",
			prepareHEAD: func(t *testing.T, repo string) string {
				mustWriteFile(t, filepath.Join(repo, "tracked.txt"), "synthetic\n")
				mustCommand(t, repo, "git", "add", "tracked.txt")
				return mustOutput(t, repo, "git", "rev-parse", "HEAD")
			},
			wantCommit: true,
		},
		{
			name: "no-op recovery",
			prepareHEAD: func(t *testing.T, repo string) string {
				mustWriteFile(t, filepath.Join(repo, "tracked.txt"), "prepared\n")
				mustCommand(t, repo, "git", "add", "tracked.txt")
				mustCommand(t, repo, "git", "commit", "--quiet", "-m", "prepared release")
				return mustOutput(t, repo, "git", "rev-parse", "HEAD")
			},
			wantCommit: false,
		},
	}

	for listName, modules := range moduleLists {
		for _, tt := range tests {
			t.Run(listName+"/"+tt.name, func(t *testing.T) {
				repo := writeTaggedGitFixture(t, version, modules)
				beforeCommit := tt.prepareHEAD(t, repo)

				committed, err := commitStagedChanges(repo, "synthetic release")
				if err != nil {
					t.Fatalf("commit staged changes: %v", err)
				}
				if committed != tt.wantCommit {
					t.Fatalf("commitStagedChanges committed = %t, want %t", committed, tt.wantCommit)
				}
				head := mustOutput(t, repo, "git", "rev-parse", "HEAD")
				if tt.wantCommit && head == beforeCommit {
					t.Fatalf("synthetic commit left HEAD at %s", head)
				}
				if !tt.wantCommit && head != beforeCommit {
					t.Fatalf("no-op changed HEAD from %s to %s", beforeCommit, head)
				}

				for range 2 {
					if err := setCandidateTags(repo, version, modules); err != nil {
						t.Fatalf("set candidate tags: %v", err)
					}
					assertTagCommit(t, repo, version, head)
					for _, dir := range modules {
						assertTagCommit(t, repo, dir+"/"+version, head)
					}
				}
			})
		}
	}
}

func TestCandidateTagErrorContext(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	t.Run("root tag", func(t *testing.T) {
		err := setCandidateTags(t.TempDir(), "v0.11.0", nestedModules)
		if err == nil || !strings.Contains(err.Error(), "tag synthetic root module") {
			t.Fatalf("error = %v, want root tag context", err)
		}
	})

	// A tag named after a module directory's first element blocks the module
	// tags beneath it, since a ref cannot be both a file and a directory.
	t.Run("nested tag", func(t *testing.T) {
		repo := writeTaggedGitFixture(t, "store", nil)
		err := setCandidateTags(repo, "v0.11.0", []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "tag synthetic store/sqldb module") {
			t.Fatalf("error = %v, want store/sqldb tag context", err)
		}
	})

	t.Run("later nested tag", func(t *testing.T) {
		repo := writeTaggedGitFixture(t, "second", nil)
		err := setCandidateTags(repo, "v0.11.0", []string{"store/sqldb", "second/inner"})
		if err == nil || !strings.Contains(err.Error(), "tag synthetic second/inner module") {
			t.Fatalf("error = %v, want second/inner tag context", err)
		}
	})
}

// TestGitWritesStayInTheGivenRepository pins that the gate commits and tags
// the repository rooted at the directory it is given, never one that merely
// contains that directory. A test's temporary directory lies inside the
// developer's checkout when GOTMPDIR does (testing.T.TempDir honors it), and
// the synthetic release tags used to land on the checkout.
func TestGitWritesStayInTheGivenRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	outer := writeTaggedGitFixture(t, "v0.10.0", nestedModules)
	nested := filepath.Join(outer, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatalf("create nested directory: %v", err)
	}
	mustWriteFile(t, filepath.Join(outer, "tracked.txt"), "staged\n")
	mustCommand(t, outer, "git", "add", "tracked.txt")
	head := mustOutput(t, outer, "git", "rev-parse", "HEAD")

	committed, err := commitStagedChanges(nested, "synthetic release")
	if err == nil || !strings.Contains(err.Error(), "inspect staged release changes") {
		t.Fatalf("commitStagedChanges(nested) error = %v, want staged-change inspection failure", err)
	}
	if committed {
		t.Fatal("commitStagedChanges reported a commit for a directory that is not a repository root")
	}
	err = setCandidateTags(nested, "v0.11.0", nestedModules)
	if err == nil || !strings.Contains(err.Error(), "tag synthetic root module") {
		t.Fatalf("setCandidateTags(nested) error = %v, want root tag failure", err)
	}

	if got := mustOutput(t, outer, "git", "rev-parse", "HEAD"); got != head {
		t.Fatalf("enclosing repository HEAD moved from %s to %s", head, got)
	}
	if tags := mustOutput(t, outer, "git", "tag", "--list", "*v0.11.0"); tags != "" {
		t.Fatalf("enclosing repository gained tags %q", tags)
	}
	if staged := mustOutput(t, outer, "git", "diff", "--cached", "--name-only"); staged != "tracked.txt" {
		t.Fatalf("enclosing repository staged files = %q, want tracked.txt", staged)
	}
}

func TestCheckCandidateRecoversExistingTags(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not available")
	}

	const version = "v0.11.0"
	for name, modules := range map[string][]string{
		"one nested module":  {"store/sqldb"},
		"two nested modules": {"store/sqldb", "second"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := writeCandidateRecoveryFixture(t, version, modules)
			if err := checkCandidate(repo, version, modules); err != nil {
				t.Fatalf("check candidate with inherited release tags: %v", err)
			}
		})
	}
}

func TestConsumerSource(t *testing.T) {
	goMod, mainGo := consumerSource("v0.11.0", []string{"store/sqldb", "second"})

	wantMod := "module credo.release.gate/consumer\n\ngo 1.27\n\nrequire (\n" +
		"\t" + rootModule + "/store/sqldb v0.11.0\n" +
		"\t" + rootModule + "/second v0.11.0\n" +
		")\n"
	if goMod != wantMod {
		t.Fatalf("consumer go.mod =\n%s\nwant\n%s", goMod, wantMod)
	}
	wantMain := "package main\n\nimport (\n" +
		"\t_ \"" + rootModule + "/store/sqldb\"\n" +
		"\t_ \"" + rootModule + "/second\"\n" +
		")\n\nfunc main() {}\n"
	if mainGo != wantMain {
		t.Fatalf("consumer main.go =\n%s\nwant\n%s", mainGo, wantMain)
	}
}

func TestRootRelativePath(t *testing.T) {
	for dir, want := range map[string]string{
		"second":         "..",
		"store/sqldb":    "../..",
		"store/sql/next": "../../..",
	} {
		if got := rootRelativePath(dir); got != want {
			t.Errorf("rootRelativePath(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestCandidateEnvironmentIsolatesGoCaches(t *testing.T) {
	tmp := t.TempDir()
	globalModuleCache := filepath.Join(t.TempDir(), "global-modcache")
	globalBuildCache := filepath.Join(t.TempDir(), "global-gocache")
	t.Setenv("GOMODCACHE", globalModuleCache)
	t.Setenv("GOCACHE", globalBuildCache)
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "toxic-go.work"))
	t.Setenv("GOFLAGS", "-mod=vendor")

	env := candidateEnvironment(tmp, "file:///candidate")
	wantModuleCache := filepath.Join(tmp, "gomodcache")
	wantBuildCache := filepath.Join(tmp, "gocache")

	if got := mustOutputWithEnv(t, "", env, "go", "env", "GOMODCACHE"); got != wantModuleCache {
		t.Fatalf("GOMODCACHE = %q, want %q", got, wantModuleCache)
	}
	if got := mustOutputWithEnv(t, "", env, "go", "env", "GOCACHE"); got != wantBuildCache {
		t.Fatalf("GOCACHE = %q, want %q", got, wantBuildCache)
	}
	if got := mustOutputWithEnv(t, "", env, "go", "env", "GOWORK"); got != "off" {
		t.Fatalf("GOWORK = %q, want %q", got, "off")
	}
	if got := mustOutputWithEnv(t, "", env, "go", "env", "GOFLAGS"); got != "" {
		t.Fatalf("GOFLAGS = %q, want empty", got)
	}
}

func TestCandidateEnvironmentFetchesOnlyCredoDirectly(t *testing.T) {
	t.Setenv("GOPROXY", "direct")
	// GOPRIVATE is the default of GONOPROXY and GONOSUMDB: "*" would fetch
	// every module directly and check none against the checksum database.
	t.Setenv("GOPRIVATE", "*")
	t.Setenv("GOSUMDB", "off")

	env := candidateEnvironment(t.TempDir(), "file:///candidate")
	want := map[string]string{
		// No direct fallback: a Credo module that GONOPROXY missed must fail
		// to resolve, not reach the clone after a proxy miss.
		"GOPROXY":   "https://proxy.golang.org",
		"GONOPROXY": "github.com/credo-go/credo*",
		"GONOSUMDB": "github.com/credo-go/credo*",
		"GOSUMDB":   "sum.golang.org",
	}
	for _, name := range []string{"GOPROXY", "GONOPROXY", "GONOSUMDB", "GOSUMDB"} {
		if got := mustOutputWithEnv(t, "", env, "go", "env", name); got != want[name] {
			t.Errorf("%s = %q, want %q", name, got, want[name])
		}
	}
}

func TestTidyNestedModules(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not available")
	}
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "toxic-go.work"))
	t.Setenv("GOFLAGS", "-mod=vendor")

	t.Run("adds and removes a temporary replacement", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.2.0", "", false)

		if err := tidyNestedModules(repo, []string{"store/sqldb"}); err != nil {
			t.Fatalf("tidy store/sqldb: %v", err)
		}
		assertRootReplacement(t, repo, "")
	})

	t.Run("preserves the bootstrap replacement", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.0.0", "replace "+rootModule+" => ../..\n", false)

		if err := tidyNestedModules(repo, []string{"store/sqldb"}); err != nil {
			t.Fatalf("tidy store/sqldb: %v", err)
		}
		assertRootReplacement(t, repo, "../..")
	})

	t.Run("rejects an unexpected replacement", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.2.0", "replace "+rootModule+" => ../unexpected\n", false)

		err := tidyNestedModules(repo, []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "unexpected replacement") {
			t.Fatalf("error = %v, want unexpected replacement", err)
		}
	})

	t.Run("removes the temporary replacement after tidy fails", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.2.0", "", true)

		err := tidyNestedModules(repo, []string{"store/sqldb"})
		if err == nil || !strings.Contains(err.Error(), "tidy store/sqldb") {
			t.Fatalf("error = %v, want tidy failure", err)
		}
		assertRootReplacement(t, repo, "")
	})

	t.Run("tidies every listed module", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.2.0", "", false)
		writeNestedModule(t, repo, "second", "v0.0.0", "replace "+rootModule+" => ..\n", false)

		if err := tidyNestedModules(repo, []string{"store/sqldb", "second"}); err != nil {
			t.Fatalf("tidy nested modules: %v", err)
		}
		assertRootReplacement(t, repo, "")
		assertModuleRootReplacement(t, repo, "second", "..")
	})

	t.Run("a later listed module's failure is reported", func(t *testing.T) {
		repo := writeTidyFixture(t, "v0.2.0", "", false)
		writeNestedModule(t, repo, "second", "v0.2.0", "", true)

		err := tidyNestedModules(repo, []string{"store/sqldb", "second"})
		if err == nil || !strings.Contains(err.Error(), "tidy second") {
			t.Fatalf("error = %v, want the second module's tidy failure", err)
		}
		assertModuleRootReplacement(t, repo, "second", "")
	})
}

func TestCreateInTreeWorkspace(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not available")
	}
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "toxic-go.work"))
	t.Setenv("GOFLAGS", "-mod=vendor")

	tests := []struct {
		name         string
		rootVersion  string
		replacement  string
		second       string // root version the module in "second" requires; "" for no such module
		wantReplaced []string
	}{
		{name: "prepared module", rootVersion: "v0.2.0", wantReplaced: []string{"v0.2.0"}},
		{name: "bootstrap module", rootVersion: "v0.0.0", replacement: "replace " + rootModule + " => ../..\n", wantReplaced: []string{"v0.0.0"}},
		{name: "two modules, one root version", rootVersion: "v0.2.0", second: "v0.2.0", wantReplaced: []string{"v0.2.0"}},
		{name: "two modules, two root versions", rootVersion: "v0.2.0", second: "v0.0.0", wantReplaced: []string{"v0.0.0", "v0.2.0"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := writeTidyFixture(t, tt.rootVersion, tt.replacement, false)
			modules := []string{"store/sqldb"}
			if tt.second != "" {
				writeNestedModule(t, repo, "second", tt.second, "", false)
				modules = append(modules, "second")
			}
			if err := createInTreeWorkspace(repo, modules); err != nil {
				t.Fatalf("create workspace: %v", err)
			}

			workFile := filepath.Join(repo, "go.work")
			workspaceEnvironment := []string{"GOWORK=" + workFile, "GOFLAGS="}
			for _, dir := range modules {
				listed := mustOutputWithEnv(t, filepath.Join(repo, filepath.FromSlash(dir)), workspaceEnvironment, "go", "list", "-m", "all")
				for _, want := range append([]string{rootModule}, modulePathsOf(modules)...) {
					if !strings.Contains(listed, want) {
						t.Fatalf("workspace module list from %s does not contain %s:\n%s", dir, want, listed)
					}
				}
			}

			raw := mustOutputWithEnv(t, repo, workspaceEnvironment, "go", "work", "edit", "-json")
			var work struct {
				Replace []struct {
					Old struct {
						Path    string
						Version string
					}
					New struct {
						Path string
					}
				}
			}
			if err := json.Unmarshal([]byte(raw), &work); err != nil {
				t.Fatalf("decode go.work: %v", err)
			}
			var replaced []string
			for _, replacement := range work.Replace {
				if replacement.Old.Path != rootModule || replacement.New.Path != "." {
					t.Fatalf("workspace replacement %#v, want %s => .", replacement, rootModule)
				}
				replaced = append(replaced, replacement.Old.Version)
			}
			slices.Sort(replaced)
			if !slices.Equal(replaced, tt.wantReplaced) {
				t.Fatalf("workspace replaces root versions %q, want %q", replaced, tt.wantReplaced)
			}

			if err := createInTreeWorkspace(repo, modules); err == nil || !strings.Contains(err.Error(), "go.work already exists") {
				t.Fatalf("second create error = %v, want existing-workspace refusal", err)
			}
		})
	}
}

// writeTidyFixture writes a root module and the store/sqldb module that
// requires it.
func writeTidyFixture(t *testing.T, rootVersion, replacement string, brokenImport bool) string {
	t.Helper()

	repo := t.TempDir()
	mustWriteFile(t, filepath.Join(repo, "go.mod"), "module "+rootModule+"\n\ngo 1.27\n")
	mustWriteFile(t, filepath.Join(repo, "credo.go"), "package credo\n\nconst Version = \"fixture\"\n")
	writeNestedModule(t, repo, "store/sqldb", rootVersion, replacement, brokenImport)
	return repo
}

// writeNestedModule writes a nested module in dir that requires the root
// module at rootVersion; extra is appended to its go.mod.
func writeNestedModule(t *testing.T, repo, dir, rootVersion, extra string, brokenImport bool) {
	t.Helper()

	moduleDir := filepath.Join(repo, filepath.FromSlash(dir))
	if err := os.MkdirAll(moduleDir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	mustWriteFile(t, filepath.Join(moduleDir, "go.mod"), "module "+modulePath(dir)+"\n\ngo 1.27\n\nrequire "+rootModule+" "+rootVersion+"\n\n"+extra)

	importPath := rootModule
	if brokenImport {
		importPath += "/missing"
	}
	mustWriteFile(t, filepath.Join(moduleDir, "nested.go"), "package "+path.Base(dir)+"\n\nimport credo \""+importPath+"\"\n\nvar _ = credo.Version\n")
}

func modulePathsOf(modules []string) []string {
	paths := make([]string, 0, len(modules))
	for _, dir := range modules {
		paths = append(paths, modulePath(dir))
	}
	return paths
}

// writeTaggedGitFixture returns a repository whose one commit carries the tag
// version and, for each module, the tag <dir>/<version>.
func writeTaggedGitFixture(t *testing.T, version string, modules []string) string {
	t.Helper()

	repo := t.TempDir()
	mustCommand(t, repo, "git", "init", "--quiet")
	mustCommand(t, repo, "git", "config", "user.name", "Credo release gate test")
	mustCommand(t, repo, "git", "config", "user.email", "release-gate-test@credo.invalid")
	mustWriteFile(t, filepath.Join(repo, "tracked.txt"), "initial\n")
	mustCommand(t, repo, "git", "add", "tracked.txt")
	mustCommand(t, repo, "git", "commit", "--quiet", "-m", "initial")
	mustCommand(t, repo, "git", "tag", "-a", version, "-m", "stale root release")
	for _, dir := range modules {
		mustCommand(t, repo, "git", "tag", "-a", dir+"/"+version, "-m", "stale "+dir+" release")
	}
	return repo
}

// writeCandidateRecoveryFixture returns a repository whose release tags
// already exist on a stale commit whose nested packages do not compile, and
// whose HEAD holds the prepared release. The candidate build passes only if
// every tag is moved to the synthetic HEAD before the consumer resolves it.
func writeCandidateRecoveryFixture(t *testing.T, version string, modules []string) string {
	t.Helper()

	repo := t.TempDir()
	mustCommand(t, repo, "git", "init", "--quiet")
	mustCommand(t, repo, "git", "config", "user.name", "Credo release gate test")
	mustCommand(t, repo, "git", "config", "user.email", "release-gate-test@credo.invalid")

	mustWriteFile(t, filepath.Join(repo, "go.mod"), "module "+rootModule+"\n\ngo 1.27\n")
	mustWriteFile(t, filepath.Join(repo, "credo.go"), "package credo\n\nconst Version = \"fixture\"\n")
	for _, dir := range modules {
		moduleDir := filepath.Join(repo, filepath.FromSlash(dir))
		if err := os.MkdirAll(moduleDir, 0o755); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
		mustWriteFile(t, filepath.Join(moduleDir, "go.mod"), "module "+modulePath(dir)+"\n\ngo 1.27\n\nrequire "+rootModule+" "+version+"\n")
		mustWriteFile(t, filepath.Join(moduleDir, "nested.go"), "package "+path.Base(dir)+"\n\nvar _ = undefinedInTheStaleRelease\n")
	}
	mustCommand(t, repo, "git", "add", ".")
	mustCommand(t, repo, "git", "commit", "--quiet", "-m", "stale release")
	mustCommand(t, repo, "git", "tag", "-a", version, "-m", "stale root release")
	for _, dir := range modules {
		mustCommand(t, repo, "git", "tag", "-a", dir+"/"+version, "-m", "stale "+dir+" release")
	}

	for _, dir := range modules {
		mustWriteFile(t, filepath.Join(repo, filepath.FromSlash(dir), "nested.go"), "package "+path.Base(dir)+"\n\nconst Prepared = true\n")
	}
	mustCommand(t, repo, "git", "add", ".")
	mustCommand(t, repo, "git", "commit", "--quiet", "-m", "prepare release")
	return repo
}

func assertTagCommit(t *testing.T, repo, tag, want string) {
	t.Helper()
	if got := mustOutput(t, repo, "git", "rev-parse", tag+"^{commit}"); got != want {
		t.Fatalf("tag %s points to %s, want %s", tag, got, want)
	}
}

func assertRootReplacement(t *testing.T, repo, wantPath string) {
	t.Helper()
	assertModuleRootReplacement(t, repo, "store/sqldb", wantPath)
}

func assertModuleRootReplacement(t *testing.T, repo, dir, wantPath string) {
	t.Helper()

	raw := mustOutputWithEnv(t, filepath.Join(repo, filepath.FromSlash(dir)), isolatedGoEnvironment, "go", "mod", "edit", "-json")
	var mod moduleFile
	if err := json.Unmarshal([]byte(raw), &mod); err != nil {
		t.Fatalf("decode go.mod: %v", err)
	}

	gotPath := ""
	for _, replacement := range mod.Replace {
		if replacement.Old.Path == rootModule {
			gotPath = replacement.New.Path
		}
	}
	if gotPath != wantPath {
		t.Fatalf("%s root replacement path = %q, want %q", dir, gotPath, wantPath)
	}
}

func mustWriteFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustCommand(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %s: %v", name, args, raw, err)
	}
}

func mustOutput(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	return mustOutputWithEnv(t, dir, nil, name, args...)
}

func mustOutputWithEnv(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	got, err := output(dir, env, name, args...)
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return got
}
