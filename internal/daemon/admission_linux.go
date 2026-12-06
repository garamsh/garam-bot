package daemon

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// The kernel's form of a POSIX access ACL, the value of aclAttr: a version, then one entry of tag,
// permission and id each, little-endian, ordered by tag and then id.
const (
	aclAttr    = "system.posix_acl_access"
	aclVersion = 2

	aclUserObj  = 0x01
	aclUser     = 0x02
	aclGroupObj = 0x04
	aclMask     = 0x10
	aclOther    = 0x20

	aclNoID = 1<<32 - 1

	aclRead    = 4
	aclWrite   = 2
	aclExecute = 1
)

// ownerUID is the uid that owns what info describes.
func ownerUID(info fs.FileInfo) int {
	return int(info.Sys().(*syscall.Stat_t).Uid)
}

// shareSocket sets the ACLs of the socket and of its directory so that each of uids reaches the
// socket: search on the directory, read and write on the socket. The owner and the group keep what
// T-3's modes give them, and with no uids the modes are all that is left.
func shareSocket(socket string, group bool, uids []int) error {
	var dirGroup, socketGroup uint16
	if group {
		dirGroup, socketGroup = aclExecute, aclRead|aclWrite
	}
	// The socket first: until the directory lets a uid in, the socket's entry reaches nobody.
	if err := setACL(socket, aclRead|aclWrite, socketGroup, aclRead|aclWrite, uids); err != nil {
		return err
	}
	return setACL(filepath.Dir(socket), aclRead|aclWrite|aclExecute, dirGroup, aclExecute, uids)
}

// setACL writes path's access ACL: owner for its user, group for its group, named for each of uids
// and nothing for others. Without uids the kernel keeps it as the mode bits alone.
func setACL(path string, owner, group, named uint16, uids []int) error {
	acl := binary.LittleEndian.AppendUint32(nil, aclVersion)
	entry := func(tag, perm uint16, id uint32) {
		acl = binary.LittleEndian.AppendUint16(acl, tag)
		acl = binary.LittleEndian.AppendUint16(acl, perm)
		acl = binary.LittleEndian.AppendUint32(acl, id)
	}
	entry(aclUserObj, owner, aclNoID)
	for _, uid := range uids {
		entry(aclUser, named, uint32(uid))
	}
	entry(aclGroupObj, group, aclNoID)
	if len(uids) > 0 {
		entry(aclMask, named|group, aclNoID)
	}
	entry(aclOther, 0, aclNoID)
	if err := unix.Setxattr(path, aclAttr, acl, 0); err != nil {
		return fmt.Errorf("set the ACL of %s: %w", path, err)
	}
	return nil
}

// UnshareSocketDir takes back the entries an earlier start left on the socket's directory, whose
// mode would otherwise show the ACL's mask as the group's permission and be refused by T-3's check.
// A directory with no ACL, or none at all, is left as it is.
func UnshareSocketDir(socket string, group bool) error {
	dir := filepath.Dir(socket)
	if _, err := unix.Getxattr(dir, aclAttr, nil); err != nil {
		if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read the ACL of %s: %w", dir, err)
	}
	var perm uint16
	if group {
		perm = aclExecute
	}
	return setACL(dir, aclRead|aclWrite|aclExecute, perm, 0, nil)
}
