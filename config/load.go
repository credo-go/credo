package config

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Format constants for use with [LoadBytes].
const (
	FormatJSON = "json"
	FormatYAML = "yaml"
)

// bootstrapKeys are framework-internal keys that control loading behavior
// and must not leak into the merged configuration.
var bootstrapKeys = map[string]bool{
	"CREDO_ENV":      true,
	"CREDO_ENV_FILE": true,
}

// Load creates a Config instance and loads all configuration sources.
// Sources are merged in precedence order (lowest to highest):
//
//  1. Base config files — all found among candidates, merged in order
//  2. Env-specific files — config.{CREDO_ENV}.* when CREDO_ENV is set
//  3. .env file (CREDO_ENV_FILE or default ".env") — all entries loaded, no prefix filtering
//  4. Process environment variables (prefix-filtered, default "CREDO_")
//
// The .env file is read and parsed once: CREDO_ENV is taken from it before
// file loading (the process environment wins), and its entries are merged
// into the config tree after file loading.
//
// Layers 3 and 4 can be disabled entirely with [WithoutDotenv] and
// [WithoutProcessEnv]; each opt-out also removes its source's bootstrap keys
// (CREDO_ENV, CREDO_ENV_FILE) from consideration.
//
// Load is NOT concurrency-safe; call it once at startup.
//
// The returned *Config satisfies [RawConfig]; read a typed section with
// [Section.Decode], or pass it to credo.WithRawConfig as-is.
func Load(opts ...Option) (*Config, error) {
	c := newConfig(opts...)
	if err := c.opts.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	dotenv, err := c.readDotenv()
	if err != nil {
		return nil, fmt.Errorf("config: load .env: %w", err)
	}
	c.src.env = c.credoEnv(dotenv)
	if err := c.populate(dotenv); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.markStart()
	return c, nil
}

// LoadBytes creates a Config from raw bytes. After parsing, .env and
// environment variable layers are applied on top (same as [Load]).
// This is useful with go:embed to bundle config files in the binary.
//
//	//go:embed config.json
//	var configData []byte
//
//	rc, err := config.LoadBytes(configData, config.FormatJSON)
//
// The returned *Config satisfies [RawConfig]; read a typed section with
// [Section.Decode], or pass it to credo.WithRawConfig as-is.
func LoadBytes(data []byte, format string, opts ...Option) (*Config, error) {
	c := newConfig(opts...)
	if err := c.opts.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// Parse first so a malformed document fails before any .env I/O, and keep
	// a private copy so the caller's slice cannot change what Reload replays.
	if _, err := parseConfig(data, format); err != nil {
		return nil, fmt.Errorf("config: load bytes: %w", err)
	}
	c.src.bytes = slices.Clone(data)
	c.src.format = format
	dotenv, err := c.readDotenv()
	if err != nil {
		return nil, fmt.Errorf("config: load .env: %w", err)
	}
	if err := c.populate(dotenv); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.markStart()
	return c, nil
}

// markStart records the tree the first load built, against which a reload
// reports the keys that need a restart.
func (c *Config) markStart() {
	c.start = copyMap(c.data)
	c.startFiles = copyMap(c.files)
}

// populate fills the tree from the recorded source (embedded bytes or files
// under the fixed CREDO_ENV), then overlays the parsed .env pairs and the
// process environment. It is the single pipeline shared by Load, LoadBytes,
// and Reload; the caller resolves dotenv and adds the top-level error prefix.
func (c *Config) populate(dotenv map[string]string) error {
	if c.src.bytes != nil {
		m, err := parseConfig(c.src.bytes, c.src.format)
		if err != nil {
			return fmt.Errorf("load bytes: %w", err)
		}
		c.merge(m)
	} else if err := c.loadFiles(c.src.env); err != nil {
		return fmt.Errorf("load config file: %w", err)
	}
	c.files = copyMap(c.data)
	c.mergeDotenv(dotenv)
	if !c.opts.noProcessEnv {
		c.mergeEnv(os.Environ())
		c.read.ProcessEnv = true
		c.read.EnvPrefix = c.opts.prefix
	}
	c.read.Document = c.src.format
	return nil
}

