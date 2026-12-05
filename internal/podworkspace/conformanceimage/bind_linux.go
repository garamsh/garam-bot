package main

import "syscall"

func bindTo(device string) func(string, string, syscall.RawConn) error {
	return func(_, _ string, raw syscall.RawConn) error {
		var bound error
		if err := raw.Control(func(fd uintptr) {
			bound = syscall.BindToDevice(int(fd), device) //nolint:gosec // a descriptor fits an int
		}); err != nil {
			return err
		}

		return bound
	}
}
