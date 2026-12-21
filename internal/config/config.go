// Package config reads and writes ONRISE_HOME/config.yaml: the
// runtime's own settings file, currently holding only the UI theme
// choice (D16). The choice persists across browser sessions and
// "onrise ui" restarts because it lives in this file, not only in the
// browser.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// configFileName is the file Load reads and writes under the resolved
// ONRISE_HOME directory.
const configFileName = "config.yaml"

// The one built-in theme ID, and the three theme modes. See design.md:
// no other theme or mode exists yet.
const (
	ThemeOnrise = "onrise"

	ModeLight  = "light"
	ModeDark   = "dark"
	ModeSystem = "system"
)

// ErrUnknownTheme and ErrUnknownMode are returned (wrapped, so
// errors.Is matches) by Store.SetTheme when given a theme ID or mode
// other than the known ones above. Neither call makes any filesystem
// change.
var (
	ErrUnknownTheme = errors.New("config: unknown theme id")
	ErrUnknownMode  = errors.New("config: unknown theme mode")
)

// ErrInvalidSandbox is returned (wrapped, so errors.Is matches) when
// executor.sandbox in config.yaml is anything other than 0, 1, or 2 —
// including a quoted string, a float, or an out-of-range integer. Its
// text names the allowed values as the literal substring "0, 1, 2".
var ErrInvalidSandbox = errors.New("config: executor.sandbox must be one of 0, 1, 2")

// Theme is the persisted UI theme choice: a built-in theme ID and a
// light/dark/system mode.
type Theme struct {
	ID   string `yaml:"id"`
	Mode string `yaml:"mode"`
}

// Config is the typed shape of config.yaml.
type Config struct {
	Theme    Theme          `yaml:"theme"`
	Executor ExecutorConfig `yaml:"executor"`
	Events   EventsConfig   `yaml:"events,omitempty"`
}

// EventsConfig holds polling settings.
type EventsConfig struct {
	PollInterval time.Duration `yaml:"poll_interval,omitempty"`
}

func (e *EventsConfig) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("events.poll_interval: expected mapping")
	}
	present := false
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == "poll_interval" {
			present = true
		}
		if node.Content[i].Value == "poll_interval" && node.Content[i+1].Tag != "!!str" {
			return fmt.Errorf("events.poll_interval: expected duration string")
		}
	}
	type raw struct {
		PollInterval string `yaml:"poll_interval"`
	}
	var v raw
	if err := node.Decode(&v); err != nil {
		return fmt.Errorf("events.poll_interval: %w", err)
	}
	if v.PollInterval == "" {
		if present {
			return fmt.Errorf("events.poll_interval: expected duration string")
		}
		return nil
	}
	d, err := time.ParseDuration(v.PollInterval)
	if err != nil || d < 30*time.Second || d > 60*time.Second {
		return fmt.Errorf("events.poll_interval must be 30s through 60s")
	}
	e.PollInterval = d
	return nil
}

// ExecutorConfig is config.yaml's "executor" key.
type ExecutorConfig struct {
	Sandbox    SandboxLevel `yaml:"sandbox"`
	SRT        SRTConfig    `yaml:"srt,omitempty"`
	AllowHosts *[]string    `yaml:"allow_hosts,omitempty"`
}

type SRTConfig struct {
	AllowedDomains *[]string `yaml:"allowedDomains,omitempty"`
}

var domainPattern = regexp.MustCompile(`^(\*\.)?[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*(\:[0-9]+)?$`)

func ValidateSRTAllowedDomains(domains []string) error {
	for _, raw := range domains {
		host := raw
		if strings.HasPrefix(host, "[") {
			if end := strings.Index(host, "]"); end >= 0 {
				host = host[1:end]
			}
		} else if i := strings.LastIndex(host, ":"); i >= 0 {
			host = host[:i]
		}
		base := strings.TrimPrefix(strings.ToLower(host), "*.")
		ip := net.ParseIP(base)
		if raw == "*" || !domainPattern.MatchString(raw) || base == "localhost" || strings.HasSuffix(base, ".localhost") || (ip != nil && ip.IsLoopback()) {
			return fmt.Errorf("config: executor.srt.allowedDomains: unsafe domain %q", raw)
		}
	}
	return nil
}

func ValidateAllowHosts(hosts []string) error {
	if err := ValidateSRTAllowedDomains(hosts); err != nil {
		return fmt.Errorf("config: executor.allow_hosts: %w", err)
	}
	return nil
}

