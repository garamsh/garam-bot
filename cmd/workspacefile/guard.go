package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
)

// The tables of a network namespace's two installs. They are apart, so neither replaces the other's
// rules, and a refusal in either one stands.
const (
	guardTable = "workspace-guard"
	blockTable = "workspace-block"
)

// guard filters the network namespace and then holds it open until the process is told to end: the
// container provider's networked workspace joins the namespace of the container that runs this.
func guard(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := block(guardTable, args); err != nil {
		return err
	}
	<-ctx.Done()

	return nil
}

// block refuses the IPv4 prefixes args name to the network namespace, under the table's name.
func block(table string, args []string) error {
	refused, err := ipv4Prefixes(args)
	if err != nil {
		return err
	}

	return installFilter(table, refused)
}

func ipv4Prefixes(args []string) ([]netip.Prefix, error) {
	if len(args) == 0 {
		return nil, errors.New("no prefix to refuse")
	}
	prefixes := make([]netip.Prefix, 0, len(args))
	for _, arg := range args {
		prefix, err := netip.ParsePrefix(arg)
		if err != nil || !prefix.Addr().Is4() {
			return nil, fmt.Errorf("%q is not an IPv4 prefix", arg)
		}
		prefixes = append(prefixes, prefix)
	}

	return prefixes, nil
}
