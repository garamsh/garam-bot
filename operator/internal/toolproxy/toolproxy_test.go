package toolproxy_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
	"github.com/garamsh/garam-bot/operator/internal/toolproxy"
)

const connector = "garam-system/garam-connector"

// credentials answers verified for every credential, or verifyErr, and podErr for its Pod, counting
// the Pods it was asked to read.
type credentials struct {
	verified          issuercredential.Verified
	verifyErr, podErr error
	podsRead          int
}

func (c *credentials) Verify(context.Context, string) (issuercredential.Verified, error) {
	return c.verified, c.verifyErr
}

func (c *credentials) CheckPod(context.Context, issuercredential.Verified) error {
	c.podsRead++
	return c.podErr
}

func TestIssuers_ReadsThePodOfTheServedIssuerAlone(t *testing.T) {
	served := &credentials{verified: issuercredential.Verified{Issuer: connector, Namespace: "garam-system"}}
	issuer, err := toolproxy.Issuers{Credentials: served, Issuer: connector}.Verify(context.Background(), "token")
	require.NoError(t, err)
	assert.Equal(t, connector, issuer)
	assert.Equal(t, 1, served.podsRead, "control: the served issuer's Pod is read")
	another := &credentials{verified: issuercredential.Verified{Issuer: "team-a/someone", Namespace: "team-a"}}
	issuer, err = toolproxy.Issuers{Credentials: another, Issuer: connector}.Verify(context.Background(), "token")
	require.NoError(t, err)
	assert.Equal(t, "team-a/someone", issuer, "another ServiceAccount is answered by its name, for the proxy's 403")
	assert.Zero(t, another.podsRead, "a Pod of a namespace the proxy may not read is read")
}

func TestIssuers_AnswersARefusedCredentialOrPodAsRefusedAndAnUnreadOneAsUnknown(t *testing.T) {
	verified := issuercredential.Verified{Issuer: connector}
	refused := fmt.Errorf("%w: expired", issuercredential.ErrCredential)
	unread := fmt.Errorf("%w: the API server is unreachable", issuercredential.ErrUnread)
	for name, c := range map[string]*credentials{
		"a refused credential": {verified: verified, verifyErr: refused},
		"a refused Pod":        {verified: verified, podErr: refused},
	} {
		_, err := toolproxy.Issuers{Credentials: c, Issuer: connector}.Verify(context.Background(), "token")
		assert.ErrorIs(t, err, proxy.ErrCredential, name)
	}
	for name, c := range map[string]*credentials{
		"unread keys":   {verified: verified, verifyErr: unread},
		"an unread Pod": {verified: verified, podErr: unread},
	} {
		_, err := toolproxy.Issuers{Credentials: c, Issuer: connector}.Verify(context.Background(), "token")
		require.Error(t, err, name)
		assert.False(t, errors.Is(err, proxy.ErrCredential), "%s refuses the credential: the proxy is unavailable", name)
	}
}