// UnmarshalYAML rejects an executor.sandbox key that is explicitly
// present but null or empty (e.g. "sandbox: null", "sandbox: ~", or a
// bare "sandbox:"), on top of everything the plain struct decoder
// already enforces for every other shape (a non-mapping executor
// block, or a duplicate sandbox key, are still errors). yaml.v3 does
// not call SandboxLevel's own UnmarshalYAML for a !!null node at all
// -- it leaves the field at its Go zero value -- so without this
// extra check, an explicit null would be silently indistinguishable
// from an absent key (which is the one shape that is supposed to mean
// 0). The pre-check only scans a mapping node's own keys for null; it
// never decodes anything itself, so it cannot short-circuit the
// duplicate-key detection or the type checking the alias decode below
// still does. A key that is genuinely absent from the mapping is
// untouched here and keeps its zero value.
func (e *ExecutorConfig) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "sandbox" && node.Content[i+1].Tag == "!!null" {
				return fmt.Errorf("%w (got null)", ErrInvalidSandbox)
			}
		}
	}

	// executorConfigAlias is a distinct named type with the same
	// fields as ExecutorConfig but none of its methods, so decoding
	// into it uses yaml.v3's plain reflection-based struct decode
	// (non-mapping values and duplicate keys rejected, as for any
	// other struct) instead of recursing back into this method.
	type executorConfigAlias ExecutorConfig
	var alias executorConfigAlias
	if err := node.Decode(&alias); err != nil {
		return err
	}
	*e = ExecutorConfig(alias)
	if e.SRT.AllowedDomains != nil {
		if err := ValidateSRTAllowedDomains(*e.SRT.AllowedDomains); err != nil {
			return err
		}
	}
	if e.AllowHosts != nil {
		return ValidateAllowHosts(*e.AllowHosts)
	}
	return nil
}

// SandboxLevel is executor.sandbox: 0, 1 or 2, default 0 (Go's own zero
// value, so an absent key already means 0 with no extra code).
type SandboxLevel int

// UnmarshalYAML rejects every shape ErrInvalidSandbox names: a quoted
// string ("1"), a float, and an in-range-type-but-out-of-range int (-1,
// 3, ...) all produce the same ErrInvalidSandbox-wrapped error. The tag
// check comes first because node.Decode alone is not strict enough: it
// silently truncates a float node like 1.5 into the int 1 instead of
// failing, so a plain Decode-then-range-check would accept "1.5".
func (s *SandboxLevel) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag != "!!int" {
		return fmt.Errorf("%w (got %q)", ErrInvalidSandbox, node.Value)
	}
	var raw int
	if err := node.Decode(&raw); err != nil {
		return fmt.Errorf("%w (got %q)", ErrInvalidSandbox, node.Value)
	}
	if raw < 0 || raw > 2 {
		return fmt.Errorf("%w (got %d)", ErrInvalidSandbox, raw)
	}
	*s = SandboxLevel(raw)
	return nil
}

// defaultConfig is written to config.yaml the first time Load finds it
// missing.
func defaultConfig() Config {
	return Config{Theme: Theme{ID: ThemeOnrise, Mode: ModeSystem}}
}

// PollInterval returns the configured interval, or 45s when absent.
func (s *Store) PollInterval() (time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readConfig()
	if err != nil {
		return 0, err
	}
	if cfg.Events.PollInterval == 0 {
		return 45 * time.Second, nil
	}
	return cfg.Events.PollInterval, nil
}

// options holds Load's configuration, built up by Option functions.
type options struct {
	home         string
	logger       *slog.Logger
	beforeRename func() error
}

// Option configures Load.
type Option func(*options)

// WithHome overrides the directory Load uses instead of resolving
// ONRISE_HOME (env var) or ~/.onrise (default). Tests pass a
// t.TempDir().
func WithHome(dir string) Option {
	return func(o *options) { o.home = dir }
}

// WithLogger overrides the default slog.Default() logger used for
// ensureDir's one possible warning (ONRISE_HOME directory permissions
// wider than 0700). Tests pass a logger writing into a buffer, to
// assert nothing sensitive is ever logged.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// withBeforeRenameHook sets a hook atomicWriteFile runs just before its
// rename, letting a white-box test in this package simulate a failure
// between the temp-file write and the rename (acceptance criterion 8).
// Unexported: production code never sets it, and no package outside
// internal/config can reach it, so it is always nil in production.
func withBeforeRenameHook(fn func() error) Option {
	return func(o *options) { o.beforeRename = fn }
}

// Store is a loaded config.yaml, bound to the ONRISE_HOME directory
// Load resolved. Its methods are safe to call from multiple goroutines.
type Store struct {
	dir          string
	mu           sync.Mutex
	beforeRename func() error
}

