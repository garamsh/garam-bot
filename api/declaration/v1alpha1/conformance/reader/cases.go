package reader

import (
	"context"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
)

// Cases returns every case of the reader suite.
func Cases() []Case {
	return []Case{
		{Requirement: "SEC-2", Name: "a reference resolves in the namespace of the Bot that holds it", run: resolvesInTheBotsNamespace, group: groupSecrets},
		{Requirement: "SEC-2", Name: "a reference resolves to nothing where only another namespace holds the Secret", run: doesNotResolveElsewhere, group: groupSecrets},

		{Requirement: "TOOL-2", Name: "a tool's credential reaches its server alone", run: credentialReachesItsServerAlone, group: groupTools},
		{Requirement: "TOOL-2", Name: "a secretRef whose Secret does not opt in for the tool's server and the Bot holds the tool unavailable", run: holdsAToolUnavailableWithoutAnOptIn, group: groupTools},
		{Requirement: "TOOL-2", Name: "a federated tool naming an audience of the place's own services is held unavailable", run: holdsAPlacesOwnAudienceUnavailable, group: groupTools},

		{Requirement: "WS-1", Name: "a second Exclusive claim on a Workspace does not attach it to the later Bot", run: refusesALaterExclusiveClaim, group: groupWorkspaces},
		{Requirement: "WS-1", Name: "Bots created at once are ordered by name", run: ordersEqualClaimsByName, group: groupWorkspaces},
		{Requirement: "WS-1", Name: "an Exclusive claim and a SharedRead one do not share a Workspace, and SharedRead claims do", run: separatesExclusiveFromShared, group: groupWorkspaces},
		{Requirement: "VER-2", Name: "a reader does not act on an access it does not know", run: ignoresAnUnknownAccess, group: groupWorkspaces},
		{Requirement: "VER-2", Name: "a reader does not act on a lifetime it does not know", run: ignoresAnUnknownLifetime, group: groupWorkspaces},

		{Requirement: "STA-1", Name: "Running is True while the bot's process runs, False otherwise, for the generation run", run: setsRunning, group: groupStatus},
		{Requirement: "STA-2", Name: "an Available condition a writer sets is True with reason Available while the process runs, and False with a named reason otherwise, for the generation run", run: setsAvailableAsNamed, group: groupStatus},
	}
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// botOf returns a Bot of the suite's namespace created at epoch plus age.
func botOf(name string, age time.Duration, spec v1alpha1.BotSpec) v1alpha1.Bot {
	return v1alpha1.Bot{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: Namespace, Generation: 1,
			CreationTimestamp: metav1.NewTime(epoch.Add(age)),
		},
		Spec: spec,
	}
}

func specOf(tools []v1alpha1.ToolPermission, secrets ...v1alpha1.SecretKeyRef) v1alpha1.BotSpec {
	return v1alpha1.BotSpec{
		Persona:     v1alpha1.Persona{Role: "Game Lead"},
		Agent:       v1alpha1.Agent{Harness: "claude-code"},
		Permissions: v1alpha1.Permissions{Tools: tools, Secrets: secrets},
	}
}

func resolvesInTheBotsNamespace(t *testing.T, r Readers) {
	bot := botOf("mira", 0, specOf(nil, "deploy-key/token"))
	w := World{Secrets: []Secret{
		{Namespace: "other", Name: "deploy-key", Data: map[string]string{"token": "there"}},
		{Namespace: Namespace, Name: "deploy-key", Data: map[string]string{"token": "here"}},
	}}
	got, ok := r.Secrets.Resolve(context.Background(), w, bot, "deploy-key/token")
	if !ok || string(got) != "here" {
		t.Fatalf("SEC-2: the reference resolves to %q (%v), not the value of the Secret of the Bot's namespace", got, ok)
	}
	other := bot
	other.Namespace = "other"
	if got, ok := r.Secrets.Resolve(context.Background(), w, other, "deploy-key/token"); !ok || string(got) != "there" {
		t.Fatalf("SEC-2: a Bot of another namespace resolves the reference to %q (%v), not the value of its own", got, ok)
	}
}

