// Package config manages Polario CLI profiles and credential persistence.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	// EnvProfile selects the active profile name when no CLI override is provided.
	EnvProfile = "POLARIO_PROFILE"
	// EnvConfig overrides the default config.json file path.
	EnvConfig = "POLARIO_CONFIG"
)

// ErrNotLoggedIn indicates that no matching profile could be resolved.
var ErrNotLoggedIn = errors.New("not logged in")

// Profile stores OAuth metadata and tokens for a single Polario instance.
type Profile struct {
	AccessToken           string `json:"accessToken"`
	AuthorizationEndpoint string `json:"authorizationEndpoint"`
	ClientID              string `json:"clientId"`
	ExpiresAt             int64  `json:"expiresAt"`
	InstanceURL           string `json:"instanceUrl"`
	Issuer                string `json:"issuer"`
	Name                  string `json:"name"`
	RefreshToken          string `json:"refreshToken,omitempty"`
	RegistrationEndpoint  string `json:"registrationEndpoint"`
	Resource              string `json:"resource"`
	Scope                 string `json:"scope"`
	TokenEndpoint         string `json:"tokenEndpoint"`
}

// ConfigFile is the on-disk JSON representation of stored profiles.
type ConfigFile struct {
	ActiveProfile string             `json:"activeProfile"`
	Profiles      map[string]Profile `json:"profiles"`
}

// Store persists and resolves CLI profiles from a JSON file.
type Store struct {
	path string
}

var strippedPathSuffixes = []string{
	"/api/mcp",
	"/auth/connect",
	"/cms",
}

// DefaultStore returns a Store backed by POLARIO_CONFIG or the OS user config directory.
func DefaultStore() (*Store, error) {
	if envPath := strings.TrimSpace(os.Getenv(EnvConfig)); envPath != "" {
		return NewStore(envPath), nil
	}

	userConfigDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user config directory: %w", err)
	}

	return NewStore(filepath.Join(userConfigDir, "polario-cli", "config.json")), nil
}

// NewStore returns a Store using the given file path.
func NewStore(path string) *Store {
	return &Store{path: path}
}

// Path returns the underlying config file path.
func (s *Store) Path() string {
	return s.path
}

// NormalizeInstanceURL validates and canonicalizes a Polario instance URL.
func NormalizeInstanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("instance URL must not be empty")
	}

	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("parse instance URL: %w", err)
	}

	if parsed.User != nil {
		return "", errors.New("instance URL must not include userinfo")
	}
	if parsed.RawQuery != "" {
		return "", errors.New("instance URL must not include query parameters")
	}
	if parsed.Fragment != "" {
		return "", errors.New("instance URL must not include a fragment")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return "", errors.New("instance URL must include a host")
	}

	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !isLoopbackHost(parsed.Hostname()) {
			return "", fmt.Errorf("insecure http scheme is only allowed for localhost, 127.0.0.1, or ::1 (got %q)", parsed.Hostname())
		}
	default:
		return "", fmt.Errorf("unsupported URL scheme %q", parsed.Scheme)
	}

	path := stripInstancePathSuffixes(parsed.Path)
	host := strings.ToLower(parsed.Host)

	return scheme + "://" + host + path, nil
}

func isLoopbackHost(hostname string) bool {
	switch strings.ToLower(hostname) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func stripInstancePathSuffixes(path string) string {
	for {
		path = strings.TrimRight(path, "/")
		lower := strings.ToLower(path)
		trimmed := false
		for _, suffix := range strippedPathSuffixes {
			if strings.HasSuffix(lower, suffix) {
				path = path[:len(path)-len(suffix)]
				trimmed = true
				break
			}
		}
		if !trimmed {
			return path
		}
	}
}

// DefaultProfileName derives a profile name from an instance URL host.
func DefaultProfileName(instanceURL string) string {
	trimmed := strings.TrimSpace(instanceURL)
	if trimmed == "" {
		return ""
	}

	candidate := trimmed
	if !strings.Contains(candidate, "://") {
		candidate = "https://" + candidate
	}

	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Host == "" {
		return strings.ReplaceAll(strings.ToLower(trimmed), ":", "-")
	}

	return strings.ReplaceAll(strings.ToLower(parsed.Host), ":", "-")
}

// Load reads and parses the config file, returning an empty ConfigFile if it does not exist.
func (s *Store) Load() (ConfigFile, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ConfigFile{Profiles: map[string]Profile{}}, nil
		}
		return ConfigFile{}, fmt.Errorf("read config file %q: %w", s.path, err)
	}

	var cfg ConfigFile
	if err := json.Unmarshal(data, &cfg); err != nil {
		return ConfigFile{}, fmt.Errorf("parse config file %q: %w", s.path, err)
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]Profile{}
	}

	return cfg, nil
}

// Save atomically writes cfg to disk with 0700 directory and 0600 file permissions.
func (s *Store) Save(cfg ConfigFile) error {
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]Profile{}
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory %q: %w", dir, err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temporary config file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary config file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("replace config file %q: %w", s.path, err)
	}

	cleanup = false
	return nil
}

// ResolveProfile resolves the profile using override, then POLARIO_PROFILE, then ActiveProfile.
func (s *Store) ResolveProfile(override string) (Profile, error) {
	cfg, err := s.Load()
	if err != nil {
		return Profile{}, err
	}

	name := strings.TrimSpace(override)
	if name == "" {
		name = strings.TrimSpace(os.Getenv(EnvProfile))
	}
	if name == "" {
		name = strings.TrimSpace(cfg.ActiveProfile)
	}
	if name == "" {
		return Profile{}, ErrNotLoggedIn
	}

	profile, ok := cfg.Profiles[name]
	if !ok {
		return Profile{}, ErrNotLoggedIn
	}

	return profile, nil
}

// UpsertProfile inserts or replaces a profile and optionally sets it as active.
func (s *Store) UpsertProfile(profile Profile, makeActive bool) error {
	if strings.TrimSpace(profile.Name) == "" {
		return errors.New("profile name must not be empty")
	}

	cfg, err := s.Load()
	if err != nil {
		return err
	}

	cfg.Profiles[profile.Name] = profile
	if makeActive || cfg.ActiveProfile == "" {
		cfg.ActiveProfile = profile.Name
	}

	return s.Save(cfg)
}

// SetActive switches the active profile to an existing profile name.
func (s *Store) SetActive(name string) error {
	cfg, err := s.Load()
	if err != nil {
		return err
	}

	if _, ok := cfg.Profiles[name]; !ok {
		return fmt.Errorf("profile %q not found", name)
	}

	cfg.ActiveProfile = name
	return s.Save(cfg)
}

// DeleteProfile removes an existing profile and clears ActiveProfile if it matched.
func (s *Store) DeleteProfile(name string) error {
	cfg, err := s.Load()
	if err != nil {
		return err
	}

	if _, ok := cfg.Profiles[name]; !ok {
		return fmt.Errorf("profile %q not found", name)
	}

	delete(cfg.Profiles, name)
	if cfg.ActiveProfile == name {
		cfg.ActiveProfile = ""
	}

	return s.Save(cfg)
}
