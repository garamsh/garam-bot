package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"strings"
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
	if err := filter(guardTable, args); err != nil {
		return err
	}
	<-ctx.Done()

	return nil
}

// block filters the network namespace and ends. The container provider runs it after its holder has
// started, to wait for the namespace to be filtered before a workspace joins it.
func block(args []string) error {
	return filter(blockTable, args)
}

// filter installs the policy args name into the network namespace, under the table's name.
func filter(table string, args []string) error {
	if len(args) == 0 {
		return errors.New("no policy: refuse <prefix> or permit <resolvers> <prefix>")
	}
	switch args[0] {
	case "refuse":
		refused, err := ipv4Prefixes(args[1:])
		if err != nil {
			return err
		}

		return installFilter(table, refused)
	case "permit":
		resolvers, permitted, err := permit(args[1:])
		if err != nil {
			return err
		}

		return installAllowFilter(table, permitted, resolvers)
	}

	return fmt.Errorf("%q is not a policy: refuse or permit", args[0])
}

// permit is a permit policy's arguments: the resolvers a workspace may reach on port 53, then the
// prefixes it may reach on every port.
func permit(args []string) ([]netip.Addr, []netip.Prefix, error) {
	if len(args) < 2 {
		return nil, nil, errors.New("permit takes a resolver list and a prefix")
	}
	resolvers, err := resolverList(args[0])
	if err != nil {
		return nil, nil, err
	}
	permitted, err := ipv4Prefixes(args[1:])
	if err != nil {
		return nil, nil, err
	}

	return resolvers, permitted, nil
}

// resolverList parses a comma-separated list of IPv4 resolver addresses, empty for none.
func resolverList(list string) ([]netip.Addr, error) {
	if list == "" {
		return nil, nil
	}
	addresses := make([]netip.Addr, 0, strings.Count(list, ",")+1)
	for _, part := range strings.Split(list, ",") {
		address, err := netip.ParseAddr(part)
		if err != nil || !address.Is4() {
			return nil, fmt.Errorf("%q is not an IPv4 address", part)
		}
		addresses = append(addresses, address)
	}

	return addresses, nil
}

func ipv4Prefixes(args []string) ([]netip.Prefix, error) {
	if len(args) == 0 {
		return nil, errors.New("no prefix")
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