// Load resolves ONRISE_HOME (WithHome option > $ONRISE_HOME >
// ~/.onrise, same precedence as internal/signer/file,
// internal/blob/fs and internal/store/sqlite), ensures that directory
// exists at mode 0700, then reads config.yaml: if missing, it writes
// the defaults (ThemeOnrise, ModeSystem) atomically at mode 0600 and
// returns a *Store over them; if present, it is parsed and returned
// unchanged. A config.yaml present but failing to parse makes Load
// return a non-nil error naming the file's path and wrapping the
// underlying parse error, never silently falling back to defaults.
func Load(opts ...Option) (*Store, error) {
	o := &options{logger: slog.Default()}
	for _, opt := range opts {
		opt(o)
	}

	dir, err := resolveHome(o.home)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir, o.logger); err != nil {
		return nil, err
	}

	store := &Store{dir: dir, beforeRename: o.beforeRename}

	path := filepath.Join(dir, configFileName)
	if _, err := os.Stat(path); err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("config: stat %s: %w", path, err)
		}
		if err := store.writeConfig(defaultConfig()); err != nil {
			return nil, err
		}
		return store, nil
	}

	if _, err := store.readConfig(); err != nil {
		return nil, err
	}
	return store, nil
}

// CheckExecutorSandbox reports whether ONRISE_HOME's config.yaml (if
// any) has a valid executor.sandbox value, without ever creating
// ONRISE_HOME or config.yaml when either is missing -- unlike Load,
// which does both. It returns nil when config.yaml does not exist, or
// parses with a valid (or absent) executor.sandbox, and the same
// ErrInvalidSandbox-wrapped error Load would return for an invalid
// value otherwise.
func CheckExecutorSandbox(opts ...Option) error {
	o := &options{logger: slog.Default()}
	for _, opt := range opts {
		opt(o)
	}
	dir, err := resolveHome(o.home)
	if err != nil {
		return err
	}

	path := filepath.Join(dir, configFileName)
	data, err := os.ReadFile(path) //nolint:gosec // path is dir (resolveHome) joined with the fixed configFileName constant, not external input
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("config: read %s: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("config: parse %s: %w", path, err)
	}
	return nil
}

// readConfig reads and parses config.yaml from s.dir.
func (s *Store) readConfig() (Config, error) {
	path := filepath.Join(s.dir, configFileName)
	data, err := os.ReadFile(path) //nolint:gosec // path is s.dir (resolved once at Load) joined with the fixed configFileName constant, not external input
	if err != nil {
		return Config{}, fmt.Errorf("config: read %s: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("config: parse %s: %w", path, err)
	}
	return cfg, nil
}

// writeConfig marshals cfg and atomically writes it to config.yaml
// under s.dir at mode 0600.
func (s *Store) writeConfig(cfg Config) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("config: marshal config: %w", err)
	}
	if err := atomicWriteFile(s.dir, configFileName, data, 0o600, s.beforeRename); err != nil {
		return err
	}
	return nil
}

// Theme returns the currently stored theme choice, re-reading
// config.yaml from disk.
func (s *Store) Theme() (Theme, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.readConfig()
	if err != nil {
		return Theme{}, err
	}
	return cfg.Theme, nil
}

// ExecutorSandbox returns the currently stored sandbox level (0, 1, or
// 2), re-reading config.yaml from disk (same pattern as Theme).
func (s *Store) ExecutorSandbox() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.readConfig()
	if err != nil {
		return 0, err
	}
	return int(cfg.Executor.Sandbox), nil
}

func (s *Store) SRTAllowedDomains() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readConfig()
	if err != nil {
		return nil, err
	}
	if cfg.Executor.SRT.AllowedDomains == nil {
		return []string{"api.anthropic.com", "platform.claude.com"}, nil
	}
	return append([]string{}, (*cfg.Executor.SRT.AllowedDomains)...), nil
}

func (s *Store) AllowHosts() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readConfig()
	if err != nil {
		return nil, err
	}
	if cfg.Executor.AllowHosts == nil {
		return []string{"api.anthropic.com", "console.anthropic.com", "claude.ai", "platform.claude.com", "api.openai.com", "openai.com", "chatgpt.com", "github.com"}, nil
	}
	return append([]string{}, (*cfg.Executor.AllowHosts)...), nil
}

// SetTheme validates t, then atomically persists it as the new theme.
// Validation happens before s.mu is taken or any file is touched: an
// invalid t never reads or writes config.yaml (acceptance criterion
// 4). On valid input, SetTheme locks s.mu, re-reads the current
// Config, overwrites its Theme, and writes it back. Concurrent
// SetTheme calls against the same *Store are mutually exclusive.
func (s *Store) SetTheme(t Theme) error {
	if err := validateTheme(t); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.readConfig()
	if err != nil {
		return err
	}
	cfg.Theme = t
	return s.writeConfig(cfg)
}

// validateTheme reports ErrUnknownTheme or ErrUnknownMode (wrapped
// with the offending value) if t names a theme ID or mode other than
// the known ones.
func validateTheme(t Theme) error {
	if t.ID != ThemeOnrise {
		return fmt.Errorf("%w: %q", ErrUnknownTheme, t.ID)
	}
	switch t.Mode {
	case ModeLight, ModeDark, ModeSystem:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrUnknownMode, t.Mode)
	}
}
