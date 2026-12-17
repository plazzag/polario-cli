// Package mcpgateway implements a Streamable HTTP MCP gateway and OAuth 2.1 broker
// that lets MCP clients (LibreChat and RFC 9728/7591 HTTP MCP hosts) authenticate
// via browser SSO and dynamically choose any Polario instance URL without localhost callbacks.
package mcpgateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/plazzag/polario-cli/internal/config"
)

const (
	// EnvStateFile overrides the default gateway state persistence path.
	EnvStateFile = "POLARIO_MCP_STATE_FILE"

	maxRegisteredClients = 1000
)

// ErrTooManyClients is returned when SaveClient would exceed maxRegisteredClients.
var ErrTooManyClients = errors.New("maximum registered OAuth clients reached")

// DownstreamClient represents an MCP host (e.g. LibreChat, Cursor) registered via RFC 7591 DCR.
type DownstreamClient struct {
	ClientID                string   `json:"clientId"`
	ClientSecretHash        string   `json:"clientSecretHash,omitempty"`
	ClientName              string   `json:"clientName"`
	RedirectURIs            []string `json:"redirectUris"`
	GrantTypes              []string `json:"grantTypes"`
	ResponseTypes           []string `json:"responseTypes"`
	TokenEndpointAuthMethod string   `json:"tokenEndpointAuthMethod"`
	Scope                   string   `json:"scope"`
	CreatedAt               int64    `json:"createdAt"`
}

// UpstreamClient caches the Polario DCR client_id for a specific (instanceURL, callbackURL) pair.
type UpstreamClient struct {
	InstanceURL          string `json:"instanceUrl"`
	CallbackURL          string `json:"callbackUrl"`
	RegistrationEndpoint string `json:"registrationEndpoint"`
	ClientID             string `json:"clientId"`
	CreatedAt            int64  `json:"createdAt"`
}

// Grant binds an issued gateway bearer/refresh token pair to an isolated upstream Polario session.
type Grant struct {
	ID                 string         `json:"id"`
	DownstreamClientID string         `json:"downstreamClientId"`
	Scope              string         `json:"scope"`
	Resource           string         `json:"resource"`
	AccessTokenHash    string         `json:"accessTokenHash"`
	AccessExpiresAt    int64          `json:"accessExpiresAt"`
	RefreshTokenHash   string         `json:"refreshTokenHash,omitempty"`
	RefreshExpiresAt   int64          `json:"refreshExpiresAt,omitempty"`
	Upstream           config.Profile `json:"upstream"`
	CreatedAt          int64          `json:"createdAt"`
	UpdatedAt          int64          `json:"updatedAt"`
}

// TokenRotation describes an atomic compare-and-swap rotation of gateway tokens for a grant.
type TokenRotation struct {
	GrantID             string
	ExpectedRefreshHash string
	NewAccessHash       string
	NewAccessExpiresAt  int64
	NewRefreshHash      string
	NewRefreshExpiresAt int64
}

type stateFile struct {
	Version           int                         `json:"version"`
	DownstreamClients map[string]DownstreamClient `json:"downstreamClients"`
	UpstreamClients   map[string]UpstreamClient   `json:"upstreamClients"`
	Grants            map[string]Grant            `json:"grants"`
}

// Store manages thread-safe persistence of gateway OAuth clients and per-user grants.
type Store struct {
	mu    sync.Mutex
	path  string
	state stateFile
}

// DefaultStatePath returns the default file path for gateway state persistence.
func DefaultStatePath() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv(EnvStateFile)); envPath != "" {
		return envPath, nil
	}
	userConfigDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(userConfigDir, "polario-cli", "gateway-state.json"), nil
}

// OpenStore opens or initializes a gateway state store at path.
// When path is empty, the store operates purely in-memory.
func OpenStore(path string) (*Store, error) {
	s := &Store{
		path: strings.TrimSpace(path),
		state: stateFile{
			Version:           1,
			DownstreamClients: map[string]DownstreamClient{},
			UpstreamClients:   map[string]UpstreamClient{},
			Grants:            map[string]Grant{},
		},
	}
	if s.path == "" {
		return s, nil
	}

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read gateway state %q: %w", s.path, err)
	}

	var loaded stateFile
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil, fmt.Errorf("parse gateway state %q: %w", s.path, err)
	}
	if loaded.DownstreamClients == nil {
		loaded.DownstreamClients = map[string]DownstreamClient{}
	}
	if loaded.UpstreamClients == nil {
		loaded.UpstreamClients = map[string]UpstreamClient{}
	}
	if loaded.Grants == nil {
		loaded.Grants = map[string]Grant{}
	}
	if loaded.Version == 0 {
		loaded.Version = 1
	}
	s.state = loaded
	return s, nil
}

