package toolproxy

import "context"

// Issuers verifies the place's credential naming an issuer (ISS-1).
type Issuers interface {
	// Verify answers the issuer credential names, where it verifies against a key the place trusts, is
	// of interface 8's Audience, has not expired, and lives at most an hour. It answers ErrCredential
	// for one refused, and any other error where it cannot tell, which refuses nothing.
	Verify(ctx context.Context, credential string) (string, error)
}
