# ADR 0039: `garam-bot daemon` is the connector of a PC and of a naru host, running several bots, and the PC app shows it

> Status: accepted
> Date: 2026-11-24

## Context

- **sauce's direction:**
  - a PC runs one daemon that runs several bots (`garamsh/discussions` discussion 6, comment 19856107);
  - the PC daemon and the PC app that shows it are designed in goal ④ and built in goal ⑤ (comment 19857097);
  - garam-bot holds the runtime, the cluster connector and the PC daemon, and is not merged into garam (comment 19857166);
  - the PC app, a desktop app, lives in the garam repository, and is both the PC's own place and a client of the whole garam account (comments 19996087 and 19996127, which change comment 19857166's `app/` in garam-bot);
  - the PC daemon and the PC app are built for Linux only now, and macOS later (comment 19877383, garam-bot#1263).
- **A naru host is an execution place too** (comment 19856107). Its workspaces are naru Machines, and the Machine API's caller is garam-bot's provider at the place, registered once (naru#409). naru ADR 0108's decision "Three layers, each calling only the one below" places a use above naru, calling the Machine API alone, and a naru host drops every connection from a Machine to the host's own addresses.
- **Goal ④ builds no daemon core** (comment 19857097, as the PM read it on garam-bot#1208's review). In its first version the naru Machine provider runs inside the cluster connector on aurora.
- **One pod is one PC** (ADR 0031): one organization's bots, a process per bot. `garam-bot run` runs one Bot from a file (ADR 0033).
- **The workspace providers** are a Go driver interface that a place links (ADR 0034): container and mvmd on Linux, container on a Mac once a Mac is a place, a naru Machine at a naru-host place.

## Decision

1. **`garam-bot daemon` is one long-running process per place, in the root module's `garam-bot` binary.** It is the engine of a PC and of a naru-host place, and knows no garam (ADR 0051). It:
   - takes declarations through its local API and from a directory of files;
   - runs its Bots in one host child `garam-bot run`, serving it interfaces 7 and 9 (ADR 0047 decision 8), and passes each Bot of a controller binding that binding's interface 6 and 11 URLs;
   - makes and reaches each Bot's workspaces through the providers it is configured with;
   - answers each Bot's status and `Available` condition through its local API.

   garam's connector of the place, `connector/cmd/host` in garam's connector module (garam#2134), is a service beside it: it registers the place once (ADR 0036), long-polls its declarations and applies them through the local API, exchanges the token of each Bot garam declared and placed on it (ADR 0037) and serves it as interface 6, and reports to garam. A Bot declared in a file runs with no controller token.
2. **The providers by place:**
   - a Linux PC: container (Docker or Podman), and mvmd where the PC has KVM;
   - a Mac, later (garam-bot#1263): container;
   - a naru-host place: the naru Machine provider. The daemon runs on a machine beside the fleet, as a use of naru, and not as a service of a naru host.
3. **Registration on a PC goes through the PC app.**
   1. A person signs in with the device grant (RFC 8628).
   2. The app asks garam for the place's one-time token and hands it to garam's connector of the place.
   3. The connector makes its key, which never leaves the PC: the operating system's key store where it has one, a file only the connector's user reads otherwise.

   At a naru-host place, the token is given at install.
4. **The PC app is a desktop app in the garam repository, and attaches only through public interfaces** (garam#2128), and installs garam's connector of the place beside the daemon. It has two paths, kept apart:
   - **the PC's own place:** the daemon's versioned local API, which garam-bot publishes under `api/` and the daemon serves over a local socket only the PC's user reaches. Through it the app shows the place, its bots, their workspaces and their state, and a person registers a controller binding and starts and stops bots;
   - **the whole garam account:** garam's versioned public API, with the person's device-grant session. Through it the app shows every place and bot of the account.

   It holds no bot's token. Someone without garam drives the daemon by the CLI or by their own client of the same local API.
5. **The daemon runs as a system service:** systemd on Linux, and launchd on a Mac once macOS is built (garam-bot#1263). It opens no inbound port. On Linux it runs as its own system account, `garam-bot`, in the `docker` group, which can act as root on the machine; a person reaches its socket as a member of `garam-bot-users`, whose members the unit admits by uid when it starts.

## Consequences

- The naru-host connector and the PC daemon are one program with different providers, both built in goal ⑤.
- naru's documents name garam as the Machine API's caller until naru#409 lands, and change nothing for a naru-host place: it is a caller like any other.
- A PC's bots stop when the PC sleeps, and a bot that must stay up is placed on a cluster or a naru-host place.
- The PC app's desktop toolkit and its packaging are garam's decision (garam#2128). garam-bot owes it the daemon's local API as a versioned interface with a conformance suite, so the app is one client among others and no garam code shapes the daemon.
- The daemon's local API is a boundary between separately built components, and is held to the interface rules every other garam-bot interface is.

## Signs the decision was wrong

- A PC's daemon and a naru-host place's diverge until one binary carries two programs.
- People want the PC app to run bots without the daemon, which would show the service is in the way.
- The app needs a daemon call the local API does not carry, and garam-bot adds it for the app alone, which would show the screens and the engine change together and belong in one repository.
- The operating system key stores cannot hold an RSA key the connector signs with, so the file fallback becomes the rule.
