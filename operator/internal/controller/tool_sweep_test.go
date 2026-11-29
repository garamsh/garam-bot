package controller

import (
	"context"
	"time"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

var _ = Describe("Tool sweep", func() {
	var (
		now     time.Time
		written *toolWrites
		sweep   *ToolSweep
	)
	BeforeEach(func() {
		publishTrust(botTrustBundle)
		toolsNamespace()
		now = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
		written = &toolWrites{}
		sweep = &ToolSweep{
			Namespace: toolCredentialsNS, Reader: k8sClient,
			Writer: recordingClient{Client: k8sClient, written: written}, Now: func() time.Time { return now },
		}
	})

	// copied is a Bot of namespace whose tools are copied.
	copied := func(namespace, name string) *botv1.Bot {
		GinkgoHelper()
		bot := createToolBot(namespace, name, nil, federatedTool(docsTool, "https://docs.example"))
		reconcileBot(withTools(newBotReconciler(), &toolWrites{}), bot)
		return bot
	}
	present := func(bot *botv1.Bot) []bool {
		return []bool{
			!absentIn(toolCredentialsNS, toolsecret.Name(string(bot.UID)), &corev1.Secret{}),
			!absentIn(toolCredentialsNS, toolcatalog.Name(string(bot.UID)), &corev1.ConfigMap{}),
		}
	}

	It("deletes a removed Bot's catalog and then its Secret once the grace has passed since it was first found gone", func() {
		namespace := newBotNamespace(botRelease, nil)
		gone, kept := copied(namespace, toolBotName), copied(namespace, "kai")
		Expect(k8sClient.Delete(ctx, gone)).To(Succeed())

		Expect(sweep.Sweep(ctx)).To(Succeed())
		now = now.Add(toolSweepGrace - time.Second)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(gone)).To(Equal([]bool{true, true}), "within the grace nothing is deleted")

		now = now.Add(time.Second)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(gone)).To(Equal([]bool{false, false}))
		Expect(present(kept)).To(Equal([]bool{true, true}))
		var deleted []toolWrite
		for _, write := range written.take() {
			if write.tools[0] == toolsecret.Name(string(gone.UID)) {
				deleted = append(deleted, write)
			}
		}
		name := []string{toolsecret.Name(string(gone.UID))}
		Expect(deleted).To(Equal([]toolWrite{{kind: "delete *v1.ConfigMap", tools: name}, {kind: "delete *v1.Secret", tools: name}}))

		Expect(sweep.Sweep(ctx)).To(Succeed(), "a sweep after the delete finds nothing to do")
	})

	It("finds a Bot gone where another of its name stands, of another UID", func() {
		namespace := newBotNamespace(botRelease, nil)
		first := copied(namespace, toolBotName)
		Expect(k8sClient.Delete(ctx, first)).To(Succeed())
		second := copied(namespace, toolBotName)

		Expect(sweep.Sweep(ctx)).To(Succeed())
		now = now.Add(toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(first)).To(Equal([]bool{false, false}))
		Expect(present(second)).To(Equal([]bool{true, true}))
	})

	It("starts the grace again where the Bot is found live in between, or by a sweep started anew", func() {
		namespace := newBotNamespace(botRelease, nil)
		bot := copied(namespace, toolBotName)
		Expect(k8sClient.Delete(ctx, bot)).To(Succeed())
		Expect(sweep.Sweep(ctx)).To(Succeed())

		// A restarted manager holds no finding, so its grace starts at its own first finding.
		sweep = &ToolSweep{Namespace: toolCredentialsNS, Reader: k8sClient, Writer: k8sClient, Now: sweep.Now}
		now = now.Add(toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(bot)).To(Equal([]bool{true, true}))
		now = now.Add(toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(bot)).To(Equal([]bool{false, false}))
	})

	It("forgets a finding once the Bot reads live again", func() {
		namespace := newBotNamespace(botRelease, nil)
		bot := copied(namespace, toolBotName)
		// The Bot reads gone through a reader that answers it so once.
		reader := &goneOnce{Reader: k8sClient, name: toolBotName}
		sweep.Reader = reader
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(reader.answered).To(BeTrue())
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(k8sClient.Delete(ctx, bot)).To(Succeed())
		now = now.Add(toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(bot)).To(Equal([]bool{true, true}), "the grace starts at the finding after the live read")
	})

	It("leaves alone a Secret whose Bot's namespace is not watched, and one whose Bot cannot be read", func() {
		namespace := newBotNamespace(botRelease, nil)
		unwatched, unread := copied(namespace, toolBotName), copied(namespace, "kai")
		Expect(k8sClient.Delete(ctx, unwatched)).To(Succeed())
		Expect(k8sClient.Delete(ctx, unread)).To(Succeed())
		sweep.Watched = map[string]bool{"elsewhere": true}
		Expect(sweep.Sweep(ctx)).To(Succeed())
		now = now.Add(2 * toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(unwatched)).To(Equal([]bool{true, true}))

		sweep.Watched = nil
		sweep.Reader = &refusing{Reader: k8sClient}
		Expect(sweep.Sweep(ctx)).To(Succeed())
		now = now.Add(2 * toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(unread)).To(Equal([]bool{true, true}))
	})

	It("sweeps the other removed Bots where one's delete fails, and returns that failure", func() {
		namespace := newBotNamespace(botRelease, nil)
		stuck, freed := copied(namespace, toolBotName), copied(namespace, "kai")
		Expect(k8sClient.Delete(ctx, stuck)).To(Succeed())
		Expect(k8sClient.Delete(ctx, freed)).To(Succeed())
		sweep.Writer = &refusingDelete{Writer: k8sClient, name: toolcatalog.Name(string(stuck.UID))}

		Expect(sweep.Sweep(ctx)).To(Succeed())
		now = now.Add(toolSweepGrace)
		err := sweep.Sweep(ctx)
		Expect(err).To(MatchError(ContainSubstring(toolcatalog.Name(string(stuck.UID)))))
		Expect(present(freed)).To(Equal([]bool{false, false}), "the other removed Bot is swept in the same pass")
		Expect(present(stuck)).To(Equal([]bool{true, true}))

		sweep.Writer = k8sClient
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(stuck)).To(Equal([]bool{false, false}), "the finding stands, so the next pass deletes it")
	})

	It("deletes no live Bot's tools on the word of an object not of its naming", func() {
		namespace := newBotNamespace(botRelease, nil)
		live := copied(namespace, toolBotName)
		// An object of another name, labelled as the live Bot's tools but naming a Bot that is gone.
		other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
			Name: "unrelated-" + string(live.UID), Namespace: toolCredentialsNS,
			Labels: map[string]string{
				toolsecret.LabelBotUID: string(live.UID), toolsecret.LabelBotNamespace: "nowhere",
				toolsecret.LabelBotName: toolBotName,
			},
		}}
		Expect(k8sClient.Create(ctx, other)).To(Succeed())
		Expect(sweep.Sweep(ctx)).To(Succeed())
		now = now.Add(2 * toolSweepGrace)
		Expect(sweep.Sweep(ctx)).To(Succeed())
		Expect(present(live)).To(Equal([]bool{true, true}))
		Expect(absentIn(toolCredentialsNS, other.Name, &corev1.ConfigMap{})).To(BeFalse())
	})
})

