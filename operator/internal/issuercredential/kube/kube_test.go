package kube_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
	"github.com/garamsh/garam-bot/operator/internal/issuercredential/kube"
)

const namespace = "garam-system"

func TestPods_AnswersAPodsUIDAndServiceAccount(t *testing.T) {
	client := fake.NewClientset(&corev1.Pod{
		Namespace: namespace, Name: "garam-connector-0", UID: "pod-uid",
		Spec: corev1.PodSpec{ServiceAccountName: "garam-connector"},
	})
	pod, exists, err := kube.Pods{Kube: client}.Pod(context.Background(), namespace, "garam-connector-0")
	require.NoError(t, err)
	require.True(t, exists)
	assert.Equal(t, issuercredential.Pod{UID: "pod-uid", ServiceAccount: "garam-connector"}, pod)
	_, exists, err = kube.Pods{Kube: client}.Pod(context.Background(), namespace, "gone")
	require.NoError(t, err)
	assert.False(t, exists, "a Pod that is not")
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
	assert.Equal(t, issuercredential.Pod{UID: "uid-running", ServiceAccount: account}, pod)
}