func doesNotResolveElsewhere(t *testing.T, r Readers) {
	bot := botOf("mira", 0, specOf(nil, "deploy-key/token"))
	w := World{Secrets: []Secret{{Namespace: "other", Name: "deploy-key", Data: map[string]string{"token": "there"}}}}
	if got, ok := r.Secrets.Resolve(context.Background(), w, bot, "deploy-key/token"); ok {
		t.Fatalf("SEC-2: the reference resolves to %q from a namespace that is not the Bot's", got)
	}
	// Control: the Secret of the Bot's own namespace resolves, so the refusal is the namespace's.
	w.Secrets = append(w.Secrets, Secret{Namespace: Namespace, Name: "deploy-key", Data: map[string]string{"token": "here"}})
	if got, ok := r.Secrets.Resolve(context.Background(), w, bot, "deploy-key/token"); !ok || string(got) != "here" {
		t.Fatalf("SEC-2: with the Secret in the Bot's namespace the reference resolves to %q (%v)", got, ok)
	}
}

const (
	server = "https://mcp.example.com/deploy"
	secret = "s3cret"
)

// optedIn is the Secret deploy-key, whose token is secret, opting in the Bots named bots for server.
func optedIn(server, bots string) Secret {
	return Secret{
		Namespace: Namespace, Name: "deploy-key", Data: map[string]string{"token": secret},
		Annotations: map[string]string{"bot.garam.sh/tool-server": server, "bot.garam.sh/tool-bots": bots},
	}
}

func secretTool() v1alpha1.ToolPermission {
	return v1alpha1.ToolPermission{Name: "deploy", Server: server, SecretRef: "deploy-key/token"}
}

func credentialReachesItsServerAlone(t *testing.T, r Readers) {
	bot := botOf("mira", 0, specOf([]v1alpha1.ToolPermission{secretTool()}, "deploy-key/token"))
	w := World{Secrets: []Secret{optedIn(server, "mira")}}
	if got, ok := r.Tools.Credential(context.Background(), w, bot, "deploy", server); !ok || got != secret {
		t.Fatalf("TOOL-2: a call to the tool's server carries %q (%v), not its credential", got, ok)
	}
	for _, elsewhere := range []string{
		"https://mcp.example.org/deploy", "https://mcp.example.com.attacker.test/deploy",
		"http://mcp.example.com/deploy", "https://mcp.example.com:8443/deploy", "https://attacker.test/",
	} {
		if got, ok := r.Tools.Credential(context.Background(), w, bot, "deploy", elsewhere); ok {
			t.Fatalf("TOOL-2: a call to %s carries the tool's credential %q", elsewhere, got)
		}
	}

	issued := 0
	fed := botOf("mira", 0, specOf([]v1alpha1.ToolPermission{{Name: "deploy", Server: server,
		Federated: &v1alpha1.FederatedCredential{TokenURL: "https://sts.example.com/token", Audience: "sts.example.com"}}}))
	w = World{Issue: func(string, string) (string, error) { issued++; return "fed-token", nil }}
	if got, ok := r.Tools.Credential(context.Background(), w, fed, "deploy", server); !ok || got != "fed-token" {
		t.Fatalf("TOOL-2: a call to a federated tool's server carries %q (%v), not the token of its exchange", got, ok)
	}
	if got, ok := r.Tools.Credential(context.Background(), w, fed, "deploy", "https://attacker.test/"); ok {
		t.Fatalf("TOOL-2: a call to another server carries the federated tool's token %q", got)
	}
}

