package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const (
	protectedResourceWellKnownPath = "/.well-known/oauth-protected-resource/api/mcp"
	authServerWellKnownPrefix      = "/.well-known/oauth-authorization-server"
)

// Discover performs RFC 9728 protected-resource discovery followed by RFC 8414
// authorization-server metadata discovery for a Polario instance.
func Discover(ctx context.Context, httpClient *http.Client, instanceURL string) (DiscoveryResult, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	baseURL := strings.TrimRight(strings.TrimSpace(instanceURL), "/")
	if baseURL == "" {
		return DiscoveryResult{}, fmt.Errorf("instance URL is required")
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") || parsedBase.Host == "" {
		return DiscoveryResult{}, fmt.Errorf("invalid instance URL %q", instanceURL)
	}

	prmURL := baseURL + protectedResourceWellKnownPath
	var prm protectedResourceMetadata
	if err := fetchJSON(ctx, httpClient, prmURL, &prm); err != nil {
		return DiscoveryResult{}, fmt.Errorf("discover protected resource metadata: %w", err)
	}
	if prm.Resource == "" {
		return DiscoveryResult{}, fmt.Errorf("protected resource metadata missing resource")
	}
	if len(prm.AuthorizationServers) == 0 || strings.TrimSpace(prm.AuthorizationServers[0]) == "" {
		return DiscoveryResult{}, fmt.Errorf("protected resource metadata missing authorization_servers")
	}
	if len(prm.ScopesSupported) > 0 && !slices.Contains(prm.ScopesSupported, ScopeMCPTools) {
		return DiscoveryResult{}, fmt.Errorf("protected resource does not support required scope %q", ScopeMCPTools)
	}

	primaryURL, fallbackURL, err := authServerMetadataURLs(prm.AuthorizationServers[0])
	if err != nil {
		return DiscoveryResult{}, fmt.Errorf("build authorization server metadata URL: %w", err)
	}

	var asMeta authorizationServerMetadata
	if err := fetchJSON(ctx, httpClient, primaryURL, &asMeta); err != nil {
		if fallbackURL == "" {
			return DiscoveryResult{}, fmt.Errorf("discover authorization server metadata: %w", err)
		}
		if fallbackErr := fetchJSON(ctx, httpClient, fallbackURL, &asMeta); fallbackErr != nil {
			return DiscoveryResult{}, fmt.Errorf("discover authorization server metadata (primary %s: %v; fallback %s): %w", primaryURL, err, fallbackURL, fallbackErr)
		}
	}

	if err := validateAuthServerMetadata(asMeta); err != nil {
		return DiscoveryResult{}, err
	}

	return DiscoveryResult{
		AuthorizationEndpoint: asMeta.AuthorizationEndpoint,
		Issuer:                asMeta.Issuer,
		RegistrationEndpoint:  asMeta.RegistrationEndpoint,
		Resource:              prm.Resource,
		Scope:                 ScopeMCPTools,
		TokenEndpoint:         asMeta.TokenEndpoint,
	}, nil
}

func authServerMetadataURLs(authServer string) (primary string, fallback string, err error) {
	u, err := url.Parse(strings.TrimSpace(authServer))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("invalid authorization server URL %q", authServer)
	}

	origin := u.Scheme + "://" + u.Host
	trimmedPath := strings.TrimRight(u.Path, "/")
	if trimmedPath == "" {
		return origin + authServerWellKnownPrefix, "", nil
	}

	primary = origin + authServerWellKnownPrefix + trimmedPath
	fallback = origin + trimmedPath + authServerWellKnownPrefix
	return primary, fallback, nil
}

func validateAuthServerMetadata(meta authorizationServerMetadata) error {
	if meta.Issuer == "" {
		return fmt.Errorf("authorization server metadata missing issuer")
	}
	if meta.AuthorizationEndpoint == "" {
		return fmt.Errorf("authorization server metadata missing authorization_endpoint")
	}
	if meta.TokenEndpoint == "" {
		return fmt.Errorf("authorization server metadata missing token_endpoint")
	}
	if meta.RegistrationEndpoint == "" {
		return fmt.Errorf("authorization server metadata missing registration_endpoint")
	}
	if !slices.Contains(meta.CodeChallengeMethodsSupported, CodeChallengeMethodS256) {
		return fmt.Errorf("authorization server does not support required PKCE method %q", CodeChallengeMethodS256)
	}
	if !slices.Contains(meta.ScopesSupported, ScopeMCPTools) {
		return fmt.Errorf("authorization server does not support required scope %q", ScopeMCPTools)
	}
	return nil
}

func fetchJSON(ctx context.Context, httpClient *http.Client, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned HTTP %d", endpoint, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode JSON from %s: %w", endpoint, err)
	}
	return nil
}