// parseConfig parses raw JSON or YAML bytes into a string-keyed nested map.
// format accepts bare names ("json", "yaml", "yml") and file extensions
// (".json", ".yaml", ".yml"), case-insensitively. Either format holds one
// value: JSON rejects trailing data, YAML a second document.
func parseConfig(data []byte, format string) (map[string]any, error) {
	switch strings.ToLower(strings.TrimPrefix(format, ".")) {
	case FormatJSON:
		// json/v2 rejects duplicate object members and invalid UTF-8 —
		// a config file with a repeated key fails the load instead of
		// silently taking the last value.
		var out map[string]any
		if err := jsonv2.Unmarshal(data, &out); err != nil {
			return nil, jsonFault(data, err)
		}
		return out, nil
	case FormatYAML, "yml":
		return parseYAML(data)
	default:
		return nil, fmt.Errorf("unsupported format: %q", format)
	}
}

// parseYAML decodes the one document a YAML config holds. A stream with a
// second document — a "---" after the first, an empty document included — is
// an error: yaml.Unmarshal reads the first document and drops the rest, so
// whatever followed the marker was lost without a word, a malformed second
// document included. A leading "---" and a closing "..." belong to the one
// document, and empty or comment-only input is an empty config.
func parseYAML(data []byte) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, yamlFault(err)
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return nil, yamlFault(err)
	default:
		return nil, errors.New("yaml: a config file holds one document; found another after the first")
	}
	// YAML may produce map[any]any for non-string keys; normalize.
	return intfaceKeysToStrings(out), nil
}

// --- config files ---

// loadFiles loads config files into the config tree. Both discovery mode
// (default) and explicit mode ([WithFiles]) merge env-specific files on
// top of base files when env (the effective CREDO_ENV) is non-empty.
func (c *Config) loadFiles(env string) error {
	if c.opts.explicit {
		return c.loadExplicitFiles(env)
	}
	return c.loadDiscoveryFiles(env)
}

// loadExplicitFiles loads all found files from the explicit list and
// merges them in order. At least one base file must exist. When env is
// non-empty, env-specific files are derived and merged on top (optional).
func (c *Config) loadExplicitFiles(env string) error {
	// Phase 1: base files (REQUIRED — at least one must exist).
	found := false
	for _, f := range c.opts.files {
		loaded, err := c.tryLoadFile(f)
		if err != nil {
			return err
		}
		if loaded {
			found = true
		}
	}
	if !found && len(c.opts.files) > 0 {
		return fmt.Errorf("none of the specified config files were found: %s",
			strings.Join(c.opts.files, ", "))
	}

	// Phase 2: env-specific derived files (OPTIONAL — missing silently skipped).
	if env != "" {
		for _, f := range c.opts.files {
			if _, err := c.tryLoadFile(deriveEnvFile(f, env)); err != nil {
				return err
			}
		}
	}
	return nil
}

// loadDiscoveryFiles loads all found base config files, then merges
// env-specific files on top when CREDO_ENV is set.
func (c *Config) loadDiscoveryFiles(env string) error {
	// Base files — all found are merged in order.
	for _, f := range c.opts.files {
		if _, err := c.tryLoadFile(f); err != nil {
			return err
		}
	}

	// Env-specific files — only when CREDO_ENV is set.
	if env != "" {
		for _, f := range c.opts.files {
			if _, err := c.tryLoadFile(deriveEnvFile(f, env)); err != nil {
				return err
			}
		}
	}
	return nil
}

// tryLoadFile reads and merges a single config file. Returns (true, nil)
// when loaded, (false, nil) when the file does not exist (silent skip),
// or (false, err) on a read or parse error.
func (c *Config) tryLoadFile(f string) (bool, error) {
	data, err := os.ReadFile(f)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil // file not found — skip
		}
		return false, err
	}
	m, err := parseConfig(data, filepath.Ext(f))
	if err != nil {
		return false, fmt.Errorf("%s: %w", f, err)
	}
	c.merge(m)
	c.read.Files = append(c.read.Files, absPath(f))
	return true, nil
}

// deriveEnvFile inserts the environment name before the file extension.
// For example, deriveEnvFile("myapp.yaml", "production") returns
// "myapp.production.yaml". If the file has no extension, ".{env}" is
// appended (e.g., "config" becomes "config.production").
func deriveEnvFile(path, env string) string {
	ext := filepath.Ext(path)
	if ext == "" {
		return path + "." + env
	}
	return strings.TrimSuffix(path, ext) + "." + env + ext
}

