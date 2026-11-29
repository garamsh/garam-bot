{{/*
The names every object shares. One release per namespace: the connector's Service, Secret and
ConfigMap names are its flags' defaults, which the manager's flags name too.
*/}}
{{- define "garam-connector.serviceName" -}}garam-connector{{- end -}}
{{- define "garam-connector.identitySecret" -}}garam-connector-identity{{- end -}}
{{- define "garam-connector.trustConfigMap" -}}garam-connector-trust{{- end -}}
{{- define "garam-connector.naruCallerSecret" -}}garam-connector-naru-caller{{- end -}}
{{- define "garam-connector.claimName" -}}garam-connector-claim{{- end -}}
{{- define "garam-connector.audience" -}}garam-connector{{- end -}}
{{- define "garam-connector.botTokenPort" -}}8443{{- end -}}
{{- define "garam-connector.workspaceAudience" -}}garam-workspace{{- end -}}
{{- define "garam-connector.modelGatewayService" -}}garam-model-gateway{{- end -}}
{{- define "garam-connector.modelGatewaySigningSecret" -}}garam-model-gateway-signing-key{{- end -}}
{{- define "garam-connector.modelGatewayServingSecret" -}}garam-model-gateway-serving{{- end -}}
{{- define "garam-connector.modelGatewayTrustConfigMap" -}}garam-model-gateway-trust{{- end -}}
{{- define "garam-connector.modelGatewayPort" -}}8443{{- end -}}
{{- define "garam-connector.modelGatewayIssuePort" -}}8444{{- end -}}
{{- define "garam-connector.modelGatewayAudience" -}}garam-model-gateway{{- end -}}
{{- define "garam-connector.toolProxyService" -}}garam-tool-proxy{{- end -}}
{{- define "garam-connector.toolProxySigningSecret" -}}garam-tool-proxy-signing-key{{- end -}}
{{- define "garam-connector.toolProxyServingSecret" -}}garam-tool-proxy-serving{{- end -}}
{{- define "garam-connector.toolProxyTrustConfigMap" -}}garam-tool-proxy-trust{{- end -}}
{{- define "garam-connector.toolProxyAudience" -}}garam-tool-proxy{{- end -}}
{{- define "garam-connector.toolProxyPort" -}}8443{{- end -}}
{{- define "garam-connector.toolProxyIssuePort" -}}8444{{- end -}}
{{/* The label the Pod provider gives every workspace Pod (pkg/podworkspace). */}}
{{- define "garam-connector.workspaceLabel" -}}garam-bot.garam.sh/workspace{{- end -}}

{{/* The release a claim names, <release-namespace>/<release-name> (CLAIM-1). */}}
{{- define "garam-connector.release" -}}{{ .Release.Namespace }}/{{ .Release.Name }}{{- end -}}

{{/* The watched namespaces, as a list: the release namespace alone where none is given. */}}
{{- define "garam-connector.watched" -}}
{{- $watched := .Values.watchNamespaces | default (list .Release.Namespace) | uniq -}}
{{- toJson $watched -}}
{{- end -}}