// Path returns the configured persistence file path (empty for in-memory stores).
func (s *Store) Path() string {
	return s.path
}

// GetClient retrieves a registered downstream MCP OAuth client by ID.
func (s *Store) GetClient(clientID string) (DownstreamClient, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.state.DownstreamClients[clientID]
	return c, ok
}

// SaveClient persists a registered downstream MCP OAuth client.
func (s *Store) SaveClient(client DownstreamClient) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, existed := s.state.DownstreamClients[client.ClientID]
	if !existed && len(s.state.DownstreamClients) >= maxRegisteredClients {
		return ErrTooManyClients
	}
	s.state.DownstreamClients[client.ClientID] = client
	if err := s.saveLocked(); err != nil {
		if existed {
			s.state.DownstreamClients[client.ClientID] = prev
		} else {
			delete(s.state.DownstreamClients, client.ClientID)
		}
		return err
	}
	return nil
}

func upstreamClientKey(instanceURL, callbackURL string) string {
	return instanceURL + "|" + callbackURL
}

// GetUpstreamClient looks up a cached Polario DCR client for (instanceURL, callbackURL).
func (s *Store) GetUpstreamClient(instanceURL, callbackURL, registrationEndpoint string) (UpstreamClient, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.state.UpstreamClients[upstreamClientKey(instanceURL, callbackURL)]
	if !ok {
		return UpstreamClient{}, false
	}
	if registrationEndpoint != "" && entry.RegistrationEndpoint != "" && entry.RegistrationEndpoint != registrationEndpoint {
		return UpstreamClient{}, false
	}
	return entry, true
}

// SaveUpstreamClient caches a Polario DCR client for (instanceURL, callbackURL).
func (s *Store) SaveUpstreamClient(client UpstreamClient) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := upstreamClientKey(client.InstanceURL, client.CallbackURL)
	prev, existed := s.state.UpstreamClients[key]
	s.state.UpstreamClients[key] = client
	if err := s.saveLocked(); err != nil {
		if existed {
			s.state.UpstreamClients[key] = prev
		} else {
			delete(s.state.UpstreamClients, key)
		}
		return err
	}
	return nil
}

// DeleteUpstreamClient removes a cached Polario DCR client so the next login re-registers.
func (s *Store) DeleteUpstreamClient(instanceURL, callbackURL string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := upstreamClientKey(instanceURL, callbackURL)
	prev, ok := s.state.UpstreamClients[key]
	if !ok {
		return nil
	}
	delete(s.state.UpstreamClients, key)
	if err := s.saveLocked(); err != nil {
		s.state.UpstreamClients[key] = prev
		return err
	}
	return nil
}

// SaveGrant stores or updates an authenticated gateway grant.
func (s *Store) SaveGrant(grant Grant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, existed := s.state.Grants[grant.ID]
	s.state.Grants[grant.ID] = grant
	if err := s.saveLocked(); err != nil {
		if existed {
			s.state.Grants[grant.ID] = prev
		} else {
			delete(s.state.Grants, grant.ID)
		}
		return err
	}
	return nil
}

// GetGrant returns a grant by ID.
func (s *Store) GetGrant(grantID string) (Grant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.state.Grants[grantID]
	return g, ok
}

