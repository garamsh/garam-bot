//go:build !linux && !darwin

package v1alpha1

import "errors"

// peerUID refuses on a system whose peer credentials this package does not read, so T-4 admits no one.
func peerUID(uintptr) (int, error) {
	return -1, errors.New("this system's peer credentials are not read")
}
