package main

import "github.com/garamsh/garam-bot/operator/internal/workspaceaccess"

// stubModelIssuer is nil in a released place server: the Pod place's model issuer is the chart's model
// gateway's, or none. The end-to-end suite's build sets it (issuer_e2e.go).
var stubModelIssuer func() workspaceaccess.ModelIssuer
