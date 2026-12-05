package bot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// The names of an RFC 8693 exchange.
const (
	grantExchange   = "urn:ietf:params:oauth:grant-type:token-exchange"
	typeAccessToken = "urn:ietf:params:oauth:token-type:access_token"
	typeJWT         = "urn:ietf:params:oauth:token-type:jwt"
	// maxServiceLife is the longest a token in a workspace may live (interface 2's CRED-1).
	maxServiceLife = time.Hour
)

// ErrEndpointRefused is a token endpoint the place did not configure: the bot's token is not sent to
// it, and no system root stands in for the place's.
var ErrEndpointRefused = errors.New("the controller's token endpoint is not at an origin the place configured")

// exchangeEndpoint is where the place has its controller's token endpoint reached: origin is the one
// origin the endpoint may be of, url the base it is dialled at, and root the certificates it is
// verified against. It is the mailbox's configuration, until a controller binding file replaces it
// (ADR 0054 decision 2).
type exchangeEndpoint struct {
	url, origin string
	// root and client are guarded by TokenSource.mu.
	root   placeTrust
	client *http.Client
}

// ExchangeAt names where the place has the controller's token endpoint reached, as exchangeEndpoint
// reads it. Without it every exchange is refused.
func (s *TokenSource) ExchangeAt(url, origin, rootFile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endpoint = exchangeEndpoint{url: url, origin: origin, root: placeTrust{file: rootFile}}
}

// Exchange exchanges the bot's controller token for a token of audience alone, bound to no key, by
// RFC 8693 at the controller's token endpoint, with a proof of the process's key, and answers the
// token and how long it lives. It waits for the first attempt to obtain the controller token to end,
// which is when the endpoint is learned (interface 6's NONCE-1). Neither token reaches an error.
func (s *TokenSource) Exchange(ctx context.Context, audience string) (string, time.Duration, error) {
	select {
	case <-s.attempted:
	case <-ctx.Done():
		return "", 0, ctx.Err()
	}
	htu, nonce := s.signing()
	if htu == "" {
		return "", 0, errors.New("the controller's token endpoint is not known yet")
	}
	target, err := s.endpoint.target(htu)
	if err != nil {
		return "", 0, err
	}
	subject := s.Token()
	if subject == "" {
		return "", 0, errors.New("the bot holds no controller token to exchange")
	}
	client, err := s.endpointClient()
	if err != nil {
		return "", 0, err
	}
	form := url.Values{
		"grant_type":           {grantExchange},
		"subject_token":        {subject},
		"subject_token_type":   {typeAccessToken},
		"audience":             {audience},
		"requested_token_type": {typeJWT},
	}.Encode()
	for range nonceTries + 1 {
		claims := postClaims(htu, nonce)
		// The endpoint requires the proof to name the subject_token it comes with.
		claims["ath"] = tokenHash(subject)
		proof, err := s.sign(claims)
		if err != nil {
			return "", 0, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form))
		if err != nil {
			return "", 0, fmt.Errorf("ask the token endpoint: %w", err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set(headerProof, proof)
		response, err := client.Do(request)
		if err != nil {
			return "", 0, fmt.Errorf("ask the token endpoint: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
		_ = response.Body.Close()
		if err != nil {
			return "", 0, fmt.Errorf("read the token endpoint's answer: %w", err)
		}
		if response.StatusCode == http.StatusOK {
			return serviceToken(body)
		}
		refused := &refusal{by: "the token endpoint", Status: response.StatusCode}
		_ = json.Unmarshal(body, refused)
		if seconds, err := strconv.Atoi(response.Header.Get(headerRetryAfter)); err == nil && seconds > 0 {
			return "", 0, waitError{refusal: refused, after: time.Duration(seconds) * time.Second}
		}
		answered := response.Header.Get(headerNonce)
		if refused.Code != codeUseNonce || answered == "" {
			if response.StatusCode == http.StatusUnauthorized {
				s.Refused(subject)
			}
			return "", 0, refused
		}
		nonce = answered
	}
	return "", 0, errors.New("the token endpoint asked for a nonce once more than it is answered")
}

// serviceToken reads an exchange's answer: a token bound to no key that expires within the hour.
func serviceToken(body []byte) (string, time.Duration, error) {
	var token struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &token); err != nil || token.AccessToken == "" {
		return "", 0, errors.New("the token endpoint answered no token")
	}
	if strings.EqualFold(token.TokenType, "DPoP") {
		return "", 0, errors.New("the token endpoint answered a token bound to a key, which a workspace cannot present")
	}
	if token.ExpiresIn <= 0 || token.ExpiresIn > int64(maxServiceLife/time.Second) {
		return "", 0, errors.New("the token endpoint answered a token with no expiry within the hour")
	}
	return token.AccessToken, time.Duration(token.ExpiresIn) * time.Second, nil
}

// target is the address htu is dialled at: its path below the configured base, where htu is of the
// configured origin, and a refusal otherwise.
func (e *exchangeEndpoint) target(htu string) (string, error) {
	u, err := url.Parse(htu)
	if err != nil || e.url == "" || e.root.file == "" || !canonicalOrigin(e.origin) ||
		u.User != nil || u.Opaque != "" || u.Scheme+"://"+u.Host != e.origin {
		return "", ErrEndpointRefused
	}
	return strings.TrimRight(e.url, "/") + u.EscapedPath(), nil
}

// endpointClient answers the client trusting the endpoint's configured root alone, built again when
// the root file changes. It follows no redirect, and goes through the proxy the environment names.
func (s *TokenSource) endpointClient() (*http.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed, err := s.endpoint.root.read()
	if err != nil {
		return nil, fmt.Errorf("read the token endpoint's root: %w", err)
	}
	if changed || s.endpoint.client == nil {
		proxy := httpproxy.FromEnvironment().ProxyFunc()
		s.endpoint.client = &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				Proxy:           func(r *http.Request) (*url.URL, error) { return proxy(r.URL) },
				TLSClientConfig: &tls.Config{RootCAs: s.endpoint.root.roots, MinVersion: tls.VersionTLS12},
			},
			// A redirect would carry the token wherever it pointed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return s.endpoint.client, nil
}
