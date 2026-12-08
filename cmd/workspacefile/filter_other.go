//go:build !linux

package main

import (
	"errors"
	"net/netip"
)

// installFilter is the helper's on Linux alone, where it runs in a workspace's network namespace.
func installFilter(string, []netip.Prefix) error {
	return errors.New("the file helper filters a network on Linux alone")
}

// installAllowFilter is the helper's on Linux alone, where it runs in a workspace's network
// namespace.
func installAllowFilter(string, []netip.Prefix, []netip.Addr) error {
	return errors.New("the file helper filters a network on Linux alone")
}
