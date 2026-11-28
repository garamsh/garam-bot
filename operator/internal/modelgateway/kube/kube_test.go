package kube_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/garamsh/garam-bot/operator/internal/modelgateway"
	"github.com/garamsh/garam-bot/operator/internal/modelgateway/kube"
)

const (
	namespace = "garam-system"
	name      = "signing"
	get       = "get"
	update    = "update"
)

// secrets are the Secrets the fake's tracker and reactors are given.
var (
	secrets      = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	secretsGroup = secrets.GroupResource()
)

func keys(client *fake.Clientset) kube.SigningKeys {
	return kube.SigningKeys{Kube: client, Namespace: namespace, Name: name}
}

func secretOf(t *testing.T, key any) *corev1.Secret {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return &corev1.Secret{
		Namespace: namespace, Name: name,
		Data: map[string][]byte{kube.SigningKeyData: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})},
	}
}

// empty is the Secret the chart creates, holding no key.
func empty() *corev1.Secret {
	return &corev1.Secret{Namespace: namespace, Name: name, Type: corev1.SecretTypeOpaque}
}

// verbs are the verbs of the actions client took.
func verbs(client *fake.Clientset) []string {
	verbs := make([]string, 0, len(client.Actions()))
	for _, action := range client.Actions() {
		verbs = append(verbs, action.GetVerb())
	}
	return verbs
}

func TestLoad_WritesAKeyIntoTheEmptySecretOnceAndEveryLaterLoadReadsIt(t *testing.T) {
	client := fake.NewClientset(empty())
	first, err := keys(client).Load(context.Background())
	require.NoError(t, err)
	held, err := client.CoreV1().Secrets(namespace).Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotEmpty(t, held.Data[kube.SigningKeyData], "the first load writes no key into the Secret")
	again, err := keys(client).Load(context.Background())
	require.NoError(t, err)
	assert.True(t, first.Equal(again), "a later load, as a restart or another replica makes, reads another key")
	assert.Subset(t, []string{get, update}, verbs(client), "the gateway takes another verb than get and update")
}

func TestLoad_RefusesASecretThatDoesNotExistAndCreatesNone(t *testing.T) {
	client := fake.NewClientset()
	_, err := keys(client).Load(context.Background())
	require.Error(t, err)
	assert.Equal(t, []string{get}, verbs(client), "the gateway creates the Secret the chart did not")
}

func TestLoad_TakesTheKeyAnotherReplicaWroteFirst(t *testing.T) {
	theirs, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	client := fake.NewClientset(empty())
	// Another replica writes the Secret between this one's read and its write.
	client.PrependReactor(update, secrets.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		require.NoError(t, client.Tracker().Update(secrets,
			secretOf(t, theirs), namespace))
		return true, nil, apierrors.NewConflict(secretsGroup, name, errors.New("changed"))
	})
	loaded, err := keys(client).Load(context.Background())
	require.NoError(t, err)
	assert.True(t, theirs.Equal(loaded), "the replica that lost the write signs with a key of its own")
}

func TestLoad_RefusesASecretThatHoldsNoP256Key(t *testing.T) {
	other, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)
	garbage := secretOf(t, other)
	garbage.Data[kube.SigningKeyData] = []byte("not a key")
	for name, secret := range map[string]*corev1.Secret{"no PEM": garbage, "P-384": secretOf(t, other)} {
		t.Run(name, func(t *testing.T) {
			_, err := keys(fake.NewClientset(secret)).Load(context.Background())
			assert.Error(t, err)
		})
	}
	own, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	loaded, err := keys(fake.NewClientset(secretOf(t, own))).Load(context.Background())
	require.NoError(t, err, "control: a P-256 key is taken")
	assert.True(t, own.Equal(loaded))
}

const servingName = "serving"

func serving(client *fake.Clientset) kube.ServingSecret {
	return kube.ServingSecret{Kube: client, Namespace: namespace, Name: servingName}
}

// emptyServing is the serving Secret the chart creates, with its labels.
func emptyServing(version string) *corev1.Secret {
	return &corev1.Secret{
		Namespace: namespace, Name: servingName, ResourceVersion: version, Type: corev1.SecretTypeOpaque,
		Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm"},
	}
}

