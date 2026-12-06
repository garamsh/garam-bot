package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

// DefaultAdmitDir is the directory a packaged daemon reads its admitted people from, and
// "garam-bot admit" writes (ADR 0057).
const DefaultAdmitDir = "/etc/garam-bot/admit.d"

// maxAdmitted bounds the uids a directory admits, so that their ACL entries stay below what an
// extended attribute holds: one block, 4 KiB, on ext4.
const maxAdmitted = 500

// AdmissionOptions is what NewAdmission is given.
type AdmissionOptions struct {
	// Dir holds one file per admitted uid, named by the uid in decimal. Its content is not read.
	// Empty, the uids are Static alone and the socket is left as it was made.
	Dir string
	// Static are admitted whatever Dir holds, and reach the socket by its mode and group alone.
	Static []int
	// Socket is the API's socket, in a directory of its own.
	Socket string
	// SocketGroup says the socket and its directory are shared with a group (T-3).
	SocketGroup bool
	Logger      *slog.Logger
}

// Admission is who the daemon admits to its socket (T-4): the static uids, and those Dir names now,
// each of which it also lets reach the socket by a POSIX ACL entry.
type Admission struct {
	opts AdmissionOptions

	mu sync.RWMutex
	// named are the uids of Dir that are admitted.
	named []int
	// shared are the uids the ACLs name, nil before they are first written.
	shared  []int
	problem string
}

// NewAdmission returns the admission of opts. Refresh reads Dir.
func NewAdmission(opts AdmissionOptions) *Admission {
	return &Admission{opts: opts}
}

// UIDs are the uids admitted now.
func (a *Admission) UIDs() []int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Concat(a.opts.Static, a.named)
}

// Run reads Dir again every second until ctx ends.
func (a *Admission) Run(ctx context.Context) {
	if a.opts.Dir == "" {
		return
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.Refresh()
		}
	}
}

// Refresh reads Dir and brings the ACLs and the admitted uids to what it names. A uid no longer
// named is refused before its ACL entry goes, and a new one is admitted once its entry is there. A
// directory that cannot be trusted or read names nobody.
func (a *Admission) Refresh() {
	if a.opts.Dir == "" {
		return
	}
	uids, err := readAdmitDir(a.opts.Dir)

	a.mu.Lock()
	defer a.mu.Unlock()
	a.named = slices.DeleteFunc(a.named, func(uid int) bool { return !slices.Contains(uids, uid) })
	if a.shared == nil || !slices.Equal(a.shared, uids) {
		if aclErr := shareSocket(a.opts.Socket, a.opts.SocketGroup, uids); aclErr != nil {
			a.report(errors.Join(err, aclErr))
			a.shared = nil
			return
		}
		a.shared = append([]int{}, uids...)
		a.opts.Logger.Info("the socket's admitted people changed", "uids", uids)
	}
	a.named = slices.Clone(uids)
	a.report(err)
}

// report logs err once for as long as it stays the same.
func (a *Admission) report(err error) {
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	if problem != a.problem && problem != "" {
		a.opts.Logger.Error("read the admitted people", "dir", a.opts.Dir, "error", problem)
	}
	a.problem = problem
}

// readAdmitDir is the uids dir names, sorted. A dir that does not exist names none. An entry whose
// name starts with "." is skipped; any other that is not a uid is left out and named in the error,
// beside the uids that were read. Past maxAdmitted the highest uids are left out. A dir that it or
// its parent do not pass trusted names none.
func readAdmitDir(dir string) ([]int, error) {
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := trusted(path); errors.Is(err, fs.ErrNotExist) {
			return []int{}, nil
		} else if err != nil {
			return []int{}, err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []int{}, err
	}
	uids, bad := []int{}, []error{}
	for _, entry := range entries {
		name := entry.Name()
		if name[0] == '.' {
			continue
		}
		uid, err := parseUID(name)
		if err != nil || !entry.Type().IsRegular() {
			bad = append(bad, fmt.Errorf("%s is not a file named by a uid", filepath.Join(dir, name)))
			continue
		}
		uids = append(uids, uid)
	}
	slices.Sort(uids)
	if len(uids) > maxAdmitted {
		bad = append(bad, fmt.Errorf("%s names %d uids, and %d are admitted at most: %d and above are not",
			dir, len(uids), maxAdmitted, uids[maxAdmitted]))
		uids = uids[:maxAdmitted]
	}
	return uids, errors.Join(bad...)
}

// trusted says whether path is a directory, not a link to one, that no account but root or the
// daemon's own may change.
func trusted(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is no directory", path)
	}
	if owner := ownerUID(info); owner != 0 && owner != os.Geteuid() {
		return fmt.Errorf("%s is owned by uid %d, neither root nor the daemon's account", path, owner)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s has mode %v: another account may write it", path, info.Mode().Perm())
	}
	return nil
}

// parseUID reads a uid written in decimal. The largest 32-bit number is no uid.
func parseUID(s string) (int, error) {
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || n == 1<<32-1 || strconv.FormatUint(n, 10) != s {
		return 0, fmt.Errorf("%q is not a uid", s)
	}
	return int(n), nil
}

// Admit writes uid's file into dir, making dir where there is none. A daemon reading dir admits uid
// from its next read.
func Admit(dir string, uid int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, strconv.Itoa(uid))
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		return err
	}
	// The umask masks the modes above, and the daemon's account has to list dir.
	return errors.Join(os.Chmod(dir, 0o755), os.Chmod(path, 0o644))
}

// Revoke removes uid's file from dir. A uid with no file is revoked already.
func Revoke(dir string, uid int) error {
	if err := os.Remove(filepath.Join(dir, strconv.Itoa(uid))); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
