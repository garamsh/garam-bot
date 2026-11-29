package controller

import (
	"context"
	"fmt"
	"strings"
	"sync"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/garamsh/garam-bot/operator/internal/ownaudience"
	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

const (
	toolCredentialsNS = "garam-tool-credentials"
	toolServer        = "https://tracker.example/mcp"
	toolCredential    = "tracker-credential-0123456789"
	toolBotName       = "mira"
	toolBotRole       = "Game Lead"
	trackerRef        = "tracker/token"
	docsTool          = "docs"
	wikiTool          = "wiki"
	trackerTool       = "tracker"
	garamTool         = "garam-tool"
	// toolIssuer is the API server's ServiceAccount issuer, and toolAPIAudience another audience it
	// accepts.
	toolIssuer      = "https://issuer.example"
	toolAPIAudience = "api"
)

// The kinds of the tool writes a recordingClient records.
const (
	writeSecret  = "Secret"
	writeCatalog = "catalog"
)

// toolsNamespace creates the tool credentials' namespace once.
func toolsNamespace() {
	GinkgoHelper()
	err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: toolCredentialsNS}})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
}

// withTools gives r the tool credentials' namespace, its writes recorded in written.
func withTools(r *BotReconciler, written *toolWrites) *BotReconciler {
	toolsNamespace()
	r.Tools = &Tools{
		Namespace: toolCredentialsNS, Reader: k8sClient,
		Audiences: ownaudience.Of(botWorkspaceAud, botConnectorAudien, []string{toolAPIAudience}),
		Issuer:    func(context.Context) (string, error) { return toolIssuer, nil },
	}
	r.Client = recordingClient{Client: r.Client, written: written}
	return r
}

// toolWrite is one write of a tool Secret or catalog: its kind and the tools it names.
type toolWrite struct {
	kind  string
	tools []string
}

type toolWrites struct {
	mu  sync.Mutex
	all []toolWrite
	// fail, where set, fails every write of a tool Secret.
	fail bool
}

func (w *toolWrites) take() []toolWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	taken := w.all
	w.all = nil
	return taken
}

// recordingClient records each write in the tool credentials' namespace, as the tools it names.
type recordingClient struct {
	client.Client
	written *toolWrites
}

func (c recordingClient) Create(ctx context.Context, object client.Object, options ...client.CreateOption) error {
	if err := c.record(object); err != nil {
		return err
	}
	return c.Client.Create(ctx, object, options...)
}

func (c recordingClient) Update(ctx context.Context, object client.Object, options ...client.UpdateOption) error {
	if err := c.record(object); err != nil {
		return err
	}
	return c.Client.Update(ctx, object, options...)
}

func (c recordingClient) Delete(ctx context.Context, object client.Object, options ...client.DeleteOption) error {
	if object.GetNamespace() == toolCredentialsNS {
		c.written.mu.Lock()
		c.written.all = append(c.written.all, toolWrite{kind: fmt.Sprintf("delete %T", object), tools: []string{object.GetName()}})
		c.written.mu.Unlock()
	}
	return c.Client.Delete(ctx, object, options...)
}

func (c recordingClient) record(object client.Object) error {
	if object.GetNamespace() != toolCredentialsNS {
		return nil
	}
	c.written.mu.Lock()
	defer c.written.mu.Unlock()
	switch o := object.(type) {
	case *corev1.Secret:
		if c.written.fail {
			return apierrors.NewServiceUnavailable("the API server is away")
		}
		held, credentials, err := toolsecret.Decode(o.Data)
		Expect(err).NotTo(HaveOccurred())
		var names []string
		for _, tool := range held.Tools {
			if _, ok := credentials[tool.Name]; tool.Mode != toolsecret.ModeSecretRef || ok {
				names = append(names, tool.Name)
			}
		}
		c.written.all = append(c.written.all, toolWrite{kind: writeSecret, tools: names})
	case *corev1.ConfigMap:
		catalog, err := toolcatalog.Decode(o.Data)
		Expect(err).NotTo(HaveOccurred())
		var names []string
		for _, tool := range catalog.Tools {
			names = append(names, tool.Name)
		}
		c.written.all = append(c.written.all, toolWrite{kind: writeCatalog, tools: names})
	}
	return nil
}

// federatedTool is a federated tool of name, issued for audience.
func federatedTool(name, audience string) botv1.ToolPermission {
	return botv1.ToolPermission{Name: name, Server: "https://" + name + ".example/mcp", Federated: &botv1.FederatedCredential{
		TokenURL: "https://sts.example/token", Audience: audience,
	}}
}

// secretRefTool is a secretRef tool of name, its credential under ref.
func secretRefTool(name string, ref botv1.SecretKeyRef) botv1.ToolPermission {
	return botv1.ToolPermission{Name: name, Server: toolServer, SecretRef: ref}
}

