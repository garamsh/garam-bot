package controller

import (
	"context"
	"testing"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/conformance/reader"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// managerReader is the Bot reconciler as interface 1's reader suite drives it, for the groups it meets:
// the secrets it reads for a tool, and the status it writes. It attaches no workspace, and adds no
// credential to a call, so it plugs neither Attacher nor ToolCredentials.
type managerReader struct{}

func (managerReader) Readers() reader.Readers {
	return reader.Readers{Secrets: managerReader{}, Status: managerReader{}}
}

// Resolve implements reader.SecretResolver through the manager's read of a secretRef's value, which
// reads the Secret of the Bot's namespace alone. The manager copies a value only where its Secret opts
// in for the tool's server and the Bot, so the adapter gives each Secret of the world that opt-in: what
// the case holds is the namespace the value is read from.
func (managerReader) Resolve(ctx context.Context, w reader.World, bot botv1.Bot, ref botv1.SecretKeyRef) ([]byte, bool) {
	const server = "https://tool.example/mcp"
	builder := fake.NewClientBuilder().WithScheme(scheme.Scheme)
	for _, s := range w.Secrets {
		data := map[string][]byte{}
		for key, value := range s.Data {
			data[key] = []byte(value)
		}
		builder = builder.WithObjects(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: s.Namespace, Name: s.Name, Annotations: map[string]string{
				AnnotationToolServer: server, AnnotationToolBots: bot.Name,
			}},
			Data: data,
		})
	}
	r := &BotReconciler{Tools: &Tools{Reader: builder.Build()}}
	held := bot.DeepCopy()
	held.Spec.Permissions.Secrets = append(held.Spec.Permissions.Secrets, ref)
	value, err := r.credentialOf(ctx, held, botv1.ToolPermission{Name: "resolved", Server: server, SecretRef: ref})
	return []byte(value), err == nil && value != ""
}

// Status implements reader.StatusWriter through the status the reconciler writes from the Pod of the
// Bot's runtime: its container ready while the process runs, and terminated otherwise.
func (managerReader) Status(_ context.Context, bot botv1.Bot, running bool) botv1.BotStatus {
	container := corev1.ContainerStatus{Name: botContainerName}
	if running {
		container.Ready = true
	} else {
		container.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: 1, Message: "Stopped: the process ended."}
	}
	held := bot.DeepCopy()
	setRunning(held, &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{container}}})
	return held.Status
}

// The manager passes the groups of interface 1's reader suite it meets.
func TestManager_PassesInterface1sReaderSuite(t *testing.T) {
	reader.Run(t, managerReader{}.Readers())
}
