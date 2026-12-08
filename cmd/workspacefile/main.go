// Command workspacefile is the guest helper of the Pod and container workspace providers:
// "workspacefile read <path>" writes the file to stdout, "workspacefile write <path>" replaces the
// file with stdin, "workspacefile install <dir>" copies the helper into dir, and "workspacefile dial
// <port>" joins stdin and stdout to a TCP port on the workspace's loopback. The provider runs it in
// the workspace through exec, so no image has to carry a shell or cat for the file calls
// (interface 3, FILE-1), and a workspace with no network is still dialled (DIAL-1). "workspacefile
// guard <policy> ..." and "workspacefile block <policy> ..." install a filter in the network
// namespace they run in, which needs CAP_NET_ADMIN there and so is never the workspace itself: guard
// then holds the namespace open, and block ends. A policy is "refuse <prefix>...", which refuses
// those IPv4 prefixes, or "permit <resolvers> <rule>...", which permits each rule's prefix over its
// protocol and ports, and a DNS query to the resolvers on port 53, and refuses everything else
// (interface 3's NET-1). A rule is "<prefix>/<protocol>[/<ports>]".
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// The exit codes a caller reads. Any other failure exits 1.
const (
	exitFailure      = 1
	exitFileNotFound = 3
	exitLink         = 4
	exitUnsupported  = 5
)

// errLink is a write whose path passes through a symbolic link (interface 3, FILE-3).
var errLink = errors.New("the path passes through a symbolic link")

// errUnsupported is a write the system cannot make while following no link.
var errUnsupported = errors.New("unsupported")

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	filters := len(args) > 0 && (args[0] == "guard" || args[0] == "block")
	if len(args) != 2 && !filters {
		fmt.Fprintln(errOut, "usage: workspacefile read <path> | write <path> | install <dir> | dial <port> | guard <policy> ... | block <policy> ...")
		return exitFailure
	}
	var err error
	switch args[0] {
	case "guard":
		err = guard(args[1:])
	case "block":
		err = block(args[1:])
	case "read":
		err = readFile(args[1], out)
	case "write":
		err = writeFile(args[1], in)
	case "install":
		err = install(args[1])
	case "dial":
		err = dial(args[1], in, out)
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if err == nil {
		return 0
	}
	fmt.Fprintln(errOut, err)
	if errors.Is(err, fs.ErrNotExist) && args[0] == "read" {
		return exitFileNotFound
	}
	if errors.Is(err, errLink) {
		return exitLink
	}
	if errors.Is(err, errUnsupported) {
		return exitUnsupported
	}

	return exitFailure
}

func readFile(path string, out io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(out, f)

	return err
}

// install copies this executable into dir under its own name.
func install(dir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(filepath.Join(dir, filepath.Base(self)), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}

	return dst.Close()
}
