package controller

import (
	"context"
	"errors"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// subjectsVolume is the Pod spec's volume of subjects, or nil.
func subjectsVolume(spec corev1.PodSpec) *corev1.Volume {
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == toolSubjectVolume {
			return &spec.Volumes[i]
		}
	}
	return nil
}

var _ = Describe("Bot subjects", func() {
	BeforeEach(func() { publishTrust(botTrustBundle) })

	It("gives the Pod a subject for each federated tool of an audience no service of the place's own accepts, and says once of each other", func() {
		namespace := newBotNamespace(botRelease, nil)
		createToolSecret(namespace, trackerTool, toolServer, toolBotName)
		bot := createToolBot(namespace, toolBotName, []botv1.SecretKeyRef{trackerRef},
			federatedTool(docsTool, "https://docs.example"),
			federatedTool(wikiTool, "https://wiki.example"),
			federatedTool("proxy", "garam-tool-proxy"),
			federatedTool("workspace", botWorkspaceAud),
			federatedTool("issuer", toolIssuer),
			federatedTool("api", toolAPIAudience),
			secretRefTool(trackerTool, trackerRef),
		)
		r := withTools(newBotReconciler(), &toolWrites{})
		logged := &countingSink{}
		logCtx := logf.IntoContext(ctx, logr.New(logged))

		for range 2 {
			_, err := r.Reconcile(logCtx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(bot)})
			Expect(err).NotTo(HaveOccurred())
		}

		spec := getIn(namespace, toolBotName, &appsv1.StatefulSet{}).Spec.Template.Spec
		Expect(subjectsVolume(spec)).To(Equal(&corev1.Volume{Name: "tool-subjects", VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Audience: "https://docs.example", ExpirationSeconds: ptr.To[int64](600), Path: docsTool,
				}},
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Audience: "https://wiki.example", ExpirationSeconds: ptr.To[int64](600), Path: wikiTool,
				}},
			}, DefaultMode: ptr.To[int32](0o440)},
		}}), "no subject of an audience of the place's own, nor for a secretRef tool")
		runtime := spec.Containers[0]
		Expect(runtime.Args).To(ContainElements("--tool-subject-dir", "/var/run/secrets/garam-tools"))
		Expect(runtime.VolumeMounts).To(ContainElement(corev1.VolumeMount{
			Name: "tool-subjects", MountPath: "/var/run/secrets/garam-tools", ReadOnly: true,
		}))
		Expect(logged.count("a service of the place's own accepts its audience")).To(Equal(4),
			"each of the four refused tools is said once over two passes: %v", logged.lines)
	})

	It("gives no subject where the proxy is off, where the manager has no connector, or where the Bot declares no federated tool", func() {
		namespace := newBotNamespace(botRelease, nil)
		federated := createToolBot(namespace, toolBotName, nil, federatedTool(docsTool, "https://docs.example"))

		reconcileBot(newBotReconciler(), federated)
		spec := getIn(namespace, toolBotName, &appsv1.StatefulSet{}).Spec.Template.Spec
		Expect(subjectsVolume(spec)).To(BeNil(), "no proxy, no subject")
		Expect(spec.Containers[0].Args).NotTo(ContainElement("--tool-subject-dir"))

		r := withTools(newBotReconciler(), &toolWrites{})
		r.ConnectorURL = ""
		reconcileBot(r, federated)
		spec = getIn(namespace, toolBotName, &appsv1.StatefulSet{}).Spec.Template.Spec
		Expect(subjectsVolume(spec)).To(BeNil(), "no connector, no subject")
		Expect(spec.Containers[0].Args).NotTo(ContainElement("--tool-subject-dir"))

		// Control: the same Bot with the proxy and the connector is given its subject.
		reconcileBot(withTools(newBotReconciler(), &toolWrites{}), federated)
		spec = getIn(namespace, toolBotName, &appsv1.StatefulSet{}).Spec.Template.Spec
		Expect(subjectsVolume(spec)).NotTo(BeNil())

		plain := createToolBot(namespace, "kai", nil, botv1.ToolPermission{Name: garamTool, Server: "https://garam.example/mcp"})
		unread := withTools(newBotReconciler(), &toolWrites{})
		unread.Tools.Issuer = func(context.Context) (string, error) { return "", errors.New("the API server is away") }
		reconcileBot(unread, plain)
		spec = getIn(namespace, "kai", &appsv1.StatefulSet{}).Spec.Template.Spec
		Expect(subjectsVolume(spec)).To(BeNil())
		Expect(spec.Containers[0].Args).NotTo(ContainElement("--tool-subject-dir"))
	})

	It("builds no Pod while it cannot read the API server's issuer for a Bot of a federated tool, and reads it once", func() {
		namespace := newBotNamespace(botRelease, nil)
		bot := createToolBot(namespace, toolBotName, nil, federatedTool(docsTool, "https://docs.example"))
		r := withTools(newBotReconciler(), &toolWrites{})
		reads := 0
		r.Tools.Issuer = func(context.Context) (string, error) {
			reads++
			if reads == 1 {
				return "", errors.New("the API server is away")
			}
			return toolIssuer, nil
		}

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(bot)})
		Expect(err).To(MatchError(ContainSubstring("read the API server's issuer")))
		Expect(absentIn(namespace, toolBotName, &appsv1.StatefulSet{})).To(BeTrue())

		reconcileBot(r, bot)
		reconcileBot(r, bot)
		Expect(subjectsVolume(getIn(namespace, toolBotName, &appsv1.StatefulSet{}).Spec.Template.Spec)).NotTo(BeNil())
		Expect(reads).To(Equal(2), "the issuer is held once read")
	})
})