// --- .env file ---

// credoEnv returns the effective CREDO_ENV value: the process environment
// wins over the .env file. Empty when neither source sets it. Under
// [WithoutProcessEnv] the process environment is not consulted, so only an
// applicable .env file can set it (the dotenv map is already nil under
// [WithoutDotenv]).
func (c *Config) credoEnv(dotenv map[string]string) string {
	if !c.opts.noProcessEnv {
		if env := os.Getenv("CREDO_ENV"); env != "" {
			return env
		}
	}
	return dotenv["CREDO_ENV"]
}

// readDotenv resolves the .env path and parses the file once. The returned
// map is nil when no .env applies (missing default file, missing explicit
// file with [WithDotenvOptional], or [WithoutDotenv]).
//
// Resolution order: [WithDotenvPath] (programmatic) > CREDO_ENV_FILE
// (env var, skipped under [WithoutProcessEnv]) > ".env" (default). When an
// explicit path is used (via either mechanism), a missing file is an error
// unless [WithDotenvOptional] was set. The default implicit ".env" is always
// optional.
func (c *Config) readDotenv() (map[string]string, error) {
	if c.opts.noDotenv {
		return nil, nil
	}
	path := c.opts.dotenvPath
	explicit := path != ""
	if !explicit && !c.opts.noProcessEnv {
		path = os.Getenv("CREDO_ENV_FILE")
		explicit = path != ""
	}
	if !explicit {
		path = ".env"
	}

	data, err := os.ReadFile(path) //nolint:gosec // Dotenv path is intentionally caller/env configured at startup.
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if !explicit {
				return nil, nil // default .env missing — silently ignore
			}
			if c.opts.dotenvOptional {
				c.logger().Warn("dotenv file not found, skipping", "path", path)
				return nil, nil
			}
		}
		return nil, err
	}

	pairs, err := parseDotenv(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	c.read.Dotenv = absPath(path)
	return pairs, nil
}

// mergeDotenv merges parsed .env pairs into the config tree. Keys are normalized
// (lowercase, "__" → "."); no prefix filtering is applied — .env files are
// project-scoped and need no namespace isolation. Bootstrap keys
// (CREDO_ENV, CREDO_ENV_FILE) are excluded.
func (c *Config) mergeDotenv(pairs map[string]string) {
	if len(pairs) == 0 {
		return
	}
	flat := make(map[string]any, len(pairs))
	for key, val := range pairs {
		if bootstrapKeys[key] {
			continue
		}
		if k := normalizeKey(key); k != "" {
			flat[k] = val
			c.recordOverride(k, ".env entry "+key)
		}
	}
	c.merge(unflatten(flat))
}

// --- process environment ---

// mergeEnv merges process environment variables matching the configured
// prefix into the config tree. The prefix is stripped and keys are normalized
// (lowercase, "__" → "."). Bootstrap keys are excluded.
//
//	CREDO_SERVER__PORT         → server.port
//	CREDO_SERVER__READ_TIMEOUT → server.read_timeout
//	CREDO_DB__MAX_OPEN_CONNS   → db.max_open_conns
func (c *Config) mergeEnv(environ []string) {
	flat := make(map[string]any)
	for _, kv := range environ {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if c.opts.prefix != "" && !strings.HasPrefix(key, c.opts.prefix) {
			continue
		}
		if bootstrapKeys[key] {
			continue
		}
		if k := normalizeKey(strings.TrimPrefix(key, c.opts.prefix)); k != "" {
			flat[k] = val
			c.recordOverride(k, "environment variable "+key)
		}
	}
	c.merge(unflatten(flat))
}

// recordOverride records that a source later than the files sets key.
func (c *Config) recordOverride(key, source string) {
	if c.overrides == nil {
		c.overrides = make(map[string]string)
	}
	c.overrides[key] = source
}

// normalizeKey converts an environment-style key to a config key path:
// lowercase, with "__" as the nesting delimiter ("_" stays).
func normalizeKey(key string) string {
	return strings.ReplaceAll(strings.ToLower(key), "__", keyDelim)
}
