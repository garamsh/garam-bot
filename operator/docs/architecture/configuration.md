# Configuration

How this project's binaries are configured, and which repository owns each value.

## Current decisions

- The operator is configured by flags on the manager's command line and by nothing else. `cmd/main.go` parses them; no file, ConfigMap, or environment variable carries a value a deployer chooses. `POD_NAMESPACE` and `POD_NAME` are the only environment variables and are not such values — the downward API supplies the Pod's own namespace, because the kustomize transformer that sets it does not reach into an argument, and its own name, which the image report reads the manager's own image off (ADR 0074).
- Every flag has exactly one owner, and there are two owners: this repository's base under `config/`, and the overlay that deploys that base. A flag neither sets runs at the default `cmd/main.go` declares, and leaving it unset is the base's decision.
- **The base owns a flag whose value is the same wherever this operator runs.** `config/manager/manager.yaml` sets it, and a deployment that wants another replaces the argument.

| Flag | Why the base owns it |
|---|---|
| `--agent-copy-image` | The manager refuses to start without it wherever the `Agent` kind is served. The init containers that write an agent's config file and make its outbox, and a memory move's copy, run it. What it asks of the image is a shell, `install` and `mkdir`, and nothing of the agent, which no environment answers differently. |
| `--garam-private-key-file`, `--garam-client-id-file`, `--garam-token-url-file` | Paths inside the container, under the `mountPath` the same file writes. Each file's base name is the Secret key a person places that part of `garam`'s key issuance under — `private-key.pem`, `client-id` and `token-url` — so the three fix this operator's contract with whoever places the Secret. What differs between deployments is the key, not where this operator reads one (ADR 0072). |
| `--garam-trust-file` | The same, and it names the role rather than the certificate: what `garam`'s listener is verified against has already moved once, and only the file's contents moved with it. |

- **The deploying overlay owns a flag that names something one cluster holds.** The base sets none of these, and a base that set one would ship one environment's values to every other.

| Flag | Why the overlay owns it |
|---|---|
| `--garam-address` | Names a service in one cluster: where agents' tokens are minted, and what their adapters reach. Required where `--control-address` is set, and read nowhere without it ([ADR 0077](adr/0077-build-agents-only-from-the-control-services-feed-and-remove-the-legacy-path-and-the-cut-over.md)). |
| `--agent-image` | Names a registry, a repository and a build. The in-house agent publishes that image and owns its repository and tag scheme (`garam-bot@b61451e:docs/architecture/adr/0020-immutable-image-repositories.md`), and which build a cluster runs is that cluster's, so the base cannot name one any more than `spec.image` can. |
| `--agent-workspace-image` | Names a registry, a repository and a build, as `--agent-image` does. Which build of the process serving an agent's files and commands a cluster runs is that cluster's. Unset is a Pod with no workspace, which is the correct state for a base with no environment behind it. |
| `--garam-issuer` | Names one deployment's garam, by the `machine.issuer` its chart is given, which is the `iss` its adapter signs messages with. It is also the switch: unset renders no `issuers` entry, which is the correct state for a base with no environment behind it, and for a cluster whose agents run an in-house agent that refuses `keys-ca-file` (ADR 0071). |
| `--control-address` | Names the control service's API listener as one cluster reaches it, as `--garam-address` names garam's. It is also the switch: unset leaves this operator building no agents and making no outbound call, which is the correct state for a base with no environment behind it (ADR 0077). |
| `--control-trust-file` | A path inside the container to the root the control service's serving certificate chains to. No mount in the base carries that root yet, so the overlay that mounts one names the file. |
| `--control-grn` | Names the control service's operator, which `garam` registered in one organization, as the audience of the token this operator presents to it (ADR 0072). Required where `--control-address` is set. |
| `--trust-configmap`, `--bot-token-audience` | The connector's names for its trust bundle and its credential's audience, `garam-connector-trust` and `garam-connector` by default, the same as the connector's own flags of those names (ADR 0097). A chart that renames one renames both. |
| `--agent-adapter-image` | Names a registry, a repository and a build of `garam`'s image, as `--agent-image` does of the in-house agent's. Which build of the adapter a cluster runs is that cluster's, and it has to match the `garam` that cluster talks to. Unset is a Pod with no adapter, which is the correct state for a base with no environment behind it. |

