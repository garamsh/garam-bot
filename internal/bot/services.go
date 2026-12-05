package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

// ServiceExchanger answers a token of one audience under the bot's own identity, and how long it
// lives. TokenSource is one.
type ServiceExchanger interface {
	Exchange(ctx context.Context, audience string) (string, time.Duration, error)
}

// Why a service has no token in the workspace, as the status names it.
const (
	// ServiceNoControllerBinding: the Bot is not run under a controller binding.
	ServiceNoControllerBinding = "noControllerBinding"
	// ServicePlaceAudience: the service's audience is one the place's own services accept.
	ServicePlaceAudience = "placeAudience"
	// ServiceEndpointRefused: the controller's token endpoint is not where the place configured it.
	ServiceEndpointRefused = "tokenEndpointRefused"
	// ServiceExchangeFailed: the latest exchange failed, and is made again.
	ServiceExchangeFailed = "exchangeFailed"
)

// ServiceStatus is one declared service, and why its latest write carried no token for it, empty
// where it carried one. It names no audience and no token.
type ServiceStatus struct {
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"`
}

// placeAudiences are the audiences a place's own services accept (interface 1's TOOL-2). The
// Kubernetes API server's, which default to its service account issuer, are read from the place
// credential's iss.
var placeAudiences = []string{"garam-workspace", "garam-connector", "garam-model-gateway", "garam-tool-proxy"}

// Services answers the declared services a session names: those not held unavailable (interface 1's
// SVC-2). One whose exchange failed stays named, its token file being read again at each call.
func (w *Workspace) Services() []v1alpha1.ServicePermission {
	w.mu.Lock()
	defer w.mu.Unlock()
	var presented []v1alpha1.ServicePermission
	for _, s := range w.cfg.Services {
		if w.held[s.Name] == "" {
			presented = append(presented, s)
		}
	}
	return presented
}

// holdServices holds unavailable what no exchange is ever made for.
func (w *Workspace) holdServices() {
	issuer := credentialIssuer(w.cfg.CredentialFile)
	for _, s := range w.cfg.Services {
		switch {
		case w.cfg.Identity == nil:
			w.held[s.Name] = ServiceNoControllerBinding
		case slices.Contains(placeAudiences, s.Audience) || s.Audience == issuer:
			w.held[s.Name] = ServicePlaceAudience
		}
		w.status.Services = append(w.status.Services, ServiceStatus{Name: s.Name, Reason: w.held[s.Name]})
	}
}

// credentialIssuer is the iss of the place's credential, empty where it is no JWT. It is not
// verified: it only narrows what is exchanged.
func credentialIssuer(file string) string {
	read, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	token, err := jwt.ParseSigned(string(bytes.TrimSpace(read)), []jose.SignatureAlgorithm{jose.RS256, jose.ES256})
	if err != nil {
		return ""
	}
	var claims jwt.Claims
	if token.UnsafeClaimsWithoutVerification(&claims) != nil {
		return ""
	}
	return claims.Issuer
}

// exchangeServices exchanges a token for each service not held for good, and answers their files, how
// long they stand before they are written again, zero with none, and the exchanges' failures.
func (w *Workspace) exchangeServices(ctx context.Context) ([]access.File, time.Duration, error) {
	var files []access.File
	var stand time.Duration
	var failures []error
	for i, s := range w.cfg.Services {
		w.mu.Lock()
		held := w.held[s.Name]
		w.mu.Unlock()
		if held == ServiceNoControllerBinding || held == ServicePlaceAudience {
			continue
		}
		token, life, err := w.cfg.Identity.Exchange(ctx, s.Audience)
		reason, hold := "", ""
		switch {
		case errors.Is(err, ErrEndpointRefused):
			reason, hold = ServiceEndpointRefused, ServiceEndpointRefused
		case err != nil:
			reason = ServiceExchangeFailed
		}
		w.mu.Lock()
		w.held[s.Name] = hold
		w.status.Services[i].Reason = reason
		w.mu.Unlock()
		if err != nil {
			failures = append(failures, fmt.Errorf("no token for the service %q: %w", s.Name, err))
			continue
		}
		files = append(files, access.File{Path: ServiceTokenPath(s.Name), Content: []byte(token)})
		if next := renewal(int64(life / time.Second)); stand == 0 || next < stand {
			stand = next
		}
	}
	return files, stand, errors.Join(failures...)
}