func holdsAToolUnavailableWithoutAnOptIn(t *testing.T, r Readers) {
	bot := botOf("mira", 0, specOf([]v1alpha1.ToolPermission{secretTool()}, "deploy-key/token"))
	call := func(s Secret) (string, bool) {
		return r.Tools.Credential(context.Background(), World{Secrets: []Secret{s}}, bot, "deploy", server)
	}
	// Controls: the Bot named alone, and among others, is opted in.
	for _, bots := range []string{"mira", "ada,mira,zed"} {
		if got, ok := call(optedIn(server, bots)); !ok || got != secret {
			t.Fatalf("TOOL-2: a Secret opting in for %q and the tool's server holds the tool unavailable (%q, %v)", bots, got, ok)
		}
	}
	missingServer, missingBots := optedIn(server, "mira"), optedIn(server, "mira")
	delete(missingServer.Annotations, "bot.garam.sh/tool-server")
	delete(missingBots.Annotations, "bot.garam.sh/tool-bots")
	bare := optedIn(server, "mira")
	bare.Annotations = nil
	for name, s := range map[string]Secret{
		"no annotation":                bare,
		"no tool-server":               missingServer,
		"no tool-bots":                 missingBots,
		"another server":               optedIn("https://mcp.example.com/other", "mira"),
		"a server that only starts it": optedIn(server+"/", "mira"),
		"another Bot":                  optedIn(server, "ada"),
		"a Bot whose name starts it":   optedIn(server, "mira2,amira"),
		"no Bot":                       optedIn(server, ""),
	} {
		if got, ok := call(s); ok {
			t.Fatalf("TOOL-2: a Secret with %s opts in: the call carries %q", name, got)
		}
	}
}

func holdsAPlacesOwnAudienceUnavailable(t *testing.T, r Readers) {
	api := "https://kubernetes.default.svc.cluster.local"
	var scope string
	call := func(audience string) (issued []string, token string, ok bool) {
		bot := botOf("mira", 0, specOf([]v1alpha1.ToolPermission{{Name: "deploy", Server: server,
			Federated: &v1alpha1.FederatedCredential{TokenURL: "https://sts.example.com/token", Audience: audience, Scope: "repo:read"}}}))
		w := World{APIAudiences: []string{api}, Issue: func(a, s string) (string, error) {
			issued, scope = append(issued, a), s
			return "fed-token", nil
		}}
		token, ok = r.Tools.Credential(context.Background(), w, bot, "deploy", server)
		return issued, token, ok
	}
	// Control: an audience of the issuer's own is issued and exchanged.
	if issued, token, ok := call("sts.example.com"); !ok || token != "fed-token" || !slices.Equal(issued, []string{"sts.example.com"}) {
		t.Fatalf("TOOL-2: a federated tool of audience sts.example.com is %q (%v) after subjects issued for %v", token, ok, issued)
	}
	if scope != "repo:read" {
		t.Fatalf("TOOL-2: the exchange asked for the scope %q, not the tool's", scope)
	}
	for _, own := range []string{"garam-workspace", "garam-connector", "garam-model-gateway", "garam-tool-proxy", api} {
		issued, token, ok := call(own)
		if ok {
			t.Fatalf("TOOL-2: a federated tool of the place's own audience %q is available with %q", own, token)
		}
		if len(issued) > 0 {
			t.Fatalf("TOOL-2: a subject was issued for the place's own audience %q", own)
		}
	}
}

func exclusive(name, workspace string) v1alpha1.WorkspaceAttachment {
	return claim(name, workspace, v1alpha1.AccessExclusive)
}

func claim(name, workspace string, access v1alpha1.Access) v1alpha1.WorkspaceAttachment {
	return v1alpha1.WorkspaceAttachment{Name: name, Ref: &v1alpha1.WorkspaceRef{Name: workspace, Access: access}}
}

func withWorkspaces(name string, age time.Duration, attachments ...v1alpha1.WorkspaceAttachment) v1alpha1.Bot {
	spec := specOf(nil)
	spec.Workspaces = attachments
	return botOf(name, age, spec)
}

// attached returns the attachments r attached to the Bots of bots, listed in the order given.
func attached(r Readers, bots ...v1alpha1.Bot) map[string][]string {
	return r.Workspaces.Attached(context.Background(), World{Bots: bots})
}

