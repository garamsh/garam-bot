package kube_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential/kube"
)

// The adapter runs over a client of an API server that answers the two discovery documents.
func TestKeys_ReadsTheIssuerAndItsKeysAndRefusesADiscoveryOfNoIssuer(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "ES256", Use: "sig"}}}
	const issuer = "https://kubernetes.default.svc"
	read := func(named string) kube.Keys {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				_ = json.NewEncoder(w).Encode(map[string]string{"issuer": named})
			case "/openid/v1/jwks":
				_ = json.NewEncoder(w).Encode(set)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
		require.NoError(t, err)
		return kube.Keys{Kube: client}
	}

	answered, err := read(issuer).Keys(context.Background())
	require.NoError(t, err)
	assert.Equal(t, issuer, answered.URL)
	assert.NotEmpty(t, answered.Keys.Key("k"), "the API server's key is not read")

	_, err = read("").Keys(context.Background())
	assert.ErrorContains(t, err, "names no issuer")
}
