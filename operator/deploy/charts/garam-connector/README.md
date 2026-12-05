# garam-connector

How to install the chart that connects a cluster to garam and runs garam-bot's bots in it. What it renders, the rights each program holds and the limits of its one-release-per-namespace refusal are `operator/docs/architecture/connector.md`.

## Installing

Each watched namespace must exist first. Create the registration token's Secret and the ConfigMap holding garam's root certificate in the release namespace, then install:

```sh
kubectl -n garam-system create secret generic garam-connector-registration --from-file=token=<token-file>
kubectl -n garam-system create configmap garam-root --from-file=ca.crt=<garam-root.pem>
helm install garam operator/deploy/charts/garam-connector --namespace garam-system \
  --set-json 'watchNamespaces=["game-team"]' \
  --set images.manager=<repository>:<tag>@sha256:<digest> \
  --set images.connector=<repository>:<tag>@sha256:<digest> \
  --set images.runtime=<repository>:<tag>@sha256:<digest> \
  --set apiServer.cidr=<the Kubernetes API's address range> \
  --set connector.garamURL=<garam's base URL> \
  --set connector.garamRoot.configMap=garam-root
```

`values.yaml` describes every value. The chart refuses an image not given as `<repository>:<tag>@sha256:<digest>`.

- **`--skip-crds`** installs without interface 1's CRDs, for a cluster whose CRDs another owner applies.
- **Garam off**: leave `connector.garamURL` and `connector.garamRoot.configMap` unset, and skip the registration token's Secret and garam's root. The connector registers nothing and serves the bots' workspaces alone, so this is the cluster mode that needs no garam. The chart refuses one of the two values without the other, and `proxy.url` with garam off.
- **`connector.garamMachine.url` and `.origin`** give each garam-owned Bot garam's mailbox, which its process long-polls for its tasks, trusting `connector.garamRoot`. Where `proxy.url` is set, the Bot's Pod reaches garam through it too. The chart refuses one value without the other, either with garam or the connector off, an origin other than `https://<lowercase host>[:<port>]`, and a `proxy.url` carrying a credential. Unset, a garam-owned Bot is given no task.
- **`connector.enabled=false`** installs the manager alone. Its Bots get no workspace.
- **`connector.reportOnly=true`** applies and deletes nothing garam sends, and still reports.
- **`connector.naru.enabled=true`** runs the naru Machine provider in the connector, as a naru fleet's Machine API caller. Create its registration token's Secret (`connector.naru.registrationToken`) and the ConfigMap holding orch's root first, and set `connector.naru.url`, `root.configMap`, `proxyAddress`, `rootDiskBytes` and `egress`. The chart refuses a render without them.
- **`workspaces.namespace=<name>`** serves the bots' workspaces from the connector (ADR 0099). The chart renders that namespace, labelled for this release and enforcing PodSecurity `restricted`, and gives the connector the Pod provider's rights there alone. It refuses the release namespace or a watched one, and Helm refuses a second release naming the same one. Set `images.workspaceHelper`, one `images.agents.<harness>` per harness, `workspaces.pod.modelGatewayURL`, `toolProxyURL` and `egress`, the last with a rule to port 53; where `connector.naru` is on, the same three under `workspaces.naru`. The chart refuses a render without them.
  - **The Pod provider needs a network plugin that enforces NetworkPolicy egress.** Where yours does not, set `workspaces.pod.enforcesNetworkPolicy=false`, and every Pod workspace is refused.
  - **`helm uninstall` deletes the workspace namespace**, and every workspace in it.
- **`modelGateway.enabled=true`** runs interface 5's model gateway for the Pod workspaces (operator ADR 0100), so their model calls go out with your organization's own provider key, which no workspace holds. Set `modelGateway.namespace`, the gateway's own, and `images.modelGateway`, with the bots' workspaces on, and create the provider key's Secret (`modelGateway.providerKey`) in that namespace. Leave `workspaces.pod.modelGatewayURL` unset: the chart gives the Pod workspaces this gateway. The chart refuses a render otherwise.
  - **Its namespace is its own.** The chart renders it, PodSecurity `restricted`, and refuses the release namespace, a watched one or the workspace namespace. It also refuses the gateway where `watchNamespaces` is empty or names the release namespace, and where `workspaces.pod.enforcesNetworkPolicy` is false: either would let another program reach the gateway's keys, its roots or the connector's credential.
  - **Its provider egress** defaults to any address on 443 (`modelGateway.upstream.egress`). Where your network plugin applies `ipBlock` to Pod addresses, that reaches the cluster's own endpoints too: name the provider's published ranges instead.
  - **A naru Machine cannot reach it.** `workspaces.naru.modelGatewayURL` still names a gateway of yours outside the cluster, but the connector obtains no model token for a naru Machine yet, so its Bots wait for one.
  - **`helm uninstall` keeps the gateway's namespace, signing key, serving certificate and roots** (`garam-model-gateway-signing-key`, `garam-model-gateway-serving`, `garam-model-gateway-trust`). A reinstall reuses them; delete the namespace by hand to start clean.
  - **Each replica holds its own limits**, so the gateway admits each limit once per replica.
