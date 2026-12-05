# ADR 0055: A PC workspace's network is the place's opt-in: the public IPv4 internet, filtered in the workspace's own network namespace

> Status: accepted
> Date: 2026-12-05

## Context

A harness that signs in with the user's own login has to reach its model, and the daemon serves no model gateway, so a workspace with no network reaches none (garam-bot#1437). sauce decided that a PC workspace's network is opt-in, reaching the internet and, by default, no private, link-local or host address (garam#2207). The engine enforces no destination rule of its own. The daemon changes no host firewall: it holds no right to, and under rootless Podman nobody could on its behalf.

## Decision

`--workspace-network` gives each workspace made while it is set the network namespace of a **holder**: one container per workspace, of the file helper's image, on a bridge network the provider creates and labels for its place. The holder alone has `CAP_NET_ADMIN`; it installs an nftables filter in that namespace, and the workspace joins the namespace with no capability.

- **Out** go loopback and any IPv4 destination outside `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.168.0.0/16`, `198.18.0.0/15`, `224.0.0.0/4`, `240.0.0.0/4` and the host's own addresses. A refused destination is answered at once as prohibited.
- **No IPv6** goes out, so `fc00::/7` and `fe80::/10` are refused with the rest, and the network is made without IPv6.
- **In** come loopback and the replies to what went out. The provider's `Dial` goes through exec, as before.
- **DNS** is `1.1.1.1` and `8.8.8.8`. The host's resolver is often a router at a private address, which the filter refuses.
- **The workspace starts after the filter.** The provider starts the holder, runs the helper's `block` in it to its end, with the addresses the host has then, and only then starts the workspace. The holder has no restart policy, so after the host restarts no workspace joins it before the provider's `Start` has filtered it again.
- **Off** is the default and is `NetworkMode none`. A networked workspace met while the setting is off has its holder stopped and is refused with `ErrConflict`, because an engine moves no container to another namespace. A daemon that starts with the setting off stops the place's running holders, so a running workspace loses its network then and not at its next Start.

In interface 3 this is `Capabilities.PublicNetwork` and the NET-1 of release 0.7.0. It is a release and not a new version because a caller meets the change only where the place's operator turned the network on, the default still sends nothing out, and the capability that reports it is an addition. The container provider reports the field once the root module requires an `api/` tag that holds it (garam-bot#1441).

Rejected:

- **Routing rules (`ip rule ... prohibit`) in the namespace.** Where no route admits a packet of an IPv4 socket bound to an interface, Linux sends it as to a neighbor, and a process needs no capability to bind its socket. A neighbor on the bridge answers for every address of the host.
- **Rules in the host's `iptables` or `nftables`,** such as Docker's `DOCKER-USER` chain. They need root on the host, differ by engine and firewall backend, and do not exist for rootless Podman.
- **An egress proxy in a helper container.** A harness and its tools would each have to use it, and what ignores proxy settings would reach nothing.

## Consequences

- A networked workspace is two containers. The holder is created, stopped and removed with it. The place's network stays when its last workspace is deleted.
- The helper image is trusted with `CAP_NET_ADMIN` inside the namespaces it holds, and carries an nftables client.
- A name that resolves only on the user's own network is not found, and a service there is not reached. An allowlist of private ranges is not built.
- The host's addresses are read where the daemon runs, so the daemon and its engine are on one host. They are read again at each `Start`; an address the host gains meanwhile is refused only if it is in a refused range.
- A public address that reaches the host or its network from outside, such as a router's, is not one of the host's addresses and is not refused.
- The filter needs the host kernel's `nf_tables`, `nft_reject_inet` and connection tracking in the container's namespace. Without them every networked Create fails at installing the filter.
- It has run against rootful Docker on Linux. Rootless Podman has not been tried.

## Signs the decision was wrong

- A harness cannot reach its model because its login or its API needs IPv6, a private address or the user's own resolver.
- Rootless Podman cannot install the filter, or joins the namespace without it.
- Users ask for services of their own network often enough that the allowlist is the normal case.
