package bottoken

import "github.com/garamsh/garam-bot/operator/internal/certificate"

// TrustStore publishes the certificates a bot's process trusts the server by (interface 6's T-1).
type TrustStore = certificate.Publisher
