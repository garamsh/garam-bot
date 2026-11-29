package toolproxy

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// Serving says whether the proxy may serve no pair now, while its successor is not yet trusted, as
// replicaserving.Serving's Pending does.
type Serving interface {
	Pending() (time.Duration, bool)
}

// WhileTrusted answers every call 503 temporarily_unavailable with Retry-After while serving is
// pending, and passes it to next otherwise: a workspace holding the roots of the earlier pair would
// refuse the pair this replica serves (T-3).
func WhileTrusted(serving Serving, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wait, pending := serving.Pending()
		if !pending {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set(interface8.HeaderRetryAfter, strconv.Itoa(max(1, int((wait+time.Second-1)/time.Second))))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(interface8.ErrorBody{
			Error: interface8.CodeTemporarilyUnavailable, Description: "the proxy's serving certificate is not yet trusted",
		})
	})
}