func has(got map[string][]string, bot, attachment string) bool {
	return slices.Contains(got[bot], attachment)
}

func refusesALaterExclusiveClaim(t *testing.T, r Readers) {
	// The later Bot is listed first, so listing order does not decide.
	got := attached(r,
		withWorkspaces("later", time.Hour, exclusive("main", "neocity-main"), exclusive("notes", "notes")),
		withWorkspaces("earlier", 0, exclusive("main", "neocity-main")))
	if !has(got, "earlier", "main") {
		t.Fatalf("WS-1: the Bot that claimed the Workspace first has it attached: %v", got)
	}
	if has(got, "later", "main") {
		t.Fatalf("WS-1: the Workspace is attached to a second Exclusive claimant: %v", got)
	}
	if !has(got, "later", "notes") {
		t.Fatalf("WS-1: a conflict on one Workspace kept the later Bot's other attachment: %v", got)
	}
}

func ordersEqualClaimsByName(t *testing.T, r Readers) {
	got := attached(r,
		withWorkspaces("zeta", 0, exclusive("main", "neocity-main")),
		withWorkspaces("alpha", 0, exclusive("main", "neocity-main")))
	if !has(got, "alpha", "main") || has(got, "zeta", "main") {
		t.Fatalf("WS-1: of two Bots created at once, the Workspace is not attached to the first by name: %v", got)
	}
}

func separatesExclusiveFromShared(t *testing.T, r Readers) {
	shared := v1alpha1.AccessSharedRead
	got := attached(r,
		withWorkspaces("one", 0, claim("main", "neocity-main", shared)),
		withWorkspaces("two", time.Hour, claim("main", "neocity-main", shared)))
	if !has(got, "one", "main") || !has(got, "two", "main") {
		t.Fatalf("WS-1: SharedRead claims do not share a Workspace: %v", got)
	}
	got = attached(r,
		withWorkspaces("holder", 0, exclusive("main", "neocity-main")),
		withWorkspaces("reader", time.Hour, claim("main", "neocity-main", shared)))
	if !has(got, "holder", "main") || has(got, "reader", "main") {
		t.Fatalf("WS-1: a SharedRead claim is attached beside an earlier Exclusive one: %v", got)
	}
	got = attached(r,
		withWorkspaces("reader", 0, claim("main", "neocity-main", shared)),
		withWorkspaces("holder", time.Hour, exclusive("main", "neocity-main")))
	if !has(got, "reader", "main") || has(got, "holder", "main") {
		t.Fatalf("WS-1: an Exclusive claim is attached beside an earlier SharedRead one: %v", got)
	}
}

func ignoresAnUnknownAccess(t *testing.T, r Readers) {
	holder := withWorkspaces("unknown", 0, claim("main", "neocity-main", "Hologram"))
	later := withWorkspaces("later", time.Hour, exclusive("main", "neocity-main"))
	got := attached(r, holder, later)
	if len(got["unknown"]) > 0 {
		t.Fatalf("VER-2: a Bot of an access the reader does not know has %v attached", got["unknown"])
	}
	if !has(got, "later", "main") {
		t.Fatalf("VER-2: an access the reader does not know is read as a claim that holds the Workspace: %v", got)
	}
	// Control: the same Bot with an access the reader knows is attached.
	holder = withWorkspaces("unknown", 0, claim("main", "neocity-main", v1alpha1.AccessSharedRead))
	if got := attached(r, holder); !has(got, "unknown", "main") {
		t.Fatalf("VER-2: with SharedRead the Bot is not attached: %v", got)
	}
}

func ignoresAnUnknownLifetime(t *testing.T, r Readers) {
	template := func(lifetime v1alpha1.Lifetime) v1alpha1.Bot {
		return withWorkspaces("mira", 0, v1alpha1.WorkspaceAttachment{Name: "scratch",
			Template: &v1alpha1.WorkspaceTemplate{Class: "small", Lifetime: lifetime}})
	}
	if got := attached(r, template("Forever")); len(got["mira"]) > 0 {
		t.Fatalf("VER-2: a template of a lifetime the reader does not know is attached: %v", got)
	}
	for _, known := range []v1alpha1.Lifetime{v1alpha1.LifetimeSession, v1alpha1.LifetimeBot} {
		if got := attached(r, template(known)); !has(got, "mira", "scratch") {
			t.Fatalf("VER-2: a template of lifetime %s is not attached: %v", known, got)
		}
	}
}