// createToolBot creates the cluster-owned Bot name in namespace, declaring tools and listing secrets.
func createToolBot(namespace, name string, secrets []botv1.SecretKeyRef, tools ...botv1.ToolPermission) *botv1.Bot {
	GinkgoHelper()
	bot := &botv1.Bot{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: botv1.BotSpec{
			Persona:     botv1.Persona{Role: toolBotRole},
			Agent:       botv1.Agent{Harness: "claude-code"},
			Permissions: botv1.Permissions{Tools: tools, Secrets: secrets},
		},
	}
	Expect(k8sClient.Create(ctx, bot)).To(Succeed())
	return bot
}

// createToolSecret creates the Secret name in namespace, holding the credential under "token" and
// opted in to server and bots where they are not empty.
func createToolSecret(namespace, name, server, bots string) {
	GinkgoHelper()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: map[string]string{}},
		Data:       map[string][]byte{"token": []byte(" " + toolCredential + "\n")},
	}
	if server != "" {
		secret.Annotations[AnnotationToolServer] = server
	}
	if bots != "" {
		secret.Annotations[AnnotationToolBots] = bots
	}
	Expect(k8sClient.Create(ctx, secret)).To(Succeed())
}

// toolsOfBot are the tool Secret and the tool catalog of bot, as they are.
func toolsOfBot(bot *botv1.Bot) (toolsecret.Bot, map[string]string, toolcatalog.Catalog, *corev1.Secret, *corev1.ConfigMap) {
	GinkgoHelper()
	secret := getIn(toolCredentialsNS, toolsecret.Name(string(bot.UID)), &corev1.Secret{})
	held, credentials, err := toolsecret.Decode(secret.Data)
	Expect(err).NotTo(HaveOccurred())
	catalogMap := getIn(toolCredentialsNS, toolcatalog.Name(string(bot.UID)), &corev1.ConfigMap{})
	catalog, err := toolcatalog.Decode(catalogMap.Data)
	Expect(err).NotTo(HaveOccurred())
	return held, credentials, catalog, secret, catalogMap
}

// expectNoCatalogAhead fails where a catalog write names a tool the Secret last written does not hold.
func expectNoCatalogAhead(writes []toolWrite, before []string) {
	GinkgoHelper()
	held := before
	for _, write := range writes {
		switch write.kind {
		case writeSecret:
			held = write.tools
		case writeCatalog:
			for _, tool := range write.tools {
				Expect(held).To(ContainElement(tool), "a catalog names %q before the Secret holds it", tool)
			}
		}
	}
}