- **The connector chart, `deploy/charts/garam-connector/`, owns the Bot reconciler's flags that name its release** (ADR 0098), and sets them from its release and values; its `values.yaml` describes each value. The manager refuses to start a Bot reconciler without the first four.

| Flag | What it names |
|---|---|
| `--bot-image` | The garam-bot runtime image every Bot's Pod runs, by digest. |
| `--release-namespace`, `--release-name` | The chart's release. A Bot is built only in a namespace whose claim names `<release-namespace>/<release-name>`, and the connector publishes its trust bundle in the release namespace. |
| `--connector-url` | The connector's bot token server as a Bot's runtime reaches it, the Service in the release namespace. |
| `--watch-namespaces` | The namespaces the manager caches and acts in. In the release namespace, unless it is one of them, it caches the trust ConfigMap alone, so the chart's Roles name all it reads. Unset caches every namespace, as the manager does in our own system. Among Leases it caches the claim alone either way. |

- **The overlay for a cluster belongs in the repository that reconciles that cluster; where nothing reconciles it, the overlay lives here under `config/overlays/<environment>/`, and it is removed when something takes it.** A repository that reconciles a cluster does not thereby reconcile this operator in it, and `garamsh/gitops` did not until `garamsh/gitops#239` landed. It does now, so `admin@garam-dev`'s values are that repository's and this repository holds no overlay. Read on `admin@garam-dev` on 2026-09-05: an Argo CD `Application` named `gagent-operator` tracks this repository's `config/default` by path and revision, reports `Synced` and `Healthy`, and holds the manager's Deployment in its resource tree, where `argocd.argoproj.io/tracking-id` names that `Application`. On 2026-09-28 the `Application` tracking it is named `garam-agent-operator`. The annotation is what tells an owner from an applier; `app.kubernetes.io/managed-by: kustomize` is not, because Argo CD renders the same `config/` with the same kustomize and the label is present under either.
- **An image this project does not build is referenced the same way as one it does — `<repository>:<tag>@sha256:<digest>` — and where the registry holds no index, the platform manifest's digest is taken and the architecture it pins is recorded rather than left implicit.** That binds whoever sets `--agent-image`, `--agent-workspace-image` or `--agent-adapter-image`, in whichever repository holds the overlay: a reference with no index above it pins one architecture, so the overlay records which, and a node of another fails to pull rather than mismatching silently. `--agent-copy-image` is the base's and does have an index, so it carries the index digest instead.
- **What `config/` exposes so such an overlay can set those without restating the rest**, and what a change here may therefore not break:
  - `config/default` builds standalone, so a remote overlay or an Argo `Application` can reference it by path and revision.
  - The manager's Deployment carries one container, at index 0 of the Pod spec. `config/default/manager_metrics_patch.yaml` already addresses it that way.
  - The base sets none of them, so an appended argument is the only occurrence of a flag and no ordering decides which wins.
  - The manager's image is `controller:latest`, a name a consumer replaces rather than a registry this project claims. `make deploy` replaces it the same way, through a generated overlay under `dist/`.
- **No secret value is configured anywhere.** The three key flags and `--garam-trust-file` name paths the kubelet writes into from the `garam-credential` Secret the base mounts, and what those files hold is placed by a person from `garam`'s key issuance and reaches the process as files. This operator writes none of them and holds no RBAC on that Secret. Nothing an overlay sets carries either, and an overlay is not where one would be put.

### The connector

