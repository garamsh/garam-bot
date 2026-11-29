package client

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	v1alpha1 "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// ReferenceClient is the reference implementation of a Client: the smallest code that holds every rule
// of the client's side of interface 7 the suite holds, which the suite is shown to pass.
type ReferenceClient struct{}

// Start implements Client.
func (ReferenceClient) Start(ctx context.Context, place Place) (Process, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	p := &referenceProcess{place: place, key: key,
		base: strings.TrimRight(place.URL, "/") + v1alpha1.WorkspacesPath + place.Attachment}
	go p.run(ctx)
	return p, nil
}

type referenceProcess struct {
	place Place
	key   *ecdsa.PrivateKey
	base  string

	// authWait is the wait before the next request while the last was answered 401 (AUTH-2).
	authWait time.Duration

	mu    sync.Mutex
	phase workspace.Phase
}

func (p *referenceProcess) Phase() workspace.Phase {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.phase
}

// refusal is a refused call: its status and the Retry-After it carried.
type refusal struct {
	status     int
	retryAfter time.Duration
}

func (r *refusal) Error() string { return "refused: " + strconv.Itoa(r.status) }

func (p *referenceProcess) run(ctx context.Context) {
	backoff := time.Duration(0)
	acquired := false
	for ctx.Err() == nil {
		renew, err := p.pass(ctx, &acquired)
		if err == nil {
			backoff = 0
			if p.place.Sleep(ctx, renew) != nil {
				return
			}
			continue
		}
		var refused *refusal
		if errors.As(err, &refused) && refused.status == http.StatusUnauthorized {
			continue // AUTH-2's wait comes before the next request.
		}
		if backoff == 0 {
			backoff = time.Second
		}
		next := backoff
		backoff = min(backoff*2, time.Minute)
		if errors.As(err, &refused) && refused.retryAfter > 0 {
			next = min(max(next, refused.retryAfter), time.Minute)
		}
		if p.place.Sleep(ctx, next) != nil {
			return
		}
	}
}

// pass acquires the workspace where it is not acquired, and writes the tokens.
func (p *referenceProcess) pass(ctx context.Context, acquired *bool) (time.Duration, error) {
	if !*acquired {
		if err := p.acquire(ctx); err != nil {
			return 0, err
		}
		if err := p.write(ctx, []v1alpha1.File{adapterToken()}); err != nil {
			return 0, err
		}
		*acquired = true
	}
	body, _, err := p.call(ctx, http.MethodGet, "", nil)
	if err != nil {
		return 0, err
	}
	var space v1alpha1.Workspace
	if err := json.Unmarshal(body, &space); err != nil {
		return 0, err
	}
	if err := v1alpha1.CheckTrust(space.Model.Trust); err != nil {
		return 0, err
	}
	body, _, err = p.call(ctx, http.MethodPost, v1alpha1.TokensSuffix, nil)
	if err != nil {
		return 0, err
	}
	var tokens v1alpha1.SessionTokens
	if err := json.Unmarshal(body, &tokens); err != nil {
		return 0, err
	}
	files := []v1alpha1.File{adapterToken(), {Path: modelToken, Content: []byte(tokens.Model.Token)}}
	if space.Model.Trust != "" {
		files = append(files, v1alpha1.File{Path: modelTrust, Content: []byte(space.Model.Trust)})
	}
	shortest := tokens.Model.ExpiresIn
	for name, token := range tokens.Tools {
		files = append(files, v1alpha1.File{Path: v1alpha1.TokenDir + "tools/" + name + "/token", Content: []byte(token.Token)})
		shortest = min(shortest, token.ExpiresIn)
	}
	if err := p.write(ctx, files); err != nil {
		return 0, err
	}
	return min(40*time.Minute, time.Duration(shortest)*time.Second*2/3), nil
}

func adapterToken() v1alpha1.File {
	return v1alpha1.File{Path: agent.TokenPath, Content: []byte(rand.Text() + rand.Text())}
}

// acquire acquires the workspace until it runs, reading a pending one again after its Retry-After, or a
// back-off from 1 second doubling to 60 where it carries none (WS-3).
func (p *referenceProcess) acquire(ctx context.Context) error {
	method, backoff := http.MethodPut, time.Duration(0)
	for {
		body, header, err := p.call(ctx, method, "", nil)
		if err != nil {
			return err
		}
		var space v1alpha1.Workspace
		if err := json.Unmarshal(body, &space); err != nil {
			return err
		}
		phase := workspace.Phase(space.Phase)
		switch phase {
		case workspace.PhasePending, workspace.PhaseRunning, workspace.PhaseStopped, workspace.PhaseFailed:
		default:
			phase = workspace.PhaseUnknown // VER-2
		}
		p.mu.Lock()
		p.phase = phase
		p.mu.Unlock()
		if phase == workspace.PhaseRunning {
			return nil
		}
		method = http.MethodPut
		if phase == workspace.PhasePending {
			method = http.MethodGet
		}
		wait := time.Duration(0)
		if seconds, err := strconv.Atoi(header.Get(v1alpha1.HeaderRetryAfter)); err == nil && seconds > 0 && phase == workspace.PhasePending {
			wait = time.Duration(seconds) * time.Second
		} else {
			if backoff == 0 {
				backoff = time.Second
			}
			wait, backoff = backoff, min(backoff*2, time.Minute)
		}
		if err := p.place.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (p *referenceProcess) write(ctx context.Context, files []v1alpha1.File) error {
	body, err := json.Marshal(v1alpha1.Files{Files: files})
	if err != nil {
		return err
	}
	_, _, err = p.call(ctx, http.MethodPut, v1alpha1.FilesSuffix, body)
	return err
}

// call makes one request, waiting first as AUTH-2 says where the last was answered 401.
func (p *referenceProcess) call(ctx context.Context, method, suffix string, body []byte) ([]byte, http.Header, error) {
	if p.authWait > 0 {
		if err := p.place.Sleep(ctx, p.authWait); err != nil {
			return nil, nil, err
		}
	}
	pem, err := os.ReadFile(p.place.TrustFile)
	if err != nil {
		return nil, nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, nil, errors.New("the trust file holds no certificate")
	}
	credential, err := os.ReadFile(p.place.CredentialFile)
	if err != nil {
		return nil, nil, err
	}
	bearer := string(bytes.TrimSpace(credential))
	target := p.base + suffix
	proof, err := p.proof(method, target, bearer)
	if err != nil {
		return nil, nil, err
	}
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set(v1alpha1.HeaderProof, proof)
	client := &http.Client{
		Timeout:       30 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return nil, nil, err
	}
	if response.StatusCode == http.StatusUnauthorized {
		p.authWait = min(max(p.authWait*2, time.Second), time.Minute)
	} else {
		p.authWait = 0
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return answer, response.Header, nil
	}
	refused := &refusal{status: response.StatusCode}
	if seconds, err := strconv.Atoi(response.Header.Get(v1alpha1.HeaderRetryAfter)); err == nil && seconds > 0 {
		refused.retryAfter = time.Duration(seconds) * time.Second
	}
	return nil, nil, refused
}

// proof is a DPoP proof of the request, bound to the credential (PROOF-1).
func (p *referenceProcess) proof(method, target, credential string) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: p.key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(credential))
	return jwt.Signed(signer).Claims(map[string]any{
		"htm": method, "htu": target, "iat": p.place.Now().Unix(), "jti": rand.Text(),
		"ath": base64.RawURLEncoding.EncodeToString(digest[:]),
	}).Serialize()
}
