package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNormalizeInstanceURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{
			name: "bare host prepends https",
			raw:  "demo.polario.app",
			want: "https://demo.polario.app",
		},
		{
			name: "trims whitespace and lowercases host",
			raw:  "  HTTPS://Demo.Polario.App/  ",
			want: "https://demo.polario.app",
		},
		{
			name: "strips trailing slashes",
			raw:  "https://demo.polario.app///",
			want: "https://demo.polario.app",
		},
		{
			name: "strips /api/mcp suffix",
			raw:  "https://demo.polario.app/api/mcp",
			want: "https://demo.polario.app",
		},
		{
			name: "strips /cms suffix case-insensitively",
			raw:  "https://demo.polario.app/CMS/",
			want: "https://demo.polario.app",
		},
		{
			name: "strips /auth/connect suffix",
			raw:  "https://demo.polario.app/auth/connect/",
			want: "https://demo.polario.app",
		},
		{
			name: "strips repeated accidental suffixes",
			raw:  "https://demo.polario.app/cms/api/mcp/",
			want: "https://demo.polario.app",
		},
		{
			name: "preserves non-matching base path without trailing slash",
			raw:  "https://demo.polario.app/tenant/api/mcp/",
			want: "https://demo.polario.app/tenant",
		},
		{
			name: "does not strip partial segment name",
			raw:  "https://demo.polario.app/mycms/",
			want: "https://demo.polario.app/mycms",
		},
		{
			name: "allows http for localhost with port",
			raw:  "http://localhost:8080/cms",
			want: "http://localhost:8080",
		},
		{
			name: "allows http for 127.0.0.1",
			raw:  "http://127.0.0.1:9000/api/mcp/",
			want: "http://127.0.0.1:9000",
		},
		{
			name: "allows http for IPv6 loopback",
			raw:  "http://[::1]:8080/",
			want: "http://[::1]:8080",
		},
		{
			name:    "rejects empty string",
			raw:     "   ",
			wantErr: true,
		},
		{
			name:    "rejects http for non-loopback host",
			raw:     "http://prod.example.com",
			wantErr: true,
		},
		{
			name:    "rejects unsupported scheme",
			raw:     "ftp://demo.polario.app",
			wantErr: true,
		},
		{
			name:    "rejects missing host",
			raw:     "https://",
			wantErr: true,
		},
		{
			name:    "rejects userinfo",
			raw:     "https://user:pass@demo.polario.app",
			wantErr: true,
		},
		{
			name:    "rejects query string",
			raw:     "https://demo.polario.app?foo=bar",
			wantErr: true,
		},
		{
			name:    "rejects fragment",
			raw:     "https://demo.polario.app#section",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := NormalizeInstanceURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NormalizeInstanceURL(%q) = %q, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeInstanceURL(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeInstanceURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestDefaultProfileName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		instanceURL string
		want        string
	}{
		{
			name:        "standard https host",
			instanceURL: "https://Demo.Polario.App",
			want:        "demo.polario.app",
		},
		{
			name:        "localhost with port replaces colon",
			instanceURL: "http://localhost:8080",
			want:        "localhost-8080",
		},
		{
			name:        "ipv4 with port replaces colon",
			instanceURL: "http://127.0.0.1:9000/tenant",
			want:        "127.0.0.1-9000",
		},
		{
			name:        "bare host without scheme",
			instanceURL: "Staging.Polario.App:8443",
			want:        "staging.polario.app-8443",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := DefaultProfileName(tc.instanceURL); got != tc.want {
				t.Fatalf("DefaultProfileName(%q) = %q, want %q", tc.instanceURL, got, tc.want)
			}
		})
	}
}

func TestDefaultStoreEnvOverride(t *testing.T) {
	customPath := filepath.Join(t.TempDir(), "custom", "config.json")
	t.Setenv(EnvConfig, customPath)

	store, err := DefaultStore()
	if err != nil {
		t.Fatalf("DefaultStore() unexpected error: %v", err)
	}
	if store.Path() != customPath {
		t.Fatalf("store.Path() = %q, want %q", store.Path(), customPath)
	}
}

func TestStoreSaveAndLoadRoundTrip(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "nested", "polario-cli")
	path := filepath.Join(dir, "config.json")
	store := NewStore(path)

	emptyCfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load() on missing file error: %v", err)
	}
	if emptyCfg.ActiveProfile != "" {
		t.Fatalf("ActiveProfile = %q, want empty", emptyCfg.ActiveProfile)
	}
	if emptyCfg.Profiles == nil {
		t.Fatal("Profiles map is nil, want non-nil empty map")
	}

	want := ConfigFile{
		ActiveProfile: "demo",
		Profiles: map[string]Profile{
			"demo": {
				AccessToken:           "access-123",
				AuthorizationEndpoint: "https://demo.polario.app/auth/connect/authorize",
				ClientID:              "client-abc",
				ExpiresAt:             1700000000,
				InstanceURL:           "https://demo.polario.app",
				Issuer:                "https://demo.polario.app/auth/connect",
				Name:                  "demo",
				RefreshToken:          "refresh-456",
				RegistrationEndpoint:  "https://demo.polario.app/auth/connect/register",
				Resource:              "https://demo.polario.app/api/mcp",
				Scope:                 "mcp:tools",
				TokenEndpoint:         "https://demo.polario.app/auth/connect/token",
			},
		},
	}

	if err := store.Save(want); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("Stat(%q) error: %v", dir, err)
		}
		if perm := dirInfo.Mode().Perm(); perm != 0o700 {
			t.Fatalf("config dir permissions = %04o, want 0700", perm)
		}

		fileInfo, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat(%q) error: %v", path, err)
		}
		if perm := fileInfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("config file permissions = %04o, want 0600", perm)
		}
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got.ActiveProfile != want.ActiveProfile {
		t.Fatalf("ActiveProfile = %q, want %q", got.ActiveProfile, want.ActiveProfile)
	}
	if got.Profiles["demo"] != want.Profiles["demo"] {
		t.Fatalf("Profile mismatch:\ngot:  %+v\nwant: %+v", got.Profiles["demo"], want.Profiles["demo"])
	}
}

