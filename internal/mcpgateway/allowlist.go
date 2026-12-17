package mcpgateway

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

type instanceRule struct {
	exactURL       string
	exactOrigin    string
	exactHost      string
	wildcardSuffix string // e.g. ".polario.de"
}

// InstancePolicy restricts which Polario instance URLs users may connect to via the gateway.
// An empty policy allows any valid normalized Polario URL.
type InstancePolicy struct {
	rules       []instanceRule
	suggestions []string
}

// ParseInstancePolicy parses hostnames, wildcard host patterns (*.polario.de), or full URLs.
func ParseInstancePolicy(patterns []string) (*InstancePolicy, error) {
	policy := &InstancePolicy{}
	seenSuggestions := map[string]struct{}{}

	for _, entry := range patterns {
		for _, part := range strings.Split(entry, ",") {
			raw := strings.TrimSpace(part)
			if raw == "" {
				continue
			}

			if strings.HasPrefix(raw, "*.") {
				base := strings.ToLower(strings.TrimPrefix(raw, "*."))
				if base == "" || strings.ContainsAny(base, "/*?#:@ ") {
					return nil, fmt.Errorf("invalid wildcard instance pattern %q", raw)
				}
				policy.rules = append(policy.rules, instanceRule{
					wildcardSuffix: "." + base,
				})
				continue
			}

			if strings.Contains(raw, "://") {
				norm, err := config.NormalizeInstanceURL(raw)
				if err != nil {
					return nil, fmt.Errorf("invalid allowed instance URL %q: %w", raw, err)
				}
				parsed, err := url.Parse(norm)
				if err != nil || parsed.Host == "" {
					return nil, fmt.Errorf("invalid allowed instance URL %q", raw)
				}
				origin := strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
				policy.rules = append(policy.rules, instanceRule{
					exactURL:    norm,
					exactOrigin: origin,
				})
				if _, ok := seenSuggestions[norm]; !ok {
					seenSuggestions[norm] = struct{}{}
					policy.suggestions = append(policy.suggestions, norm)
				}
				continue
			}

			norm, err := config.NormalizeInstanceURL(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid allowed instance host %q: %w", raw, err)
			}
			parsed, err := url.Parse(norm)
			if err != nil || parsed.Hostname() == "" {
				return nil, fmt.Errorf("invalid allowed instance host %q", raw)
			}
			policy.rules = append(policy.rules, instanceRule{
				exactHost: strings.ToLower(parsed.Hostname()),
			})
			if _, ok := seenSuggestions[norm]; !ok {
				seenSuggestions[norm] = struct{}{}
				policy.suggestions = append(policy.suggestions, norm)
			}
		}
	}

	return policy, nil
}

// Restricted reports whether the policy enforces an explicit allowlist.
func (p *InstancePolicy) Restricted() bool {
	return p != nil && len(p.rules) > 0
}

// Allowed checks whether normalizedURL satisfies the allowlist.
func (p *InstancePolicy) Allowed(normalizedURL string) bool {
	if p == nil || len(p.rules) == 0 {
		return true
	}

	parsed, err := url.Parse(normalizedURL)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())

	for _, r := range p.rules {
		if r.exactURL != "" && normalizedURL == r.exactURL {
			return true
		}
		if r.exactHost != "" && host == r.exactHost {
			return true
		}
		if r.wildcardSuffix != "" && strings.HasSuffix(host, r.wildcardSuffix) && len(host) > len(r.wildcardSuffix) {
			return true
		}
	}
	return false
}

// Suggestions returns explicit non-wildcard instance URLs configured in the policy.
func (p *InstancePolicy) Suggestions() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.suggestions)
}

// ValidateUpstreamEndpoint ensures an upstream OAuth or MCP endpoint uses a safe
// scheme (https:// or loopback http://), has no userinfo or fragment, and
// complies with the instance allowlist when configured.
func (p *InstancePolicy) ValidateUpstreamEndpoint(rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return fmt.Errorf("upstream endpoint URL is empty")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("parse upstream endpoint %q: %w", rawURL, err)
	}
	if parsed.User != nil || parsed.Fragment != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return fmt.Errorf("invalid upstream endpoint %q", rawURL)
	}

	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	switch scheme {
	case "https":
	case "http":
		if !loopback {
			return fmt.Errorf("upstream endpoint %q must use https://", rawURL)
		}
	default:
		return fmt.Errorf("unsupported upstream endpoint scheme %q", parsed.Scheme)
	}

	origin := scheme + "://" + strings.ToLower(parsed.Host)
	if !p.allowedOrigin(origin, host) {
		return fmt.Errorf("upstream endpoint %q is not allowed by instance policy", origin)
	}
	return nil
}

func (p *InstancePolicy) allowedOrigin(origin, host string) bool {
	if p == nil || len(p.rules) == 0 {
		return true
	}
	for _, r := range p.rules {
		if r.exactOrigin != "" && origin == r.exactOrigin {
			return true
		}
		if r.exactHost != "" && host == r.exactHost {
			return true
		}
		if r.wildcardSuffix != "" && strings.HasSuffix(host, r.wildcardSuffix) && len(host) > len(r.wildcardSuffix) {
			return true
		}
	}
	return false
}

// ValidateDiscovery verifies that all URLs returned by upstream OAuth discovery
// satisfy ValidateUpstreamEndpoint, preventing SSRF and open-redirect attacks
// via malicious metadata documents.
func (p *InstancePolicy) ValidateDiscovery(discovery auth.DiscoveryResult) error {
	endpoints := []struct {
		name string
		raw  string
	}{
		{name: "authorization_endpoint", raw: discovery.AuthorizationEndpoint},
		{name: "token_endpoint", raw: discovery.TokenEndpoint},
		{name: "registration_endpoint", raw: discovery.RegistrationEndpoint},
		{name: "resource", raw: discovery.Resource},
	}
	for _, ep := range endpoints {
		if err := p.ValidateUpstreamEndpoint(ep.raw); err != nil {
			return fmt.Errorf("%s: %w", ep.name, err)
		}
	}
	return nil
}
