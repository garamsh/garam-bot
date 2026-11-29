package toolproxy

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// upstream carries the proxy's calls to the tools' servers and issuers, holding each to what CALL-3
// and CALL-4 let back:
//   - each call is sent on a context of its own, which carries the call's cancellation and none of its
//     values: httputil.ReverseProxy hangs a trace on the call's context that relays each 1xx answer,
//     a 103's headers among them, and a trace added beside it cannot stop that one;
//   - a server that has not begun its answer within timeout of the call, from the dial, the TLS
//     handshake and the sending of the body on, is broken off;
//   - an answer is passed on with no trailers, so no header CALL-3 drops reaches the harness after the
//     body.
type upstream struct {
	base http.RoundTripper
	// timeout bounds how long a tool's server or issuer may take to begin its answer, from the dial on.
	timeout time.Duration
}

func (u upstream) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(r.Context(), cancel)
	deadline := time.AfterFunc(u.timeout, cancel)
	response, err := u.base.RoundTrip(r.WithContext(ctx))
	deadline.Stop()
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	// A copy of the answer, so the trailers the transport fills into its own as the body is read are
	// not this one's.
	answer := *response
	answer.Trailer = nil
	answer.Header = response.Header.Clone()
	answer.Header.Del("Trailer")
	answer.Body = &endsWith{ReadCloser: response.Body, end: func() { stop(); cancel() }}
	return &answer, nil
}

// endsWith calls end once its body is closed.
type endsWith struct {
	io.ReadCloser
	once sync.Once
	end  func()
}

func (e *endsWith) Close() error {
	err := e.ReadCloser.Close()
	e.once.Do(e.end)
	return err
}