- **`toolProxy.enabled=true`** runs interface 8's tool proxy for the Pod workspaces (operator ADR 0101), and the connector obtains each Bot's tool tokens from it (operator ADR 0103), so their tool calls reach each tool's MCP server with the tool's own credential, which no workspace holds. Set `toolProxy.namespace`, the proxy's own, `toolProxy.credentialsNamespace`, the tool Secrets' own, `images.toolProxy` and `toolProxy.ownRanges`, your cluster's Service and Pod CIDRs, with the bots' workspaces on. Leave `workspaces.pod.toolProxyURL` unset: the chart gives the Pod workspaces this proxy. The chart refuses a render otherwise.
  - **Its namespace is its own.** The chart renders it, PodSecurity `restricted`, and refuses the release namespace, a watched one, the workspace namespace or the model gateway's. It also refuses the proxy where `watchNamespaces` is empty or names the release namespace, and where `workspaces.pod.enforcesNetworkPolicy` is false.
  - **Each Bot's tools reach it in one Secret per Bot** in `toolProxy.credentialsNamespace`, which the manager writes, beside a catalog ConfigMap that names the Bot's available tools and holds no value, which the connector reads. The chart renders that namespace and refuses one the proxy's namespace is, or one the proxy's own is refused as. The manager writes both each time it reconciles a Bot, at least once a minute, and deletes a removed Bot's 10 minutes after it is gone (operator ADR 0105). Until it writes a Bot's catalog, the connector's workspace and session tokens calls wait, 503 `waiting_for_gateway`.
  - **The manager gains rights with it:** `get` on Secrets in each watched namespace, for a `secretRef` tool's Secret, and in `toolProxy.credentialsNamespace` the writes and deletes of the tool Secrets and catalogs. It copies a `secretRef` tool's credential only where the Bot lists the reference in `permissions.secrets` and the Secret carries both `bot.garam.sh/tool-server`, the tool's server, and `bot.garam.sh/tool-bots`, naming the Bot.
  - **A federated tool of an audience your cluster's own services accept is held unavailable,** so no Bot has its own token for one sent to a tool's issuer. The connector reads the API server's ServiceAccount issuer, as its discovery answers it, itself. List in `toolProxy.apiAudiences` every other audience your API server accepts: each other `--api-audiences`, and each extra `--service-account-issuer`, as during an issuer's rotation. The manager reads the same list, and gives no Bot's Pod its own token for any of them; it gives a Bot's Pod one for each other federated tool, as the tool's subject.
  - **Its egress** to the tools' servers and issuers defaults to any IPv4 or IPv6 address on 443 (`toolProxy.egress`). The proxy itself connects to no address of `toolProxy.ownRanges`, nor of the ranges interface 8 refuses, unless `toolProxy.allowedRanges` names it.
  - **What a tool's server must be for the proxy to reach it** (`api/tool-proxy/v1alpha1`, DECL-2 and SEC-4; file and line are this repository's):
    - Its URL is `https` and names its host by DNS name, not an IP address, and not `localhost`, `*.svc`, `*.cluster.local` or `*.internal` (`api/declaration/v1alpha1/bot.go:192-193`, `api/tool-proxy/v1alpha1/proxy.go:159`).
    - Its certificate chains to a public CA. The proxy verifies it against the system roots of its image, and the chart has no value that adds a root (`pkg/toolproxy/proxy.go:52-53,124`, `operator/cmd/tool-proxy/main.go:213-219`).
    - The name resolves to a public unicast address outside `toolProxy.ownRanges`. A private, shared (`100.64.0.0/10`) or `ownRanges` address is refused unless `toolProxy.allowedRanges` holds it (`api/tool-proxy/v1alpha1/proxy.go:217-229`). So a server inside the cluster is reached only with its range there, and still needs the name and certificate above.
    - `toolProxy.egress` admits the address and port. The default admits 443 alone (`values.yaml:228-232`).
    - The proxy connects directly, never through `proxy.url` (`pkg/toolproxy/proxy.go:121`).
    - `mcp-reference` (the `garam-bot/mcp-reference` image) is such a server to try the proxy against: `--tls-cert-file`, `--tls-key-file` and `--token-file`, `--listen-address` (`:8443`) and `--path` (`/mcp`). It answers the tool `echo` to the token and `401` to anything else. Generate the token in place, mount it as the file, and give the Bot the same value by `secretRef`. It reads the certificate and key at start, so a renewed certificate needs a restart. Behind something that ends TLS, such as a gateway, run it with `--plain-http` and neither certificate flag. The rules above then apply to that front's name, certificate and address, and the token crosses the hop from the front to the server unencrypted.
  - **A naru Machine cannot reach it.** `workspaces.naru.toolProxyURL` still names a proxy of yours outside the cluster.
  - **`helm uninstall` keeps the proxy's namespace, signing key, serving certificate and roots** (`garam-tool-proxy-signing-key`, `garam-tool-proxy-serving`, `garam-tool-proxy-trust`), **and the tool Secrets' namespace with the Secrets in it.** Delete both namespaces by hand to start clean.
  - **Each replica holds its own limits**, as the gateway's do. A PodDisruptionBudget lets a node's drain take one replica at a time, so a single replica never blocks it.
- **Do not install with `--take-ownership`.** It adopts another release's claim of a watched namespace (`connector.md` §Declarations and ownership).

## Checks

`make chart-check` in `operator/` renders the chart with the pinned helm, checks what it renders, and installs it into an envtest API server (`operator/test/chart`). `make chart-crds` copies the CRDs from the pinned api module into `crds/`, and the check fails where the two differ.
