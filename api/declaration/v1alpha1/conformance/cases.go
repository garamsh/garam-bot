package conformance

import "strings"

// Case is one object the suite admits or refuses.
type Case struct {
	// Requirement is the identifier of the requirement in ../README.md the case tests.
	Requirement string
	// Name says what the case holds.
	Name string
	// Manifest is the object, as a YAML document.
	Manifest string
	// Admit is whether the spec admits the object.
	Admit bool
	// WantSpec, when set, is the admitted spec as JSON.
	WantSpec string
}

const header = "apiVersion: bot.garam.sh/v1alpha1\n"

// bot returns a Bot named mira whose spec is the minimal one with extra appended, extra being YAML
// lines indented under spec.
func bot(extra string) string {
	return header + `kind: Bot
metadata: {name: mira}
spec:
  persona: {role: Game Lead}
  agent: {harness: claude-code}
` + extra
}

// secrets returns a Bot whose permissions name the one secret reference ref.
func secrets(ref string) string {
	return bot("  permissions: {secrets: [\"" + ref + "\"]}\n")
}

// tool returns a Bot whose permissions name the one tool entry, a YAML flow-mapping body, and the
// secret reference deploy-key/token.
func tool(entry string) string {
	return bot("  permissions: {secrets: [deploy-key/token], tools: [{name: deploy, " + entry + "}]}\n")
}

// service returns a Bot whose permissions name the one service entry, a YAML flow-mapping body.
func service(entry string) string {
	return bot("  permissions: {services: [{" + entry + "}]}\n")
}

// federated is a federated credential every TOOL-1 case that changes another field starts from.
const federated = "federated: {tokenURL: \"https://sts.example.com/v1/token\", audience: sts.example.com, scope: \"repo:read deploy\"}"

// metadata returns the minimal Bot with fields, a YAML flow-mapping body, added to its metadata.
func metadata(fields string) string {
	return strings.Replace(bot(""), "{name: mira}", "{name: mira, "+fields+"}", 1)
}

// workspaceClass returns a WorkspaceClass named small whose spec is spec, a YAML flow mapping.
func workspaceClass(spec string) string {
	return header + "kind: WorkspaceClass\nmetadata: {name: small}\nspec: " + spec + "\n"
}

