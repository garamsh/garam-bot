package bottoken

import (
	"context"
	"net"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
)

// Serve publishes the serving certificate, then answers on listener until ctx ends, replacing the
// certificate before it expires. A successor is published beside the certificate served, and served only
// after Propagation, so a bot's process trusts it before it is answered (T-1).
func (s *service) Serve(ctx context.Context, listener net.Listener) error {
	return certificate.Server{
		Handler:     s.handler(),
		CommonName:  "garam-connector bot token",
		DNSNames:    s.cfg.DNSNames,
		Trust:       s.cfg.Trust,
		Log:         s.cfg.Log,
		Now:         s.cfg.Now,
		Validity:    s.cfg.Validity,
		Propagation: s.cfg.Propagation,
	}.Serve(ctx, listener)
}
