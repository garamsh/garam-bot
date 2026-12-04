package workspacewire

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// socketPath returns the path of endpoint, unix://<absolute path ending in .sock> (WIRE-1).
func socketPath(endpoint string) (string, error) {
	path, found := strings.CutPrefix(endpoint, "unix://")
	if !found || !filepath.IsAbs(path) || !strings.HasSuffix(path, ".sock") {
		return "", fmt.Errorf("%w: endpoint %q is not unix://<absolute path>.sock", v1alpha1.ErrInvalid, endpoint)
	}

	return path, nil
}

// Connect returns a connection to the provider at endpoint, in plaintext. It does not wait for the
// provider to be there: each call connects as it needs to.
func Connect(endpoint string) (*grpc.ClientConn, error) {
	path, err := socketPath(endpoint)
	if err != nil {
		return nil, err
	}
	// A dialer of its own, so that no character of the path is read as part of a URL.
	return grpc.NewClient("passthrough:///localhost",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}))
}

// Listen makes the socket of endpoint with mode 0600, in a directory that only its owner may use,
// which it creates with mode 0700 when it does not exist (WIRE-2). It refuses a directory that
// another account may enter or write to, and replaces a socket an earlier process left.
func Listen(endpoint string) (net.Listener, error) {
	path, err := socketPath(endpoint)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("socket directory %s has mode %o: want one only its owner may use, as 0700", dir, info.Mode().Perm())
	}
	switch left, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case left.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("%s exists and is not a socket", path)
	default:
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// The directory keeps every other account out until the mode is set.
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(err, listener.Close())
	}

	return listener, nil
}