// Cases returns every case of the suite.
func Cases() []Case {
	return []Case{
		{Requirement: "SCH-1", Name: "a minimal Bot is admitted", Manifest: bot(""), Admit: true},
		{Requirement: "SCH-1", Name: "a Bot with every field is admitted", Admit: true, Manifest: strings.Replace(bot(`  workspaces:
  - {name: main, ref: {name: neocity-main, access: SharedRead}}
  - {name: scratch, template: {class: small, lifetime: Session}}
  permissions:
    tools: [{name: git}, {name: shell}]
    secrets: [deploy-key/ssh]
    egress: [{host: github.com}, {host: api.github.com}]
  placement: Shared
  pool: game-team
`), "{role: Game Lead}", `{role: Game Lead, instructions: "Lead the game team."}`, 1)},
		{Requirement: "SCH-1", Name: "a Workspace is admitted", Admit: true,
			Manifest: header + "kind: Workspace\nmetadata: {name: neocity-main}\nspec: {class: small}\n"},
		{Requirement: "SCH-1", Name: "a WorkspaceClass is admitted", Admit: true,
			Manifest: workspaceClass("{provider: mvmd, resources: {cpu: 2, memory: 4Gi, disk: 20Gi}, idle: {sleepAfter: 15m}}")},
		{Requirement: "SCH-1", Name: "a BotPool is admitted", Admit: true,
			Manifest: header + "kind: BotPool\nmetadata: {name: game-team}\nspec: {maxBotsPerPod: 50}\n"},

		{Requirement: "SCH-2", Name: "another version of the group is refused",
			Manifest: strings.Replace(bot(""), "v1alpha1", "v1", 1)},
		{Requirement: "SCH-2", Name: "a kind the spec does not declare is refused",
			Manifest: strings.Replace(bot(""), "kind: Bot", "kind: Agent", 1)},

		{Requirement: "SCH-3", Name: "an unknown field in spec is refused", Manifest: bot("  triggers: [mail]\n")},
		{Requirement: "SCH-3", Name: "an unknown field in a nested object is refused",
			Manifest: bot("  workspaces: [{name: main, ref: {name: neocity-main, mode: rw}}]\n")},

		{Requirement: "SCH-4", Name: "a Bot without persona.role is refused",
			Manifest: strings.Replace(bot(""), "{role: Game Lead}", "{instructions: x}", 1)},
		{Requirement: "SCH-4", Name: "a Bot without agent is refused",
			Manifest: strings.Replace(bot(""), "  agent: {harness: claude-code}\n", "", 1)},
		{Requirement: "SCH-4", Name: "a harness that is not a DNS label is refused",
			Manifest: strings.Replace(bot(""), "claude-code", "Claude_Code", 1)},
		{Requirement: "SCH-4", Name: "a placement outside its enum is refused", Manifest: bot("  placement: Anywhere\n")},
		{Requirement: "SCH-4", Name: "an attachment with both ref and template is refused",
			Manifest: bot("  workspaces: [{name: main, ref: {name: neocity-main}, template: {class: small, lifetime: Bot}}]\n")},
		{Requirement: "SCH-4", Name: "an attachment with neither ref nor template is refused",
			Manifest: bot("  workspaces: [{name: main}]\n")},
		{Requirement: "SCH-4", Name: "two attachments of one name are refused",
			Manifest: bot("  workspaces: [{name: main, ref: {name: a}}, {name: main, ref: {name: b}}]\n")},
		{Requirement: "SCH-4", Name: "a tool named twice is refused", Manifest: bot("  permissions: {tools: [{name: git}, {name: git}]}\n")},
		{Requirement: "SCH-4", Name: "a host named twice is refused",
			Manifest: bot("  permissions: {egress: [{host: github.com}, {host: github.com}]}\n")},
		{Requirement: "SCH-4", Name: "an egress host that is an IP address is refused",
			Manifest: bot("  permissions: {egress: [{host: 10.0.0.1}]}\n")},
		{Requirement: "SCH-4", Name: "a Dedicated bot naming a pool is refused",
			Manifest: bot("  placement: Dedicated\n  pool: game-team\n")},
		{Requirement: "SCH-4", Name: "a Dedicated bot without a pool is admitted", Admit: true,
			Manifest: bot("  placement: Dedicated\n")},
		{Requirement: "SCH-4", Name: "a template lifetime outside its enum is refused",
			Manifest: bot("  workspaces: [{name: main, template: {class: small, lifetime: Forever}}]\n")},
		{Requirement: "SCH-4", Name: "a BotPool of zero bots per pod is refused",
			Manifest: header + "kind: BotPool\nmetadata: {name: game-team}\nspec: {maxBotsPerPod: 0}\n"},
		{Requirement: "SCH-4", Name: "a WorkspaceClass that sleeps after zero is refused",
			Manifest: workspaceClass("{provider: mvmd, resources: {cpu: 2, memory: 4Gi, disk: 20Gi}, idle: {sleepAfter: 0s}}")},
		{Requirement: "SCH-4", Name: "a negative resource is refused",
			Manifest: workspaceClass("{provider: mvmd, resources: {cpu: \"-2\", memory: 4Gi, disk: 20Gi}}")},
		{Requirement: "SCH-4", Name: "a zero resource is refused",
			Manifest: workspaceClass("{provider: mvmd, resources: {cpu: 2, memory: \"0\", disk: 20Gi}}")},
		{Requirement: "SCH-4", Name: "a resource that is not a quantity is refused",
			Manifest: workspaceClass("{provider: mvmd, resources: {cpu: two, memory: 4Gi, disk: 20Gi}}")},
		{Requirement: "SCH-4", Name: "an object whose name is not a DNS subdomain is refused",
			Manifest: strings.Replace(bot(""), "{name: mira}", "{name: Mira}", 1)},
		{Requirement: "SCH-4", Name: "a label value with a space is refused", Manifest: metadata("labels: {team: \"a b\"}")},
		{Requirement: "SCH-4", Name: "an invalid label key is refused", Manifest: metadata("labels: {\"-x/\": a}")},
		{Requirement: "SCH-4", Name: "an invalid annotation key is refused", Manifest: metadata("annotations: {\"-x/\": a}")},
		{Requirement: "SCH-4", Name: "an invalid finalizer is refused", Manifest: metadata("finalizers: [\"bad finalizer\"]")},
		{Requirement: "SCH-4", Name: "a resourceVersion on a create is refused", Manifest: metadata("resourceVersion: \"7\"")},
		{Requirement: "SCH-4", Name: "valid labels, annotations and finalizers are admitted", Admit: true,
			Manifest: metadata("labels: {team: game}, annotations: {example.com/note: x}, finalizers: [example.com/keep]")},

		{Requirement: "SCH-5", Name: "placement defaults to Shared and access to Exclusive", Admit: true,
			Manifest: bot("  workspaces: [{name: main, ref: {name: neocity-main}}]\n"),
			WantSpec: `{"persona":{"role":"Game Lead"},"agent":{"harness":"claude-code"},` +
				`"workspaces":[{"name":"main","ref":{"name":"neocity-main","access":"Exclusive"}}],"placement":"Shared"}`},

		{Requirement: "SCH-6", Name: "a status in the declaration is admitted and not taken", Admit: true,
			Manifest: bot("") + "status: {observedGeneration: 7}\n"},
		{Requirement: "SCH-6", Name: "a status whose fields are named but mistyped is admitted and not taken", Admit: true,
			Manifest: bot("") + "status: {observedGeneration: \"x\", conditions: [{type: Running, status: 7}]}\n"},
		{Requirement: "SCH-6", Name: "a status with an unknown field is refused",
			Manifest: bot("") + "status: {junk: 1}\n"},
		{Requirement: "SCH-6", Name: "a condition with an unknown field is refused",
			Manifest: bot("") + "status: {conditions: [{type: Running, junk: 1}]}\n"},
		{Requirement: "SCH-6", Name: "a status on a WorkspaceClass, which has none, is refused",
			Manifest: workspaceClass("{provider: mvmd, resources: {cpu: 2, memory: 4Gi, disk: 20Gi}}") + "status: {x: 1}\n"},
		{Requirement: "SCH-6", Name: "a status on a BotPool, which has none, is refused",
			Manifest: header + "kind: BotPool\nmetadata: {name: game-team}\nspec: {maxBotsPerPod: 5}\nstatus: {x: 1}\n"},

		{Requirement: "IMG-1", Name: "a Bot naming an image is refused",
			Manifest: strings.Replace(bot(""), "{harness: claude-code}", "{harness: claude-code, image: example.com/agent:1}", 1)},
		{Requirement: "IMG-1", Name: "a WorkspaceClass naming an image is refused",
			Manifest: workspaceClass("{provider: mvmd, image: example.com/ws:1, resources: {cpu: 2, memory: 4Gi, disk: 20Gi}}")},

		{Requirement: "SEC-1", Name: "a reference of a name and a key is admitted", Manifest: secrets("deploy-key/ssh"), Admit: true},
		{Requirement: "SEC-1", Name: "a dotted name and a dotted key are admitted",
			Manifest: secrets("deploy.keys/id_ed25519.pub"), Admit: true},
		{Requirement: "SEC-1", Name: "a reference without a key is refused", Manifest: secrets("deploy-key")},
		{Requirement: "SEC-1", Name: "a reference naming a namespace is refused", Manifest: secrets("other-team/deploy-key/ssh")},
		{Requirement: "SEC-1", Name: "a name that is not a DNS subdomain is refused", Manifest: secrets("Deploy-Key/ssh")},
		{Requirement: "SEC-1", Name: "the key . is refused", Manifest: secrets("deploy-key/.")},
		{Requirement: "SEC-1", Name: "the key .. is refused", Manifest: secrets("deploy-key/..")},
		{Requirement: "SEC-1", Name: "a name over 253 characters is refused",
			Manifest: secrets(strings.Repeat("a", 254) + "/ssh")},
		{Requirement: "SEC-1", Name: "a key over 253 characters is refused",
			Manifest: secrets("deploy-key/" + strings.Repeat("k", 254))},

		{Requirement: "TOOL-1", Name: "a tool by secretRef is admitted", Admit: true,
			Manifest: tool("server: \"https://mcp.example.com/deploy\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a federated tool is admitted", Admit: true,
			Manifest: tool("server: \"https://mcp.example.com:8443/mcp\", " + federated)},
		{Requirement: "TOOL-1", Name: "a tool with no credential, the garam mode, is admitted", Admit: true,
			Manifest: tool("server: \"https://mcp.example.com/deploy\"")},
		{Requirement: "TOOL-1", Name: "a tool named alone is admitted", Admit: true,
			Manifest: bot("  permissions: {tools: [{name: deploy}]}\n")},
		{Requirement: "TOOL-1", Name: "a secretRef outside permissions.secrets is refused",
			Manifest: tool("server: \"https://mcp.example.com/deploy\", secretRef: other-key/token")},
		{Requirement: "TOOL-1", Name: "a secretRef with no permissions.secrets is refused",
			Manifest: bot("  permissions: {tools: [{name: deploy, server: \"https://mcp.example.com\", secretRef: deploy-key/token}]}\n")},
		{Requirement: "TOOL-1", Name: "a tool with both credentials is refused",
			Manifest: tool("server: \"https://mcp.example.com/deploy\", secretRef: deploy-key/token, " + federated)},
		{Requirement: "TOOL-1", Name: "a secretRef with no server is refused", Manifest: tool("secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a federated tool with no server is refused", Manifest: tool(federated)},
		{Requirement: "TOOL-1", Name: "a server that is not https is refused",
			Manifest: tool("server: \"http://mcp.example.com/deploy\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server with a query is refused",
			Manifest: tool("server: \"https://mcp.example.com/deploy?key=x\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server at an IP literal is refused",
			Manifest: tool("server: \"https://10.0.0.7/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server at an IPv6 literal is refused",
			Manifest: tool("server: \"https://[::1]/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server whose host has an empty label is refused",
			Manifest: tool("server: \"https://mcp..example.com/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server on port 0 is refused",
			Manifest: tool("server: \"https://mcp.example.com:0/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server on port 65536 is refused",
			Manifest: tool("server: \"https://mcp.example.com:65536/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server at localhost is refused",
			Manifest: tool("server: \"https://localhost:8443/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server below localhost is refused",
			Manifest: tool("server: \"https://mcp.localhost/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server at a cluster Service is refused",
			Manifest: tool("server: \"https://mcp.tools.svc/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server below cluster.local is refused",
			Manifest: tool("server: \"https://mcp.tools.svc.cluster.local/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server below internal is refused",
			Manifest: tool("server: \"https://metadata.google.internal/computeMetadata\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a token URL at a cluster Service is refused",
			Manifest: tool("server: \"https://mcp.example.com\", federated: {tokenURL: \"https://sts.kube-system.svc/token\", audience: sts.example.com}")},
		{Requirement: "TOOL-1", Name: "a host only ending in those letters is admitted", Admit: true,
			Manifest: tool("server: \"https://mcpsvc.example.com/localhost/internal\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a server on port 65535 is admitted", Admit: true,
			Manifest: tool("server: \"https://mcp.example.com:65535/mcp\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a token URL at an IP literal is refused",
			Manifest: tool("server: \"https://mcp.example.com\", federated: {tokenURL: \"https://192.168.1.4/token\", audience: sts.example.com}")},
		{Requirement: "TOOL-1", Name: "a second tool's secretRef outside permissions.secrets is refused",
			Manifest: bot("  permissions:\n    secrets: [deploy-key/token]\n    tools:\n" +
				"    - {name: deploy, server: \"https://mcp.example.com/deploy\", secretRef: deploy-key/token}\n" +
				"    - {name: search, server: \"https://mcp.example.com/search\", secretRef: other-key/token}\n")},
		{Requirement: "TOOL-1", Name: "a server with credentials is refused",
			Manifest: tool("server: \"https://user:secret@mcp.example.com/deploy\", secretRef: deploy-key/token")},
		{Requirement: "TOOL-1", Name: "a federated credential with no token URL is refused",
			Manifest: tool("server: \"https://mcp.example.com\", federated: {audience: sts.example.com}")},
		{Requirement: "TOOL-1", Name: "a federated credential with no audience is refused",
			Manifest: tool("server: \"https://mcp.example.com\", federated: {tokenURL: \"https://sts.example.com/token\"}")},
		{Requirement: "TOOL-1", Name: "an audience with a space is refused",
			Manifest: tool("server: \"https://mcp.example.com\", federated: {tokenURL: \"https://sts.example.com/token\", audience: \"a b\"}")},
		{Requirement: "TOOL-1", Name: "a scope with a quote is refused",
			Manifest: tool("server: \"https://mcp.example.com\", federated: {tokenURL: \"https://sts.example.com/token\", audience: a, scope: \"repo\\\"\"}")},

		{Requirement: "SVC-1", Name: "a codehub service is admitted", Admit: true,
			Manifest: service("name: codehub, server: \"https://codehub.example.com\", audience: codehub.example.com")},
		{Requirement: "SVC-1", Name: "a service of no name in the release is refused",
			Manifest: service("name: gitea, server: \"https://codehub.example.com\", audience: codehub.example.com")},
		{Requirement: "SVC-1", Name: "a service with no server is refused", Manifest: service("name: codehub, audience: codehub.example.com")},
		{Requirement: "SVC-1", Name: "a service with no audience is refused", Manifest: service("name: codehub, server: \"https://codehub.example.com\"")},
		{Requirement: "SVC-1", Name: "a service server that is not https is refused",
			Manifest: service("name: codehub, server: \"http://codehub.example.com\", audience: codehub.example.com")},
		{Requirement: "SVC-1", Name: "a service server at a cluster Service is refused",
			Manifest: service("name: codehub, server: \"https://codehub.tools.svc\", audience: codehub.example.com")},
		{Requirement: "SVC-1", Name: "a service named twice is refused",
			Manifest: bot("  permissions:\n    services:\n" +
				"    - {name: codehub, server: \"https://codehub.example.com\", audience: codehub.example.com}\n" +
				"    - {name: codehub, server: \"https://other.example.com\", audience: other.example.com}\n")},
		{Requirement: "SVC-1", Name: "an audience with a space is refused",
			Manifest: service("name: codehub, server: \"https://codehub.example.com\", audience: \"a b\"")},

		{Requirement: "OWN-4", Name: "a malformed ownership marker does not refuse the object", Admit: true,
			Manifest: strings.Replace(bot(""), "{name: mira}", "{name: mira, labels: {bot.garam.sh/managed-by: garam}}", 1)},
	}
}
