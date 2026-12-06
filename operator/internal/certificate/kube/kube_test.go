package kube_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/garamsh/garam-bot/operator/internal/certificate/kube"
)

const (
	system = "system"
	bundle = "trust"
)

func store(clientset *fake.Clientset) kube.TrustStore {
	return kube.TrustStore{Kube: clientset, Namespace: system, Name: bundle, Key: "ca.crt"}
}

func TestTrustStore_WritesTheBundleUnderItsKeyAndKeepsTheOthers(t *testing.T) {
	clientset := fake.NewSimpleClientset(&corev1.ConfigMap{
		Namespace: system, Name: bundle, Data: map[string]string{"other": "kept"},
	})

	require.NoError(t, store(clientset).Publish(context.Background(), []byte("bundle")))

	held, err := clientset.CoreV1().ConfigMaps(system).Get(context.Background(), bundle, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ca.crt": "bundle", "other": "kept"}, held.Data)
}

func TestTrustStore_CreatesNoConfigMap(t *testing.T) {
	err := store(fake.NewSimpleClientset()).Publish(context.Background(), []byte("bundle"))

	assert.True(t, apierrors.IsNotFound(err), "%v", err)
}

func TestTrustStore_RefusesToWriteOverAnotherWriter(t *testing.T) {
	clientset := fake.NewSimpleClientset(&corev1.ConfigMap{Namespace: system, Name: bundle})
	clientset.PrependReactor("update", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, bundle, nil)
	})

	err := store(clientset).Publish(context.Background(), []byte("bundle"))

	assert.ErrorIs(t, err, kube.ErrAnotherWriter)
}
