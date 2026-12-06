//go:build !linux

package daemon

import "errors"

// shareSocket refuses to admit anyone from a directory where there is no ACL to let them reach the
// socket with.
func shareSocket(_ string, _ bool, uids []int) error {
	if len(uids) == 0 {
		return nil
	}
	return errors.New("admitting people by a directory needs Linux's POSIX ACLs")
}

// UnshareSocketDir does nothing where shareSocket writes nothing.
func UnshareSocketDir(string, bool) error { return nil }