// goneOnce answers the Bot name NotFound at its first read, and reads through after.
type goneOnce struct {
	client.Reader
	name     string
	answered bool
}

func (g *goneOnce) Get(ctx context.Context, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
	if _, ok := object.(*metav1.PartialObjectMetadata); ok && key.Name == g.name && !g.answered {
		g.answered = true
		return apierrors.NewNotFound(botv1.GroupVersion.WithResource("bots").GroupResource(), key.Name)
	}
	return g.Reader.Get(ctx, key, object, options...)
}

// refusing answers every read of a Bot Forbidden.
type refusing struct{ client.Reader }

func (r *refusing) Get(ctx context.Context, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
	if _, ok := object.(*metav1.PartialObjectMetadata); ok {
		return apierrors.NewForbidden(botv1.GroupVersion.WithResource("bots").GroupResource(), key.Name, nil)
	}
	return r.Reader.Get(ctx, key, object, options...)
}

// refusingDelete refuses every delete of the object name, and writes through the others.
type refusingDelete struct {
	client.Writer
	name string
}

func (r *refusingDelete) Delete(ctx context.Context, object client.Object, options ...client.DeleteOption) error {
	if object.GetName() == r.name {
		return apierrors.NewServiceUnavailable("an admission webhook is away")
	}
	return r.Writer.Delete(ctx, object, options...)
}