func TestServingSecret_WritesTheStateItReadsBackAndKeepsTheSecretsLabels(t *testing.T) {
	client := fake.NewClientset(emptyServing(""))
	read, version, err := serving(client).Read(context.Background())
	require.NoError(t, err)
	assert.Empty(t, read.Current.Certificate, "the empty Secret holds no pair")

	published := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	state := modelgateway.ServingState{
		Current:       modelgateway.Pair{Certificate: []byte("current certificate"), Key: []byte("current key")},
		Next:          modelgateway.Pair{Certificate: []byte("next certificate"), Key: []byte("next key")},
		NextPublished: published,
		Previous:      []byte("previous certificate"),
	}
	require.NoError(t, serving(client).Write(context.Background(), state, version))
	again, _, err := serving(client).Read(context.Background())
	require.NoError(t, err)
	assert.Equal(t, state, again)
	held, err := client.CoreV1().Secrets(namespace).Get(context.Background(), servingName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Helm", held.Labels["app.kubernetes.io/managed-by"], "the write dropped the chart's labels")

	// A successor served: the state holds no successor, and the Secret none of its data.
	served := modelgateway.ServingState{Current: state.Next, Previous: state.Current.Certificate}
	require.NoError(t, serving(client).Write(context.Background(), served, version))
	again, _, err = serving(client).Read(context.Background())
	require.NoError(t, err)
	assert.Equal(t, served, again)
	assert.Subset(t, []string{get, update}, verbs(client), "the gateway takes another verb than get and update")
}

func TestServingSecret_RefusesAWriteOverAnotherReplicasWrite(t *testing.T) {
	client := fake.NewClientset(emptyServing("1"))
	_, version, err := serving(client).Read(context.Background())
	require.NoError(t, err)
	state := modelgateway.ServingState{Current: modelgateway.Pair{Certificate: []byte("c"), Key: []byte("k")}}

	require.NoError(t, client.Tracker().Update(secrets,
		emptyServing("2"), namespace))
	assert.ErrorIs(t, serving(client).Write(context.Background(), state, version), modelgateway.ErrServingChanged,
		"a write of a state read before another replica's write")

	client = fake.NewClientset(emptyServing("1"))
	client.PrependReactor(update, secrets.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(secretsGroup, servingName, errors.New("changed"))
	})
	assert.ErrorIs(t, serving(client).Write(context.Background(), state, version), modelgateway.ErrServingChanged,
		"a write the API server refuses as a conflict")

	client = fake.NewClientset(emptyServing("1"))
	require.NoError(t, serving(client).Write(context.Background(), state, version), "control: a write of the version read")
}

func TestServingSecret_RefusesASecretThatDoesNotExistAndCreatesNone(t *testing.T) {
	client := fake.NewClientset()
	_, _, err := serving(client).Read(context.Background())
	require.Error(t, err)
	err = serving(client).Write(context.Background(), modelgateway.ServingState{}, "")
	require.Error(t, err)
	assert.Equal(t, []string{get, get}, verbs(client), "the gateway creates the Secret the chart did not")
}

func TestPods_AnswersAPodsUIDAndServiceAccount(t *testing.T) {
	client := fake.NewClientset(&corev1.Pod{
		Namespace: namespace, Name: "garam-connector-0", UID: "pod-uid",
		Spec: corev1.PodSpec{ServiceAccountName: "garam-connector"},
	})
	pod, exists, err := kube.Pods{Kube: client}.Pod(context.Background(), namespace, "garam-connector-0")
	require.NoError(t, err)
	require.True(t, exists)
	assert.Equal(t, modelgateway.Pod{UID: "pod-uid", ServiceAccount: "garam-connector"}, pod)
	_, exists, err = kube.Pods{Kube: client}.Pod(context.Background(), namespace, "gone")
	require.NoError(t, err)
	assert.False(t, exists, "a Pod that is not")
}

