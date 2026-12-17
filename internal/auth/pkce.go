package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

const (
	pkceVerifierBytes = 48
	oauthStateBytes   = 32
)

// GenerateCodeVerifier generates a cryptographically random RFC 7636 PKCE code verifier.
func GenerateCodeVerifier() (string, error) {
	return RandomBase64URL(pkceVerifierBytes)
}

// CodeChallengeS256 derives the RFC 7636 S256 code challenge for verifier.
func CodeChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// GenerateState generates a cryptographically random OAuth2 state token.
func GenerateState() (string, error) {
	return RandomBase64URL(oauthStateBytes)
}

// RandomBase64URL returns numBytes of crypto/rand entropy encoded as unpadded base64url.
func RandomBase64URL(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
