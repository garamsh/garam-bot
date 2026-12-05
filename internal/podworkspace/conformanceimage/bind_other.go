//go:build !linux

package main

import (
	"errors"
	"syscall"
)

func bindTo(string) func(string, string, syscall.RawConn) error {
	return func(string, string, syscall.RawConn) error {
		return errors.New("a socket is bound to an interface on Linux alone")
	}
}
