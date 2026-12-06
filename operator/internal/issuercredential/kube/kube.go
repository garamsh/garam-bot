// Package kube is issuercredential's Keys and Pods over a Kubernetes API server.
package kube

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
)

// Pods reads Pods from the API server, as they are now. A Pod that has ended or is being deleted is
// answered as none.
type Pods struct {
	Kube kubernetes.Interface
}

var _ issuercredential.Pods = Pods{}

func (p Pods) Pod(ctx context.Context, namespace, name string) (issuercredential.Pod, bool, error) {
	pod, err := p.Kube.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return issuercredential.Pod{}, false, nil
	case err != nil:
		return issuercredential.Pod{}, false, fmt.Errorf("read the Pod %s/%s: %w", namespace, name, err)
	}
	if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		// A Pod that has ended, or is being deleted, is no live Pod, though its object remains.
		return issuercredential.Pod{}, false, nil
	}
	return issuercredential.Pod{UID: string(pod.UID), ServiceAccount: pod.Spec.ServiceAccountName}, true, nil
}
