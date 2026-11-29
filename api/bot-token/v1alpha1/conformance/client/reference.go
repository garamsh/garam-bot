package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	v1alpha1 "github.com/garamsh/garam-bot/api/bot-token/v1alpha1"
)

// ReferenceClient is the reference implementation of a Client: the smallest code that holds every rule
// of the client's side of interface 6, which the suite is shown to pass.
type ReferenceClient struct{}

// Start implements Client.
func (ReferenceClient) Start(ctx context.Context, place Place) (Process, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	p := &referenceProcess{place: place, key: key, renew: make(chan struct{}, 1)}
	go p.run(ctx)
	return p, nil
}

type referenceProcess struct {
	place Place
	key   *ecdsa.PrivateKey
	renew chan struct{}

	htu, nonce string

	mu      sync.Mutex
	token   string
	expires time.Time
}

func (p *referenceProcess) Token() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.place.Now().Before(p.expires) {
		return ""
	}
	return p.token
}

func (p *referenceProcess) Refused(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if token == "" || token != p.token {
		return
	}
	p.token = ""
	select {
	case p.renew <- struct{}{}:
	default:
	}
}

func (p *referenceProcess) run(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		next, asked, err := p.obtain(ctx)
		if err != nil {
			next = wait
			if asked > next {
				next = min(asked, time.Minute)
			}
			wait = min(wait*2, time.Minute)
		} else {
			wait = time.Second
		}
		// A renewal at once is a wait the suite's clock never ends.
		woken := make(chan struct{})
		sleep, stop := context.WithCancel(ctx)
		go func() {
			defer close(woken)
			select {
			case <-p.renew:
				stop()
			case <-sleep.Done():
			}
		}()
		_ = p.place.Sleep(sleep, next)
		stop()
		<-woken
	}
}

// obtain makes one attempt, and answers how long to wait before the next, and what the connector asked.
func (p *referenceProcess) obtain(ctx context.Context) (time.Duration, time.Duration, error) {
	roots, err := roots(p.place.TrustFile)
	if err != nil {
		return 0, 0, err
	}
	client := &http.Client{
		Timeout:       30 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	for range 3 {
		credential, err := os.ReadFile(p.place.CredentialFile)
		if err != nil {
			return 0, 0, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.place.URL, "/")+v1alpha1.TokenPath, nil)
		if err != nil {
			return 0, 0, err
		}
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(credential)))
		if p.htu != "" {
			proof, err := p.proof()
			if err != nil {
				return 0, 0, err
			}
			request.Header.Set(v1alpha1.HeaderProof, proof)
		}
		response, err := client.Do(request)
		if err != nil {
			return 0, 0, err
		}
		var token v1alpha1.Token
		var refusal v1alpha1.ErrorBody
		decoder := json.NewDecoder(response.Body)
		if response.StatusCode == http.StatusOK {
			err = decoder.Decode(&token)
		} else {
			_ = decoder.Decode(&refusal)
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			if err != nil || token.AccessToken == "" || token.TokenType != v1alpha1.TokenTypeDPoP || token.ExpiresIn <= 0 {
				return 0, 0, errors.New("no DPoP token")
			}
			life := time.Duration(token.ExpiresIn) * time.Second
			p.mu.Lock()
			p.token, p.expires = token.AccessToken, p.place.Now().Add(life)
			p.mu.Unlock()
			return life * 2 / 3, 0, nil
		}
		if refusal.Error == v1alpha1.CodeUseDPoPNonce && refusal.HTU != "" {
			p.htu, p.nonce = refusal.HTU, response.Header.Get(v1alpha1.HeaderNonce)
			continue
		}
		var asked time.Duration
		if seconds, err := strconv.Atoi(response.Header.Get(v1alpha1.HeaderRetryAfter)); err == nil && seconds > 0 {
			asked = time.Duration(seconds) * time.Second
		}
		return 0, asked, errors.New("refused: " + string(refusal.Error))
	}
	return 0, 0, errors.New("the connector asked for a nonce once more than it is answered")
}

func (p *referenceProcess) proof() (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: p.key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		return "", err
	}
	claims := map[string]any{"htm": http.MethodPost, "htu": p.htu, "iat": p.place.Now().Unix(), "jti": rand.Text()}
	if p.nonce != "" {
		claims["nonce"] = p.nonce
	}
	return jwt.Signed(signer).Claims(claims).Serialize()
}

func roots(file string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("the trust file holds no certificate")
	}
	return pool, nil
}