var _ = Describe("Bot tools", func() {
	BeforeEach(func() { publishTrust(botTrustBundle) })

	It("copies a Bot's tools into its tool Secret and catalog, a secretRef credential only where its Secret opts in", func() {
		namespace := newBotNamespace(botRelease, nil)
		createToolSecret(namespace, trackerTool, toolServer, "mira, kai")
		createToolSecret(namespace, "wrong-server", "https://other.example/mcp", toolBotName)
		createToolSecret(namespace, "wrong-bot", toolServer, "kai")
		createToolSecret(namespace, "no-opt-in", "", "")
		bot := createToolBot(namespace, toolBotName,
			[]botv1.SecretKeyRef{trackerRef, "wrong-server/token", "wrong-bot/token", "no-opt-in/token", "absent/token"},
			federatedTool(docsTool, "https://docs.example"),
			secretRefTool(trackerTool, trackerRef),
			secretRefTool("wrong-server", "wrong-server/token"),
			secretRefTool("wrong-bot", "wrong-bot/token"),
			secretRefTool("no-opt-in", "no-opt-in/token"),
			secretRefTool("absent", "absent/token"),
			botv1.ToolPermission{Name: garamTool, Server: "https://garam.example/mcp"},
		)
		r := withTools(newBotReconciler(), &toolWrites{})
		reconcileBot(r, bot)

		held, credentials, catalog, secret, catalogMap := toolsOfBot(bot)
		Expect(held.Namespace).To(Equal(namespace))
		Expect(held.Name).To(Equal(toolBotName))
		Expect(held.UID).To(Equal(string(bot.UID)))
		Expect(held.Tools).To(HaveLen(7))
		modes := map[string]string{}
		for _, tool := range held.Tools {
			modes[tool.Name] = tool.Mode
		}
		Expect(modes).To(Equal(map[string]string{
			docsTool: toolsecret.ModeFederated, trackerTool: toolsecret.ModeSecretRef,
			"wrong-server": toolsecret.ModeSecretRef, "wrong-bot": toolsecret.ModeSecretRef,
			"no-opt-in": toolsecret.ModeSecretRef,
			"absent":    toolsecret.ModeSecretRef, garamTool: toolsecret.ModeGaram,
		}))
		Expect(credentials).To(Equal(map[string]string{trackerTool: toolCredential}))
		Expect(secret.Data).To(HaveKeyWithValue("credential-tracker", []byte(toolCredential)), "the credential is copied trimmed")
		Expect(catalog.Tools).To(Equal([]toolcatalog.Tool{
			{Name: docsTool, Mode: toolcatalog.ModeFederated, Audience: "https://docs.example"},
			{Name: trackerTool, Mode: toolcatalog.ModeSecretRef},
		}))
		Expect(secret.Labels).To(Equal(toolsecret.Labels(held)))
		Expect(secret.Type).To(Equal(corev1.SecretTypeOpaque))
		Expect(catalogMap.Labels).To(HaveKeyWithValue(toolsecret.LabelBotUID, string(bot.UID)))
		Expect(catalogMap.Labels).NotTo(HaveKey(toolsecret.LabelToolSecret))
		Expect(secret.OwnerReferences).To(BeEmpty())
		Expect(catalogMap.OwnerReferences).To(BeEmpty())
	})

	It("gives a Bot that declares no tool a tool Secret and a catalog of none, and asks to be reconciled again", func() {
		namespace := newBotNamespace(botRelease, nil)
		bot := createToolBot(namespace, toolBotName, nil)
		r := withTools(newBotReconciler(), &toolWrites{})
		result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(bot)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(toolRefresh))

		held, credentials, catalog, _, _ := toolsOfBot(bot)
		Expect(held.Tools).To(BeEmpty())
		Expect(credentials).To(BeEmpty())
		Expect(catalog.Tools).To(BeEmpty())

		result, err = newBotReconciler().Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(bot)})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero(), "without Tools nothing is refreshed")
	})

	It("never lists a tool in the catalog that the Secret does not hold, as a tool comes and goes", func() {
		namespace := newBotNamespace(botRelease, nil)
		createToolSecret(namespace, trackerTool, toolServer, toolBotName)
		bot := createToolBot(namespace, toolBotName, []botv1.SecretKeyRef{trackerRef},
			federatedTool(docsTool, "https://docs.example"), secretRefTool(trackerTool, trackerRef))
		written := &toolWrites{}
		r := withTools(newBotReconciler(), written)
		reconcileBot(r, bot)
		first := written.take()
		Expect(first).To(Equal([]toolWrite{
			{kind: writeSecret, tools: []string{docsTool, trackerTool}},
			{kind: writeCatalog, tools: []string{docsTool, trackerTool}},
		}))

		// docs leaves and wiki comes: the catalog drops docs before the Secret does, and lists wiki only
		// once the Secret holds it.
		live := getIn(namespace, toolBotName, &botv1.Bot{})
		live.Spec.Permissions.Tools = []botv1.ToolPermission{
			secretRefTool(trackerTool, trackerRef), federatedTool(wikiTool, "https://wiki.example"),
		}
		Expect(k8sClient.Update(ctx, live)).To(Succeed())
		reconcileBot(r, live)
		second := written.take()
		Expect(second).To(Equal([]toolWrite{
			{kind: writeCatalog, tools: []string{trackerTool}},
			{kind: writeSecret, tools: []string{trackerTool, wikiTool}},
			{kind: writeCatalog, tools: []string{trackerTool, wikiTool}},
		}))
		expectNoCatalogAhead(second, []string{docsTool, trackerTool})

		// The tracker's Secret stops opting in: the catalog drops it before the Secret loses its credential.
		opted := getIn(namespace, trackerTool, &corev1.Secret{})
		opted.Annotations[AnnotationToolBots] = "kai"
		Expect(k8sClient.Update(ctx, opted)).To(Succeed())
		reconcileBot(r, live)
		third := written.take()
		Expect(third).To(Equal([]toolWrite{
			{kind: writeCatalog, tools: []string{wikiTool}},
			{kind: writeSecret, tools: []string{wikiTool}},
		}))
		expectNoCatalogAhead(third, []string{trackerTool, wikiTool})
		_, credentials, _, _, _ := toolsOfBot(bot)
		Expect(credentials).To(BeEmpty())
	})

	It("writes nothing when it copies the same Bot's tools twice", func() {
		namespace := newBotNamespace(botRelease, nil)
		createToolSecret(namespace, trackerTool, toolServer, toolBotName)
		bot := createToolBot(namespace, toolBotName, []botv1.SecretKeyRef{trackerRef},
			federatedTool(docsTool, "https://docs.example"), secretRefTool(trackerTool, trackerRef))
		written := &toolWrites{}
		r := withTools(newBotReconciler(), written)
		reconcileBot(r, bot)
		_, _, _, secret, catalog := toolsOfBot(bot)
		written.take()

		reconcileBot(r, bot)
		Expect(written.take()).To(BeEmpty())
		_, _, _, again, catalogAgain := toolsOfBot(bot)
		Expect(again.ResourceVersion).To(Equal(secret.ResourceVersion))
		Expect(catalogAgain.ResourceVersion).To(Equal(catalog.ResourceVersion))
	})

	It("copies no tool of a Bot in a namespace not claimed for its release", func() {
		namespace := newBotNamespace("other/release", nil)
		bot := createToolBot(namespace, toolBotName, nil, federatedTool(docsTool, "https://docs.example"))
		reconcileBot(withTools(newBotReconciler(), &toolWrites{}), bot)
		Expect(absentIn(toolCredentialsNS, toolsecret.Name(string(bot.UID)), &corev1.Secret{})).To(BeTrue())
		Expect(absentIn(toolCredentialsNS, toolcatalog.Name(string(bot.UID)), &corev1.ConfigMap{})).To(BeTrue())
	})

	It("removes a Bot's tools, its catalog first, once its namespace is no longer claimed for its release", func() {
		namespace := newBotNamespace(botRelease, nil)
		bot := createToolBot(namespace, toolBotName, nil, federatedTool(docsTool, "https://docs.example"))
		written := &toolWrites{}
		r := withTools(newBotReconciler(), written)
		reconcileBot(r, bot)
		Expect(absentIn(toolCredentialsNS, toolsecret.Name(string(bot.UID)), &corev1.Secret{})).To(BeFalse(),
			"control: the claimed Bot's tools are copied")
		written.take()

		claimNamespace(namespace, "other/release")
		reconcileBot(r, bot)
		Expect(absentIn(toolCredentialsNS, toolsecret.Name(string(bot.UID)), &corev1.Secret{})).To(BeTrue())
		Expect(absentIn(toolCredentialsNS, toolcatalog.Name(string(bot.UID)), &corev1.ConfigMap{})).To(BeTrue())
		name := []string{toolsecret.Name(string(bot.UID))}
		Expect(written.take()).To(Equal([]toolWrite{
			{kind: "delete *v1.ConfigMap", tools: name}, {kind: "delete *v1.Secret", tools: name},
		}))
		reconcileBot(r, bot) // nothing left to remove is no failure
	})

	It("reads no credential of a secretRef the Bot does not list in permissions.secrets", func() {
		// The Bot CRD refuses such a Bot, so this is the copy's own check, read against an in-memory Bot.
		namespace := newBotNamespace(botRelease, nil)
		createToolSecret(namespace, trackerTool, toolServer, toolBotName)
		r := withTools(newBotReconciler(), &toolWrites{})
		bot := &botv1.Bot{ObjectMeta: metav1.ObjectMeta{Name: toolBotName, Namespace: namespace}}
		tool := secretRefTool(trackerTool, trackerRef)
		Expect(r.credentialOf(ctx, bot, tool)).To(BeEmpty())

		bot.Spec.Permissions.Secrets = []botv1.SecretKeyRef{trackerRef}
		Expect(r.credentialOf(ctx, bot, tool)).To(Equal(toolCredential), "control: listed, it is read")
	})

	It("logs no credential, and puts none in an error, where its write fails", func() {
		namespace := newBotNamespace(botRelease, nil)
		createToolSecret(namespace, trackerTool, toolServer, toolBotName)
		bot := createToolBot(namespace, toolBotName, []botv1.SecretKeyRef{trackerRef},
			secretRefTool(trackerTool, trackerRef))
		logged := &recordingSink{}
		logCtx := logf.IntoContext(ctx, logr.New(logged))
		r := withTools(newBotReconciler(), &toolWrites{fail: true})
		_, err := r.Reconcile(logCtx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(bot)})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(toolCredential))

		r = withTools(newBotReconciler(), &toolWrites{})
		_, err = r.Reconcile(logCtx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(bot)})
		Expect(err).NotTo(HaveOccurred())
		Expect(logged.text()).NotTo(ContainSubstring(toolCredential))
	})
})

// recordingSink records every log line whole: its message, its values and its error.
type recordingSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *recordingSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.lines, "\n")
}

func (s *recordingSink) Init(logr.RuntimeInfo) {}
func (s *recordingSink) Enabled(int) bool      { return true }
func (s *recordingSink) Error(err error, message string, values ...any) {
	s.add(fmt.Sprint(err, message, fmt.Sprint(values...)))
}
func (s *recordingSink) Info(_ int, message string, values ...any) {
	s.add(fmt.Sprint(message, fmt.Sprint(values...)))
}
func (s *recordingSink) WithValues(values ...any) logr.LogSink {
	s.add(fmt.Sprint(values...))
	return s
}
func (s *recordingSink) WithName(string) logr.LogSink { return s }
func (s *recordingSink) add(line string) {
	s.mu.Lock()
	s.lines = append(s.lines, line)
	s.mu.Unlock()
}