func TestServingSecret_KeepsTheTimesAndTheGenerationItWrites(t *testing.T) {
	client := fake.NewClientset(emptyServing(""))
	_, version, err := serving(client).Read(context.Background())
	require.NoError(t, err)
	state := modelgateway.ServingState{
		Current:       modelgateway.Pair{Certificate: []byte("c"), Key: []byte("k")},
		Previous:      []byte("previous certificate"),
		PreviousUntil: time.Date(2026, 11, 29, 11, 10, 0, 0, time.UTC),
		Generation:    7,
	}
	require.NoError(t, serving(client).Write(context.Background(), state, version))
	again, _, err := serving(client).Read(context.Background())
	require.NoError(t, err)
	assert.Equal(t, state, again)
}

const (
	trustName = "trust"
	trustKey  = "ca.crt"
)

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

func trust(client *fake.Clientset) kube.TrustConfigMap {
	return kube.TrustConfigMap{Kube: client, Namespace: namespace, Name: trustName, Key: trustKey}
}

// emptyTrust is the trust ConfigMap the chart creates, with its labels.
func emptyTrust() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		Namespace: namespace, Name: trustName, Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm"},
	}
}

func TestTrustConfigMap_PublishesNoBundleOverOneOfALaterGeneration(t *testing.T) {
	client := fake.NewClientset(emptyTrust())
	bundle, generation, err := trust(client).Read(context.Background())
	require.NoError(t, err)
	assert.Empty(t, bundle, "the empty ConfigMap holds no bundle")
	assert.Zero(t, generation)

	require.NoError(t, trust(client).Publish(context.Background(), []byte("second"), 2))
	bundle, generation, err = trust(client).Read(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []byte("second"), bundle)
	assert.Equal(t, int64(2), generation)

	assert.ErrorIs(t, trust(client).Publish(context.Background(), []byte("first"), 1), modelgateway.ErrServingChanged,
		"a bundle of an earlier generation")
	require.NoError(t, trust(client).Publish(context.Background(), []byte("second, again"), 2),
		"control: a bundle of the same generation")
	bundle, _, err = trust(client).Read(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []byte("second, again"), bundle)
	held, err := client.CoreV1().ConfigMaps(namespace).Get(context.Background(), trustName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Helm", held.Labels["app.kubernetes.io/managed-by"], "the publish dropped the chart's labels")

	client.PrependReactor(update, configMaps.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(configMaps.GroupResource(), trustName, errors.New("changed"))
	})
	assert.ErrorIs(t, trust(client).Publish(context.Background(), []byte("third"), 3), modelgateway.ErrServingChanged,
		"a publish the API server refuses as a conflict")
	assert.Subset(t, []string{get, update}, verbs(client), "the gateway takes another verb than get and update")
}

func TestTrustConfigMap_RefusesAConfigMapThatDoesNotExistAndCreatesNone(t *testing.T) {
	client := fake.NewClientset()
	_, _, err := trust(client).Read(context.Background())
	require.Error(t, err)
	require.Error(t, trust(client).Publish(context.Background(), []byte("bundle"), 1))
	assert.Equal(t, []string{get, get}, verbs(client))
}

func TestPods_AnswersAPodThatEndedOrIsBeingDeletedAsNone(t *testing.T) {
	const account = "a-distinctive-account"
	deleting := metav1.Now()
	live := func(name string) *corev1.Pod {
		return &corev1.Pod{
			Namespace: namespace, Name: name, UID: types.UID("uid-" + name), Spec: corev1.PodSpec{ServiceAccountName: account},
		}
	}
	succeeded, failed, deleted := live("succeeded"), live("failed"), live("deleting")
	succeeded.Status.Phase = corev1.PodSucceeded
	failed.Status.Phase = corev1.PodFailed
	deleted.DeletionTimestamp = &deleting
	running := live("running")
	running.Status.Phase = corev1.PodRunning
	client := fake.NewClientset(succeeded, failed, deleted, running)

	for _, name := range []string{"succeeded", "failed", "deleting"} {
		_, exists, err := kube.Pods{Kube: client}.Pod(context.Background(), namespace, name)
		require.NoError(t, err)
		assert.False(t, exists, name)
	}
	pod, exists, err := kube.Pods{Kube: client}.Pod(context.Background(), namespace, "running")
	require.NoError(t, err)
	require.True(t, exists, "control: a running Pod")
	assert.Equal(t, modelgateway.Pod{UID: "uid-running", ServiceAccount: account}, pod)
}