func TestStoreLoadNilProfilesMapInJSON(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"activeProfile":""}`), 0o600); err != nil {
		t.Fatalf("WriteFile error: %v", err)
	}

	cfg, err := NewStore(path).Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.Profiles == nil {
		t.Fatal("Profiles map is nil, want non-nil empty map")
	}
}

func TestStoreResolveProfilePrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store := NewStore(path)

	t.Setenv(EnvProfile, "")

	if _, err := store.ResolveProfile(""); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("ResolveProfile on empty store err = %v, want ErrNotLoggedIn", err)
	}

	cfg := ConfigFile{
		ActiveProfile: "active-prof",
		Profiles: map[string]Profile{
			"active-prof":   {Name: "active-prof", InstanceURL: "https://active.example.com"},
			"env-prof":      {Name: "env-prof", InstanceURL: "https://env.example.com"},
			"override-prof": {Name: "override-prof", InstanceURL: "https://override.example.com"},
		},
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	got, err := store.ResolveProfile("")
	if err != nil {
		t.Fatalf("ResolveProfile(\"\") error: %v", err)
	}
	if got.Name != "active-prof" {
		t.Fatalf("got %q, want %q", got.Name, "active-prof")
	}

	t.Setenv(EnvProfile, "env-prof")
	got, err = store.ResolveProfile("")
	if err != nil {
		t.Fatalf("ResolveProfile(\"\") with env error: %v", err)
	}
	if got.Name != "env-prof" {
		t.Fatalf("got %q, want %q", got.Name, "env-prof")
	}

	got, err = store.ResolveProfile("override-prof")
	if err != nil {
		t.Fatalf("ResolveProfile(\"override-prof\") error: %v", err)
	}
	if got.Name != "override-prof" {
		t.Fatalf("got %q, want %q", got.Name, "override-prof")
	}

	if _, err := store.ResolveProfile("missing"); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("ResolveProfile(\"missing\") err = %v, want ErrNotLoggedIn", err)
	}
}

func TestStoreUpsertSetActiveAndDeleteProfile(t *testing.T) {
	t.Parallel()

	store := NewStore(filepath.Join(t.TempDir(), "config.json"))

	// Rejects empty profile name.
	if err := store.UpsertProfile(Profile{Name: "  "}, true); err == nil {
		t.Fatal("UpsertProfile with blank name succeeded, want error")
	}

	// First profile becomes active even when makeActive is false.
	if err := store.UpsertProfile(Profile{Name: "first", InstanceURL: "https://first.example.com"}, false); err != nil {
		t.Fatalf("UpsertProfile(first) error: %v", err)
	}
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ActiveProfile != "first" {
		t.Fatalf("ActiveProfile = %q, want %q", cfg.ActiveProfile, "first")
	}

	// Second profile with makeActive=false keeps first active.
	if err := store.UpsertProfile(Profile{Name: "second", InstanceURL: "https://second.example.com"}, false); err != nil {
		t.Fatalf("UpsertProfile(second) error: %v", err)
	}
	cfg, err = store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ActiveProfile != "first" {
		t.Fatalf("ActiveProfile = %q, want %q", cfg.ActiveProfile, "first")
	}

	// Third profile with makeActive=true switches ActiveProfile.
	if err := store.UpsertProfile(Profile{Name: "third", InstanceURL: "https://third.example.com"}, true); err != nil {
		t.Fatalf("UpsertProfile(third) error: %v", err)
	}
	cfg, err = store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ActiveProfile != "third" {
		t.Fatalf("ActiveProfile = %q, want %q", cfg.ActiveProfile, "third")
	}

	// SetActive switches to existing profile and rejects missing profile.
	if err := store.SetActive("second"); err != nil {
		t.Fatalf("SetActive(second) error: %v", err)
	}
	cfg, err = store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ActiveProfile != "second" {
		t.Fatalf("ActiveProfile = %q, want %q", cfg.ActiveProfile, "second")
	}
	if err := store.SetActive("missing"); err == nil {
		t.Fatal("SetActive(missing) succeeded, want error")
	}

	// DeleteProfile removes non-active profile without changing ActiveProfile.
	if err := store.DeleteProfile("first"); err != nil {
		t.Fatalf("DeleteProfile(first) error: %v", err)
	}
	cfg, err = store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if _, exists := cfg.Profiles["first"]; exists {
		t.Fatal("profile \"first\" still exists after deletion")
	}
	if cfg.ActiveProfile != "second" {
		t.Fatalf("ActiveProfile = %q, want %q", cfg.ActiveProfile, "second")
	}

	// DeleteProfile on active profile clears ActiveProfile.
	if err := store.DeleteProfile("second"); err != nil {
		t.Fatalf("DeleteProfile(second) error: %v", err)
	}
	cfg, err = store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ActiveProfile != "" {
		t.Fatalf("ActiveProfile = %q, want empty", cfg.ActiveProfile)
	}

	// DeleteProfile on missing profile returns error.
	if err := store.DeleteProfile("missing"); err == nil {
		t.Fatal("DeleteProfile(missing) succeeded, want error")
	}
}