// FindGrantByAccessToken looks up a grant matching rawAccessToken using constant-time hash comparison.
func (s *Store) FindGrantByAccessToken(rawAccessToken string) (Grant, bool) {
	want := hashToken(rawAccessToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.state.Grants {
		if g.AccessTokenHash != "" && subtle.ConstantTimeCompare([]byte(g.AccessTokenHash), []byte(want)) == 1 {
			return g, true
		}
	}
	return Grant{}, false
}

// FindGrantByRefreshToken looks up a grant matching rawRefreshToken using constant-time hash comparison.
func (s *Store) FindGrantByRefreshToken(rawRefreshToken string) (Grant, bool) {
	want := hashToken(rawRefreshToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.state.Grants {
		if g.RefreshTokenHash != "" && subtle.ConstantTimeCompare([]byte(g.RefreshTokenHash), []byte(want)) == 1 {
			return g, true
		}
	}
	return Grant{}, false
}

// UpdateGrantUpstream persists refreshed upstream Polario tokens for an existing grant.
func (s *Store) UpdateGrantUpstream(grantID string, upstream config.Profile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.state.Grants[grantID]
	if !ok {
		return nil
	}
	updated := prev
	updated.Upstream = upstream
	updated.UpdatedAt = time.Now().Unix()
	s.state.Grants[grantID] = updated
	if err := s.saveLocked(); err != nil {
		s.state.Grants[grantID] = prev
		return err
	}
	return nil
}

// RotateGrantTokens atomically replaces the gateway access and refresh tokens for a grant.
func (s *Store) RotateGrantTokens(rot TokenRotation) (Grant, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.state.Grants[rot.GrantID]
	if !ok {
		return Grant{}, false, nil
	}
	if subtle.ConstantTimeCompare([]byte(prev.RefreshTokenHash), []byte(rot.ExpectedRefreshHash)) != 1 {
		return Grant{}, false, nil
	}
	updated := prev
	updated.AccessTokenHash = rot.NewAccessHash
	updated.AccessExpiresAt = rot.NewAccessExpiresAt
	updated.RefreshTokenHash = rot.NewRefreshHash
	updated.RefreshExpiresAt = rot.NewRefreshExpiresAt
	updated.UpdatedAt = time.Now().Unix()
	s.state.Grants[rot.GrantID] = updated
	if err := s.saveLocked(); err != nil {
		s.state.Grants[rot.GrantID] = prev
		return Grant{}, false, err
	}
	return updated, true, nil
}

// DeleteGrant deletes a grant completely.
func (s *Store) DeleteGrant(grantID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.state.Grants[grantID]
	if !ok {
		return nil
	}
	delete(s.state.Grants, grantID)
	if err := s.saveLocked(); err != nil {
		s.state.Grants[grantID] = prev
		return err
	}
	return nil
}

// FindGrantByToken looks up a grant matching rawToken as either an access or refresh token.
func (s *Store) FindGrantByToken(rawToken string) (Grant, bool) {
	want := hashToken(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.state.Grants {
		matchAccess := g.AccessTokenHash != "" && subtle.ConstantTimeCompare([]byte(g.AccessTokenHash), []byte(want)) == 1
		matchRefresh := g.RefreshTokenHash != "" && subtle.ConstantTimeCompare([]byte(g.RefreshTokenHash), []byte(want)) == 1
		if matchAccess || matchRefresh {
			return g, true
		}
	}
	return Grant{}, false
}

// RevokeByToken revokes any grant matching rawToken (as access or refresh token) and returns its grant ID.
func (s *Store) RevokeByToken(rawToken string) (string, bool, error) {
	return s.RevokeByTokenForClient(rawToken, "")
}

// RevokeByTokenForClient revokes a grant matching rawToken (as access or refresh token).
// When expectedClientID is non-empty, revocation only proceeds if the grant belongs to expectedClientID.
func (s *Store) RevokeByTokenForClient(rawToken, expectedClientID string) (string, bool, error) {
	want := hashToken(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, g := range s.state.Grants {
		matchAccess := g.AccessTokenHash != "" && subtle.ConstantTimeCompare([]byte(g.AccessTokenHash), []byte(want)) == 1
		matchRefresh := g.RefreshTokenHash != "" && subtle.ConstantTimeCompare([]byte(g.RefreshTokenHash), []byte(want)) == 1
		if matchAccess || matchRefresh {
			if expectedClientID != "" && g.DownstreamClientID != expectedClientID {
				return "", false, nil
			}
			delete(s.state.Grants, id)
			if err := s.saveLocked(); err != nil {
				s.state.Grants[id] = g
				return "", false, err
			}
			return id, true, nil
		}
	}
	return "", false, nil
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create gateway state directory %q: %w", dir, err)
	}

	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal gateway state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".gateway-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp gateway state file: %w", err)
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
		return fmt.Errorf("chmod temp gateway state file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp gateway state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp gateway state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp gateway state file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("replace gateway state file %q: %w", s.path, err)
	}

	cleanup = false
	return nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
