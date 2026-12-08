package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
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
		resolvers, rules, err := permit(args[1:])
		if err != nil {
			return err
		}

		return installAllowFilter(table, rules, resolvers)
	}

	return fmt.Errorf("%q is not a policy: refuse or permit", args[0])
}

// permit is a permit policy's arguments: the resolvers a workspace may reach on port 53, then the
// rules it may reach: <prefix>/<protocol>[/<ports>], each over IPv4, tcp or udp, on ports (every
// port where they are not named). A rule is the workspace's own (interface 3's NET-1): the filter
// matches its prefix, its protocol and its ports.
func permit(args []string) ([]netip.Addr, []permitRule, error) {
	if len(args) < 2 {
		return nil, nil, errors.New("permit takes a resolver list and a rule")
	}
	resolvers, err := resolverList(args[0])
	if err != nil {
		return nil, nil, err
	}
	rules, err := permitRules(args[1:])
	if err != nil {
		return nil, nil, err
	}

	return resolvers, rules, nil
}

// permitRule is one destination a workspace may reach: prefix over proto, on ports, every port where
// ports is empty.
type permitRule struct {
	prefix netip.Prefix
	proto  string
	ports  []portRange
}

// portRange is one inclusive port range.
type portRange struct{ first, last uint16 }

// permitRules parses each argument as <prefix>/<protocol>[/<ports>].
func permitRules(args []string) ([]permitRule, error) {
	rules := make([]permitRule, 0, len(args))
	for _, arg := range args {
		parts := strings.Split(arg, "/")
		if len(parts) != 3 && len(parts) != 4 {
			return nil, fmt.Errorf("%q is not <prefix>/<protocol>[/<ports>]", arg)
		}
		prefix, err := netip.ParsePrefix(parts[0] + "/" + parts[1])
		if err != nil || !prefix.Addr().Is4() || prefix != prefix.Masked() {
			return nil, fmt.Errorf("%q names no canonical IPv4 prefix", arg)
		}
		if parts[2] != "tcp" && parts[2] != "udp" {
			return nil, fmt.Errorf("%q names no protocol of tcp or udp", arg)
		}
		rule := permitRule{prefix: prefix, proto: parts[2]}
		if len(parts) == 4 {
			ports, err := portRanges(parts[3])
			if err != nil {
				return nil, fmt.Errorf("%q: %w", arg, err)
			}
			rule.ports = ports
		}
		rules = append(rules, rule)
	}

	return rules, nil
}

// portRanges parses a comma-separated list of ports or first-last ranges.
func portRanges(list string) ([]portRange, error) {
	var ranges []portRange
	for _, part := range strings.Split(list, ",") {
		first, last, ranged := strings.Cut(part, "-")
		from, errFirst := strconv.ParseUint(first, 10, 16)
		to, errLast := uint64(from), errFirst
		if ranged {
			to, errLast = strconv.ParseUint(last, 10, 16)
		}
		if errFirst != nil || errLast != nil || from == 0 || to < from {
			return nil, fmt.Errorf("%q is not a port or port range", part)
		}
		ranges = append(ranges, portRange{first: uint16(from), last: uint16(to)})
	}

	return ranges, nil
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