{{- define "garam-connector.labels" -}}
app.kubernetes.io/part-of: garam-connector
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/* The selector of one program's Pods; the argument is a dict of root and program. */}}
{{- define "garam-connector.selector" -}}
app.kubernetes.io/name: {{ .program }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
{{- end -}}

{{/* image refuses a reference not pinned by digest; the argument is a dict of name and ref. */}}
{{- define "garam-connector.image" -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9._/:-]*[a-z0-9])?:[A-Za-z0-9_][A-Za-z0-9._-]*@sha256:[0-9a-f]{64}$" .ref) -}}
{{- fail (printf "images.%s must be <repository>:<tag>@sha256:<digest>, and is %q" .name .ref) -}}
{{- end -}}
{{- .ref -}}
{{- end -}}

{{/* The Pod-wide security context PodSecurity restricted admits (ADR 0091 decision 7). */}}
{{- define "garam-connector.podSecurity" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
seccompProfile:
  type: RuntimeDefault
{{- end -}}

{{- define "garam-connector.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: ["ALL"]
{{- end -}}

{{/* The DNS egress rule. */}}
{{- define "garam-connector.dnsEgress" -}}
- to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: {{ .Values.dns.namespace }}
      podSelector:
        matchLabels:
          {{- toYaml .Values.dns.podSelector | nindent 10 }}
  ports:
    - protocol: UDP
      port: 53
    - protocol: TCP
      port: 53
{{- end -}}

{{/* The API server egress rule; apiServer.cidr is required. */}}
{{- define "garam-connector.apiServerEgress" -}}
- to:
    - ipBlock:
        cidr: {{ required "apiServer.cidr is required: the address range the Kubernetes API is reached at" .Values.apiServer.cidr }}
  ports:
    - protocol: TCP
      port: {{ .Values.apiServer.port }}
{{- end -}}

{{/* The metrics ingress rule, where metrics are on. */}}
{{- define "garam-connector.metricsIngress" -}}
{{- if .Values.metrics.enabled }}
{{- if not .Values.metrics.from }}
{{- fail "metrics.from is required where metrics are enabled: name who scrapes them" }}
{{- end }}
- from:
    {{- toYaml .Values.metrics.from | nindent 4 }}
  ports:
    - protocol: TCP
      port: {{ .Values.metrics.port }}
{{- end }}
{{- end -}}


{{/*
garamOn answers "true" where the connector connects to garam: connector.garamURL and
connector.garamRoot.configMap are set together. Neither set, garam is off: the connector registers
nothing and reaches no garam (ADR 0099 decision 3), so a proxy to garam is refused.
*/}}
{{- define "garam-connector.garamOn" -}}
{{- $c := .Values.connector -}}
{{- if and $c.garamURL $c.garamRoot.configMap -}}
true
{{- else if or $c.garamURL $c.garamRoot.configMap -}}
{{- fail "connector.garamURL and connector.garamRoot.configMap are set together, or neither is and garam is off" -}}
{{- else if .Values.proxy.url -}}
{{- fail "proxy.url is set where garam is off: the proxy is how the connector reaches garam" -}}
{{- end -}}
{{- end -}}

{{/*
workspaceEgress renders a workspaces.<provider>.egress list as the connector's
<cidr>/<protocol>/<port>[-<port>] rules, and refuses one without a rule to port 53, so a workspace
resolves its URLs' names (ADR 0099 decision 7). The argument is a dict of name and rules.
*/}}
{{- define "garam-connector.workspaceEgress" -}}
{{- $rules := list -}}
{{- $dns := false -}}
{{- range .rules -}}
{{- $port := required (printf "workspaces.%s.egress: each rule names a port" $.name) .port | int -}}
{{- $end := .endPort | default $port | int -}}
{{- if and (le $port 53) (ge $end 53) -}}{{- $dns = true -}}{{- end -}}
{{- $range := ternary (printf "%d" $port) (printf "%d-%d" $port $end) (eq $port $end) -}}
{{- $rules = append $rules (printf "%s/%s/%s" (required (printf "workspaces.%s.egress: each rule names a cidr" $.name) .cidr) (required (printf "workspaces.%s.egress: each rule names a protocol" $.name) .protocol) $range) -}}
{{- end -}}
{{- if not $dns -}}
{{- fail (printf "workspaces.%s.egress must include a rule to port 53, so a workspace resolves its URLs' names" .name) -}}
{{- end -}}
{{- join "," $rules -}}
{{- end -}}

{{/*
workspacesOn answers "true" where the connector serves the bots' workspaces, and refuses a partial
configuration as the connector does, so a render does not ship one it would refuse at start.
*/}}
{{- define "garam-connector.workspacesOn" -}}
{{- $w := .Values.workspaces -}}
{{- if and .Values.connector.enabled $w.namespace -}}
{{- $watched := include "garam-connector.watched" . | fromJsonArray -}}
{{- if has $w.namespace (append $watched .Release.Namespace) -}}
{{- fail (printf "workspaces.namespace %s is the release namespace or a watched one" $w.namespace) -}}
{{- end -}}
{{- if not .Values.connector.naru.enabled -}}
{{- if or $w.naru.modelGatewayURL $w.naru.toolProxyURL $w.naru.egress -}}
{{- fail "workspaces.naru is set where connector.naru is off" -}}
{{- end -}}
{{- end -}}
true
{{- else if and .Values.connector.enabled (or .Values.images.workspaceHelper .Values.images.agents $w.pod.modelGatewayURL $w.pod.toolProxyURL $w.pod.egress $w.naru.modelGatewayURL $w.naru.toolProxyURL $w.naru.egress) -}}
{{- fail "images.workspaceHelper, images.agents or workspaces.pod or naru is set without workspaces.namespace" -}}
{{- end -}}
{{- end -}}

{{/*
mailboxOn answers "true" where a garam-owned Bot long-polls its garam mailbox: connector.garamMachine.url
and .origin are set together, with garam and the connector on. One without the other, or either with
garam or the connector off, is refused. So is an origin of another spelling than garam's issuer, which
would refuse every message, and a proxy.url carrying a credential, which every such Bot's Pod would
hold.
*/}}
{{- define "garam-connector.mailboxOn" -}}
{{- $m := .Values.connector.garamMachine -}}
{{- if and $m.url $m.origin -}}
{{- if not .Values.connector.enabled -}}
{{- fail "connector.garamMachine is set where the connector is off: a Bot reaches no garam token without it" -}}
{{- else if not (include "garam-connector.garamOn" .) -}}
{{- fail "connector.garamMachine is set where garam is off" -}}
{{- else if not (regexMatch "^https://([a-z0-9.-]+|\\[[0-9a-f:.]+\\])(:[0-9]+)?$" $m.origin) -}}
{{- fail "connector.garamMachine.origin is https://<lowercase host>[:<port>], with no path or trailing slash" -}}
{{- else if regexMatch "^[^/]*//[^/]*@" .Values.proxy.url -}}
{{- fail "proxy.url carries a credential, which every garam-owned Bot's Pod would hold, where connector.garamMachine is set" -}}
{{- end -}}
true
{{- else if or $m.url $m.origin -}}
{{- fail "connector.garamMachine.url and connector.garamMachine.origin are set together, or neither is" -}}
{{- end -}}
{{- end -}}

{{/*
botNoProxy is what a garam-owned Bot's Pod reaches directly where it reaches garam through proxy.url:
the connector's Service and the cluster's own names.
*/}}
{{- define "garam-connector.botNoProxy" -}}
{{ include "garam-connector.serviceName" . }}.{{ .Release.Namespace }}.svc,.svc,.cluster.local,localhost,127.0.0.1
{{- end -}}

{{/*
modelGatewayOn answers "true" where the chart runs the model gateway for the Pod workspaces
(operator ADR 0100): modelGateway.enabled, with the bots' workspaces on. The gateway then is the Pod
workspaces' model gateway, so workspaces.pod.modelGatewayURL, which names another, is refused. Its
namespace is its own: one the release, a watched or the workspace namespace is would give the manager
or the connector rights over its keys, its roots or the connector's credential. So is a watched release
namespace, where the manager could run a Pod as the connector and take its credential. A cluster that
enforces no NetworkPolicy would leave both surfaces open to every Pod, and is refused too.
*/}}
{{- define "garam-connector.modelGatewayOn" -}}
{{- if .Values.modelGateway.enabled -}}
{{- $namespace := .Values.modelGateway.namespace -}}
{{- $watched := include "garam-connector.watched" . | fromJsonArray -}}
{{- if not (include "garam-connector.workspacesOn" .) -}}
{{- fail "modelGateway.enabled needs the bots' workspaces: set workspaces.namespace, with the connector on" -}}
{{- else if .Values.workspaces.pod.modelGatewayURL -}}
{{- fail "workspaces.pod.modelGatewayURL is set where modelGateway is enabled: the Pod workspaces use the chart's gateway" -}}
{{- else if not $namespace -}}
{{- fail "modelGateway.namespace is required where modelGateway is enabled: the gateway runs in a namespace of its own" -}}
{{- else if has $namespace (append (append $watched .Release.Namespace) .Values.workspaces.namespace) -}}
{{- fail (printf "modelGateway.namespace %s is the release namespace, a watched one or the workspace namespace" $namespace) -}}
{{- else if has .Release.Namespace $watched -}}
{{- fail "modelGateway.enabled needs watchNamespaces that leave out the release namespace: the manager could run a Pod there as the connector and take its credential" -}}
{{- else if not .Values.workspaces.pod.enforcesNetworkPolicy -}}
{{- fail "modelGateway.enabled needs workspaces.pod.enforcesNetworkPolicy: the gateway's NetworkPolicy keeps its surfaces to the connector and the workspaces" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{/*
toolProxyOn answers "true" where the chart runs the tool proxy for the Pod workspaces (operator ADR
0101): toolProxy.enabled, with the bots' workspaces on. The proxy then is the Pod workspaces' tool
proxy, so workspaces.pod.toolProxyURL, which names another, is refused. Its namespace is its own: one
the release, a watched, the workspace or the model gateway's namespace is would give another program
rights over the tools' credentials, the proxy's keys or its roots. So is a watched release namespace,
where the manager could run a Pod as the connector and take its credential. A cluster that enforces no
NetworkPolicy would leave both surfaces open to every Pod, and is refused too. The Bots' tool Secrets
are in toolProxy.credentialsNamespace, apart from the proxy's keys and roots, so the manager, which
writes them, holds no right where those are. It is refused where it is the proxy's namespace or one of
those its own is refused as.
*/}}
{{- define "garam-connector.toolProxyOn" -}}
{{- if .Values.toolProxy.enabled -}}
{{- $namespace := .Values.toolProxy.namespace -}}
{{- $watched := include "garam-connector.watched" . | fromJsonArray -}}
{{- $taken := append (append $watched .Release.Namespace) .Values.workspaces.namespace -}}
{{- if .Values.modelGateway.enabled -}}
{{- $taken = append $taken .Values.modelGateway.namespace -}}
{{- end -}}
{{- if not (include "garam-connector.workspacesOn" .) -}}
{{- fail "toolProxy.enabled needs the bots' workspaces: set workspaces.namespace, with the connector on" -}}
{{- else if .Values.workspaces.pod.toolProxyURL -}}
{{- fail "workspaces.pod.toolProxyURL is set where toolProxy is enabled: the Pod workspaces use the chart's proxy" -}}
{{- else if not $namespace -}}
{{- fail "toolProxy.namespace is required where toolProxy is enabled: the proxy runs in a namespace of its own" -}}
{{- else if has $namespace $taken -}}
{{- fail (printf "toolProxy.namespace %s is the release namespace, a watched one, the workspace namespace or the model gateway's" $namespace) -}}
{{- else if has .Release.Namespace $watched -}}
{{- fail "toolProxy.enabled needs watchNamespaces that leave out the release namespace: the manager could run a Pod there as the connector and take its credential" -}}
{{- else if not .Values.toolProxy.credentialsNamespace -}}
{{- fail "toolProxy.credentialsNamespace is required where toolProxy is enabled: the Bots' tool Secrets are in a namespace of their own" -}}
{{- else if has .Values.toolProxy.credentialsNamespace (append $taken $namespace) -}}
{{- fail (printf "toolProxy.credentialsNamespace %s is the proxy's namespace, the release namespace, a watched one, the workspace namespace or the model gateway's" .Values.toolProxy.credentialsNamespace) -}}
{{- else if not .Values.workspaces.pod.enforcesNetworkPolicy -}}
{{- fail "toolProxy.enabled needs workspaces.pod.enforcesNetworkPolicy: the proxy's NetworkPolicy keeps its surfaces to the connector and the workspaces" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}