- **The connector is configured by flags, and by nothing else.** `cmd/connector/main.go` declares every flag and its default. The connector chart sets them from its release and values (#1253).
- **No secret value is a flag.** The registration token is read from the file `--registration-token-file` names, and only while the cluster is not registered. The key is generated in the connector and kept in the Secret `--identity-secret` names, and never in a file (ADR 0093). The serving key of the bot token server exists in the connector's process alone (ADR 0097).

| Flag | What it names | Default |
|---|---|---|
| `--garam-url` | The cluster-connection base URL garam serves | none |
| `--garam-root-file` | The PEM file holding the root garam's certificate chains to (T-2) | none |
| `--registration-token-file` | The file holding the registration token given once at install | none |
| `--release-namespace` | The namespace the release is installed in, where the identity Secret is | none |
| `--release-name` | The release's name. A watched namespace is acted in only while its claim names `<release-namespace>/<release-name>` (CLAIM-2) | none |
| `--watch-namespaces` | The namespaces the connector watches, comma-separated. It caches, reads and writes them alone | none |
| `--report-only` | Apply and delete nothing, and still report (DECL-15) | `false` |
| `--identity-secret` | The Secret in the release namespace holding the cluster's key and record. It must exist: the chart creates it empty, and the connector never creates it | `garam-connector-identity` |
| `--rotation-period` | How long the cluster's key signs before the connector rotates it. 0 or less is refused at start (ADR 0094) | `720h` |
| `--bot-token-address` | The address the bot token server listens on, for the bots' processes of the watched namespaces (ADR 0097) | `:8443` |
| `--bot-token-service` | The Service in the release namespace the bots' processes reach that server by. The serving certificate names `<service>.<release-namespace>.svc` and `<service>.<release-namespace>.svc.cluster.local` | `garam-connector` |
| `--bot-token-audience` | The audience a Bot's projected ServiceAccount token names for that server | `garam-connector` |
| `--trust-configmap` | The ConfigMap in the release namespace the serving certificates are published to, under `ca.crt`. It must exist: the chart creates it empty, and the connector never creates it | `garam-connector-trust` |

### The model gateway

- **The model gateway is configured by flags, and by nothing else.** `cmd/model-gateway/main.go` declares every flag and its default. The connector chart sets them from its release and `modelGateway` values (ADR 0100).
- **No secret value is a flag.** The provider key is read from the file `--provider-key-file` names, which the chart mounts from the installer's Secret, and is never logged. The signing key is generated by the gateway and kept in the Secret `--signing-key-secret` names.

| Flag | What it names | Default |
|---|---|---|
| `--listen-address` | The address of the model surface, and of the issue surface too where `--issue-address` is empty | `:8443` |
| `--issue-address` | The address of the issue surface, apart from the model surface (T-2) | none |
| `--namespace` | The gateway's namespace, which holds its signing key's and serving Secrets and its trust ConfigMap | none |
| `--service` | The Service in `--namespace` the workspaces reach the gateway by, which the serving certificate names | `garam-model-gateway` |
| `--serving-secret` | The Secret every replica's serving certificate and key are shared in | `garam-model-gateway-serving` |
| `--trust-configmap` | The ConfigMap the serving certificates are published to | `garam-model-gateway-trust` |
| `--signing-key-secret` | The Secret the gateway writes its signing key to once | `garam-model-gateway-signing-key` |
| `--base-path` | The path of the gateway's base URL, below which both surfaces are | none, the root |
| `--upstream-url` | The provider's API the model surface forwards to | `https://api.anthropic.com` |
| `--provider-key-file` | The file holding the organization's own provider key | none |
| `--issuer` | The one ServiceAccount, `<namespace>/<name>`, whose projected token obtains model tokens: the connector's | none |
| `--bot-burst`, `--bot-every` | Each bot's limit on the model surface | `60`, `1s` |
| `--issuer-burst`, `--issuer-every` | The issuer's limit on the issue surface | `60`, `1s` |
| `--bot-calls`, `--calls` | The model calls one bot, and the gateway in all, hold at once | `8`, `32` |
| `--metrics-address` | The address of the plain HTTP metrics, apart from the TLS surfaces | `:9090` |

### The tool proxy

- **The tool proxy is configured by flags, and by nothing else.** `cmd/tool-proxy/main.go` declares every flag and its default. The connector chart sets them from its release and `toolProxy` values ([ADR 0101](adr/0101-run-the-tool-proxy-in-the-chart-for-the-pod-workspaces-and-give-it-each-bots-tools-in-one-secret-the-manager-writes.md)).
- **No secret value is a flag.** Each tool's credential is read from its Bot's tool Secret in `--credentials-namespace` for each call, and the signing key is generated by the proxy and kept in the Secret `--signing-key-secret` names.

| Flag | What it names | Default |
|---|---|---|
| `--listen-address` | The address of the tool surface | `:8443` |
| `--issue-address` | The address of the issue surface, which must differ from `--listen-address` (T-2) | `:8444` |
| `--namespace` | The proxy's namespace, which holds its signing key's and serving Secrets and its trust ConfigMap | none |
| `--credentials-namespace` | The namespace of the Bots' tool Secrets, apart from `--namespace` | none |
| `--service` | The Service in `--namespace` the workspaces and the connector reach the proxy by, which the serving certificate names | `garam-tool-proxy` |
| `--serving-secret` | The Secret every replica's serving certificate and key are shared in | `garam-tool-proxy-serving` |
| `--trust-configmap` | The ConfigMap the serving certificates are published to | `garam-tool-proxy-trust` |
| `--signing-key-secret` | The Secret the proxy writes its signing key to once | `garam-tool-proxy-signing-key` |
| `--issuer` | The one ServiceAccount, `<namespace>/<name>`, whose projected token obtains tool tokens: the connector's | none |
| `--own-ranges` | The cluster's Service and Pod CIDRs, comma-separated, which the proxy connects to no address of (SEC-4) | none |
| `--allowed-ranges` | CIDRs, comma-separated, the proxy connects to despite SEC-4 | none |
| `--bot-burst`, `--bot-every` | Each bot's limit on the tool surface | `120`, `500ms` |
| `--issuer-burst`, `--issuer-every` | The issuer's limit on the issue surface | `600`, `100ms` |
| `--kube-qps`, `--kube-burst` | The proxy's budget of requests to the API server, a second and at once | `50`, `100` |

### The control service

The Kubernetes operator above is the one this project releases. The control service is configured as follows.

- **The control service is configured by flags and one environment variable, and by nothing else.** `cmd/control/main.go` declares every flag and its default. No file, ConfigMap or other environment variable carries a value a deployer chooses. The one environment variable is `CONTROL_DATABASE_URL`, the store's connection URL, which is a variable rather than a flag because it carries a password. The service refuses to start without it, and so does `control publish-profile` (`control.md`).
- **This repository sets none of those values.** No chart or manifest here renders the control service since the gaon chart went ([ADR 0096](adr/0096-remove-the-gaon-operator-its-guest-image-and-its-chart.md)). A flag left unset runs at the default `cmd/control/main.go` declares.

| Flag | What it names | Default |
|---|---|---|
| `--health-probe-bind-address` | The address the health endpoints bind to | `:8081` |
| `--api-bind-address` | The address the console's, the controllers' and the agents' routes bind to, over TLS | `:8080` |
| `--api-certificate-file`, `--api-key-file` | The PEM files the routes are served under: the certificate chain and its private key | none |
| `--garam-machine-url` | The base URL of garam's machine listener | none |
| `--garam-server-root-file` | The PEM file holding the root the machine listener's certificate chains to | none |
| `--operator-private-key-file`, `--operator-client-id-file`, `--operator-token-url-file` | The three files of garam's key issuance for this service's operator, read at every exchange (ADR 0072) | none |
| `--console-origin` | A browser origin the console calls from; repeated for each. None set answers no CORS at all | none |

- **No secret value is a flag.** The database URL is the one value that carries a secret and it is an environment variable. The operator's private key is read from the file the flag names, never from the flag.

## Rationale

Which of the two owners a flag has is [ADR 0013](adr/0013-the-base-carries-what-every-deployment-shares.md)'s test, settled on issue #105 after the deployed configuration was measured against this repository: seven of the operator's eight project flags existed in no repository, and the Deployment's field managers were three imperative `kubectl` verbs on top of one apply.

Where the overlay itself lives is [ADR 0017](adr/0017-an-unreconciled-environments-values-live-in-an-overlay-here.md), which supersedes ADR 0013 and carries that test forward unchanged. ADR 0013 sent an environment's overlay to the repository reconciling that environment and refused one here; issue #119 found that the repository it named does not reconcile this operator, which leaves an environment nothing reconciles with no home for its values at all. ADR 0017 gives that environment one here and takes it away again when a reconciler appears. It also settles the reference form for an image this project does not build, which [ADR 0014](adr/0014-the-image-repository-is-immutable-and-a-deployment-references-a-digest.md) and `delivery.md` decide only for the image it does.

That this operator's identity is a key `garam` issues and a person places — a Secret mounted read-only into the manager's Pod, read as files at every exchange and written by nothing here — is [ADR 0072](adr/0072-authenticate-the-manager-and-the-control-service-to-garam-with-their-own-private-keys.md), which supersedes [ADR 0008](adr/0008-renew-the-operator-credential-into-the-secret-it-is-read-from.md)'s renewal into that Secret and removes the enrollment [ADR 0022](adr/0022-end-the-enrollment-on-a-certificate-that-has-not-expired.md) last decided. These issued keys are the one standing exception to [ADR 0093](adr/0093-connect-every-cluster-aurora-included-by-a-registration-token-and-keys-it-generates-and-renews.md)'s rule that a cluster reaches garam from a registration token, under its decision 5, and moving them is an open question below. It is why four of the five project flags the base sets are the base's: they are the reading end of a mount `config/manager/manager.yaml` already writes. It is also why `--control-grn` is the overlay's: the token this operator presents to the control service is minted for that service's operator, which one organization registered.

That the image comes from the operator's own configuration rather than from a definition is [ADR 0009](adr/0009-construct-a-claimed-agent-from-the-operators-own-configuration.md). It settles that it is configuration at all; this document settles which repository types them. [ADR 0032](adr/0032-own-an-agents-desired-definition-in-this-projects-control-service.md) moves an agent's desired definition from `garam` to this project's control service and keeps the image out of it: the image stays operator configuration and is never a field a member edits. The storage sizes are the profile's, and ADR 0077 removes the flags that sized a constructed agent's claims, `--agent-storage-size` and `--agent-workspace-storage-size`, with the poll and report intervals, `--garam-poll-interval` and `--garam-report-interval`.

That the tool tree is not one of those values is [ADR 0027](adr/0027-an-agents-tools-arrive-in-its-own-image-and-this-operator-mounts-no-tool-tree.md), which supersedes [ADR 0019](adr/0019-mount-an-agents-tool-tree-from-an-image-this-operator-names.md) and removes `--agent-tools-image`. The agent's image carries its tools, so which tools a cluster's agents run is decided by the build `--agent-image` names, and no second flag is needed.

That none of these images is per agent type is [ADR 0029](adr/0029-route-every-agent-specific-name-in-the-pod-through-its-types-descriptor.md). `--agent-copy-image` asks nothing of the agent, so it serves every type. `--agent-image` and `--agent-workspace-image` name the in-house agent's images because the in-house agent is the only type this operator builds. Whether they become per type is decided by the issue that implements a second type.

That the image an agent's workspace runs is a third is [ADR 0023](adr/0023-run-an-agents-workspace-as-a-second-container-this-operator-names.md), on the same test and with one difference worth reading: the image it names exists. Read from ECR on 2026-09-06, `garam/gagent-workspace:0.1.0` resolves to `sha256:ce3256dcd5ac46ceaa9d5e445da69998728b123f86bca92b4001185cfa0e6a7e`, which is an OCI image manifest and not an index — so the rule above applies in its second form, and the architecture an overlay setting it pins is `linux/amd64`.

That the gaon operator, its guest image and the gaon chart are gone is [ADR 0096](adr/0096-remove-the-gaon-operator-its-guest-image-and-its-chart.md), which supersedes [ADR 0085](adr/0085-ship-a-helm-chart-of-gaon-kinds-for-the-control-service-and-the-gaon-operator.md) and settles what [ADR 0086](adr/0086-restore-the-kubernetes-operator-and-keep-the-gaon-operator-unreleased.md) left open.

## Open questions

- **How the manager and the control service reach garam without an issued key.** aurora places their keys by hand today, under ADR 0072 decision 1. ADR 0093 decision 5 keeps those keys in place until an ADR moves both processes onto the registration path.
- **What names the operator image is outside this repository, and nothing here keeps it current.** The base leaves `controller:latest` for a consumer to replace, and the overlay replacing it for `admin@garam-dev` is `garamsh/gitops`'s. An operator image published here reaches that cluster when that overlay is written and not before, with nothing in this repository able to notice that it has not been — the gap `delivery.md` records for the manual publish path, one repository further away.
- **Whether the base should name the workspace image after all.** It is the overlay's by the test above and it is the one image of the three whose value would be the same everywhere today, because one build exists and no cluster has a reason to run another. The base naming it would ship one deployment's choice to every other the moment a second build appears, which is the ground the test rests on; leaving it with the overlay costs a value nobody has typed yet in any repository, so every agent `admin@garam-dev` runs carries no workspace. What would settle it is a second build, or a deployment that has run without one long enough for the log line to be the wrong place to say so.