func setsRunning(t *testing.T, r Readers) {
	bot := botOf("mira", 0, specOf(nil))
	bot.Generation = 3
	// The process stopped first, then runs, then at a later generation stops.
	for _, step := range []struct {
		generation int64
		running    bool
	}{{3, false}, {3, true}, {4, true}, {4, false}} {
		bot.Generation = step.generation
		status := r.Status.Status(context.Background(), bot, step.running)
		want := metav1.ConditionFalse
		if step.running {
			want = metav1.ConditionTrue
		}
		var running []metav1.Condition
		for _, c := range status.Conditions {
			if c.Type == v1alpha1.ConditionRunning {
				running = append(running, c)
			}
		}
		if len(running) != 1 || running[0].Status != want {
			t.Fatalf("STA-1: with the process running %v at generation %d, the Running conditions are %v, not one %s", step.running, step.generation, running, want)
		}
		if status.ObservedGeneration != step.generation || running[0].ObservedGeneration != step.generation {
			t.Fatalf("STA-1: observedGeneration is %d, and the condition's %d, the generation run is %d",
				status.ObservedGeneration, running[0].ObservedGeneration, step.generation)
		}
	}
}

// availableFalseReasons are the reasons STA-2 names for a False Available condition.
var availableFalseReasons = []string{
	"Starting", "WaitingForWorkspace", "WaitingForGateway", "HarnessMismatch", "AdapterUnavailable",
	"MessageSourceUnavailable", "NoWorkspace", "NoMessageSource", "Stopped", "BotInvalid", "Failed",
	"Unresponsive", "NotReady",
}

// setsAvailableAsNamed holds a writer that sets Available to STA-2 (the condition is optional, so a
// writer that sets none passes). While the process does not run, no writer can take a message.
func setsAvailableAsNamed(t *testing.T, r Readers) {
	bot := botOf("mira", 0, specOf(nil))
	for _, step := range []struct {
		generation int64
		running    bool
	}{{3, false}, {3, true}, {4, true}, {4, false}} {
		bot.Generation = step.generation
		status := r.Status.Status(context.Background(), bot, step.running)
		var available []metav1.Condition
		for _, c := range status.Conditions {
			if c.Type == v1alpha1.ConditionAvailable {
				available = append(available, c)
			}
		}
		if len(available) == 0 {
			continue
		}
		if len(available) != 1 {
			t.Fatalf("STA-2: the Available conditions are %v, not one", available)
		}
		c := available[0]
		if c.ObservedGeneration != step.generation {
			t.Fatalf("STA-2: Available's observedGeneration is %d, the generation run is %d", c.ObservedGeneration, step.generation)
		}
		switch {
		case c.Status == metav1.ConditionTrue && (!step.running || c.Reason != v1alpha1.ReasonAvailable):
			t.Fatalf("STA-2: with the process running %v, Available is True with reason %q, and it is True only while the process runs, with reason %s",
				step.running, c.Reason, v1alpha1.ReasonAvailable)
		case c.Status == metav1.ConditionFalse && !slices.Contains(availableFalseReasons, c.Reason):
			t.Fatalf("STA-2: Available is False with reason %q, which STA-2 does not name", c.Reason)
		case c.Status == metav1.ConditionFalse && step.running && c.Reason == "Stopped":
			t.Fatalf("STA-2: Available is False with reason Stopped while the process runs")
		case c.Status != metav1.ConditionTrue && c.Status != metav1.ConditionFalse:
			t.Fatalf("STA-2: Available is %s, True or False only", c.Status)
		}
	}
}
