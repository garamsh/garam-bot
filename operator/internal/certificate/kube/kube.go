// Package kube is the certificate package's Publisher over a Kubernetes API server.
package kube

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
)

// TrustStore is the ConfigMap Name in Namespace, under Key. The chart creates it empty, and the
// server may only get and update it, so it never creates one.
type TrustStore struct {
	Kube      kubernetes.Interface
	Namespace string
	Name      string
	Key       string
}

var _ certificate.Publisher = TrustStore{}

// ErrAnotherWriter is a Publish refused because the ConfigMap changed between its read and its write.
var ErrAnotherWriter = errors.New("another process wrote the trust bundle after this one read it")

func (t TrustStore) Publish(ctx context.Context, bundle []byte) error {
	configMaps := t.Kube.CoreV1().ConfigMaps(t.Namespace)
	held, err := configMaps.Get(ctx, t.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the ConfigMap %s/%s: %w", t.Namespace, t.Name, err)
	}
	if held.Data == nil {
		held.Data = map[string]string{}
	}
	held.Data[t.Key] = string(bundle)
	// The update carries the resourceVersion read, so it never writes over another process.
	_, err = configMaps.Update(ctx, held, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) {
		return ErrAnotherWriter
	}
	if err != nil {
		return fmt.Errorf("write the ConfigMap %s/%s: %w", t.Namespace, t.Name, err)
	}
	return nil
}
