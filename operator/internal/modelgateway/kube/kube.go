// Package kube is the model gateway's signing key, serving certificate and Pods over a Kubernetes API server.
package kube

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/garamsh/garam-bot/operator/internal/modelgateway"
)

// SigningKeyData is the key of the Secret's data the signing key is held under, a PKCS #8 PEM block.
const SigningKeyData = "signing-key.pem"

// SigningKeys is the Secret Name in Namespace, which the chart creates empty. The first gateway to
// start writes a new P-256 key into it, and every later one, and every replica, reads that key
// (garam-bot ADR 0044 decision 3). The gateway gets and updates that one Secret, by name, and creates
// none: RBAC cannot bound a create by name, and a gateway that may create Secrets in its namespace can
// mint a token Secret of any ServiceAccount there (ADR 0044 decision 8).
type SigningKeys struct {
	Kube      kubernetes.Interface
	Namespace string
	Name      string
}

var _ modelgateway.SigningKeys = SigningKeys{}

func (s SigningKeys) Load(ctx context.Context) (*ecdsa.PrivateKey, error) {
	secrets := s.Kube.CoreV1().Secrets(s.Namespace)
	held, err := secrets.Get(ctx, s.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, fmt.Errorf("the Secret %s/%s does not exist: the chart creates it empty", s.Namespace, s.Name)
	case err != nil:
		return nil, fmt.Errorf("read the Secret %s/%s: %w", s.Namespace, s.Name, err)
	case len(held.Data[SigningKeyData]) > 0:
		return parse(held, s.Namespace)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	written := held.DeepCopy()
	if written.Data == nil {
		written.Data = map[string][]byte{}
	}
	written.Data[SigningKeyData] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	// The update carries the resourceVersion read, so of two replicas writing at once, one wins.
	_, err = secrets.Update(ctx, written, metav1.UpdateOptions{})
	switch {
	case err == nil:
		return key, nil
	case apierrors.IsConflict(err):
		// Another replica wrote it first, and its key is the one every replica signs with.
		held, err := secrets.Get(ctx, s.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read the Secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		return parse(held, s.Namespace)
	default:
		return nil, fmt.Errorf("write the Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
}

func parse(secret *corev1.Secret, namespace string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(secret.Data[SigningKeyData])
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("the Secret %s/%s holds no %s", namespace, secret.Name, SigningKeyData)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the Secret %s/%s's %s does not parse: %w", namespace, secret.Name, SigningKeyData, err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("the signing key is no P-256 key")
	}
	return key, nil
}

// The keys of the serving Secret's data.
const (
	ServingCertificateData = "tls.crt"
	ServingKeyData         = "tls.key"
	NextCertificateData    = "next.crt"
	NextKeyData            = "next.key"
	NextPublishedData      = "next-published"
	PreviousData           = "previous.crt"
	PreviousUntilData      = "previous-until"
	GenerationData         = "generation"
)

// ServingSecret is the Secret Name in Namespace, which the chart creates empty, holding the serving
// certificate every replica serves. As with SigningKeys, the gateway gets and updates that one Secret,
// by name, and creates none.
type ServingSecret struct {
	Kube      kubernetes.Interface
	Namespace string
	Name      string
}

var _ modelgateway.ServingStore = ServingSecret{}

func (s ServingSecret) Read(ctx context.Context) (modelgateway.ServingState, string, error) {
	held, err := s.get(ctx)
	if err != nil {
		return modelgateway.ServingState{}, "", err
	}
	state := modelgateway.ServingState{
		Current:  modelgateway.Pair{Certificate: held.Data[ServingCertificateData], Key: held.Data[ServingKeyData]},
		Next:     modelgateway.Pair{Certificate: held.Data[NextCertificateData], Key: held.Data[NextKeyData]},
		Previous: held.Data[PreviousData],
	}
	for key, into := range map[string]*time.Time{NextPublishedData: &state.NextPublished, PreviousUntilData: &state.PreviousUntil} {
		if value := held.Data[key]; len(value) > 0 {
			at, err := time.Parse(time.RFC3339, string(value))
			if err != nil {
				return modelgateway.ServingState{}, "", fmt.Errorf("the Secret %s/%s's %s is no time", s.Namespace, s.Name, key)
			}
			*into = at
		}
	}
	if value := held.Data[GenerationData]; len(value) > 0 {
		generation, err := strconv.ParseInt(string(value), 10, 64)
		if err != nil || generation < 0 {
			return modelgateway.ServingState{}, "", fmt.Errorf("the Secret %s/%s's %s is no generation", s.Namespace, s.Name, GenerationData)
		}
		state.Generation = generation
	}
	return state, held.ResourceVersion, nil
}

func (s ServingSecret) Write(ctx context.Context, state modelgateway.ServingState, version string) error {
	held, err := s.get(ctx)
	if err != nil {
		return err
	}
	if held.ResourceVersion != version {
		return modelgateway.ErrServingChanged
	}
	written := held.DeepCopy()
	written.Data = map[string][]byte{}
	for key, value := range map[string][]byte{
		ServingCertificateData: state.Current.Certificate, ServingKeyData: state.Current.Key,
		NextCertificateData: state.Next.Certificate, NextKeyData: state.Next.Key, PreviousData: state.Previous,
	} {
		if len(value) > 0 {
			written.Data[key] = value
		}
	}
	for key, at := range map[string]time.Time{NextPublishedData: state.NextPublished, PreviousUntilData: state.PreviousUntil} {
		if !at.IsZero() {
			written.Data[key] = []byte(at.UTC().Format(time.RFC3339))
		}
	}
	if state.Generation > 0 {
		written.Data[GenerationData] = []byte(strconv.FormatInt(state.Generation, 10))
	}
	// The update carries the resourceVersion read, so of two replicas writing at once, one wins.
	_, err = s.Kube.CoreV1().Secrets(s.Namespace).Update(ctx, written, metav1.UpdateOptions{})
	switch {
	case apierrors.IsConflict(err):
		return modelgateway.ErrServingChanged
	case err != nil:
		return fmt.Errorf("write the Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	return nil
}

func (s ServingSecret) get(ctx context.Context) (*corev1.Secret, error) {
	held, err := s.Kube.CoreV1().Secrets(s.Namespace).Get(ctx, s.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, fmt.Errorf("the Secret %s/%s does not exist: the chart creates it empty", s.Namespace, s.Name)
	case err != nil:
		return nil, fmt.Errorf("read the Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	return held, nil
}

// TrustKey is the key of the trust ConfigMap the gateway publishes its roots under, which the connector
// reads them from.
const TrustKey = "ca.crt"

// GenerationAnnotation is the annotation of the trust ConfigMap naming the generation of the serving
// state its bundle was made from.
const GenerationAnnotation = "bot.garam.sh/serving-generation"

// TrustConfigMap is the ConfigMap Name in Namespace, which the chart creates empty, the gateway
// publishes its roots to under Key, and the connector reads. The gateway gets and updates it by name,
// creates none, and never writes a bundle over one of a later generation.
type TrustConfigMap struct {
	Kube      kubernetes.Interface
	Namespace string
	Name      string
	Key       string
}

var _ modelgateway.TrustStore = TrustConfigMap{}

func (t TrustConfigMap) Read(ctx context.Context) ([]byte, int64, error) {
	held, err := t.get(ctx)
	if err != nil {
		return nil, 0, err
	}
	generation, err := t.generation(held)
	return []byte(held.Data[t.Key]), generation, err
}

func (t TrustConfigMap) Publish(ctx context.Context, bundle []byte, generation int64) error {
	held, err := t.get(ctx)
	if err != nil {
		return err
	}
	publishedGeneration, err := t.generation(held)
	switch {
	case err != nil:
		return err
	case publishedGeneration > generation:
		return modelgateway.ErrServingChanged
	case publishedGeneration == generation && held.Data[t.Key] == string(bundle):
		return nil
	}
	written := held.DeepCopy()
	if written.Data == nil {
		written.Data = map[string]string{}
	}
	if written.Annotations == nil {
		written.Annotations = map[string]string{}
	}
	written.Data[t.Key] = string(bundle)
	written.Annotations[GenerationAnnotation] = strconv.FormatInt(generation, 10)
	// The update carries the resourceVersion read, so it never writes over a bundle written since.
	_, err = t.Kube.CoreV1().ConfigMaps(t.Namespace).Update(ctx, written, metav1.UpdateOptions{})
	switch {
	case apierrors.IsConflict(err):
		return modelgateway.ErrServingChanged
	case err != nil:
		return fmt.Errorf("write the ConfigMap %s/%s: %w", t.Namespace, t.Name, err)
	}
	return nil
}

func (t TrustConfigMap) get(ctx context.Context) (*corev1.ConfigMap, error) {
	held, err := t.Kube.CoreV1().ConfigMaps(t.Namespace).Get(ctx, t.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, fmt.Errorf("the ConfigMap %s/%s does not exist: the chart creates it empty", t.Namespace, t.Name)
	case err != nil:
		return nil, fmt.Errorf("read the ConfigMap %s/%s: %w", t.Namespace, t.Name, err)
	}
	return held, nil
}

func (t TrustConfigMap) generation(held *corev1.ConfigMap) (int64, error) {
	value, ok := held.Annotations[GenerationAnnotation]
	if !ok {
		return 0, nil
	}
	generation, err := strconv.ParseInt(value, 10, 64)
	if err != nil || generation < 0 {
		return 0, fmt.Errorf("the ConfigMap %s/%s's %s is no generation", t.Namespace, t.Name, GenerationAnnotation)
	}
	return generation, nil
}

// Pods reads Pods from the API server, as they are now. A Pod that has ended or is being deleted is
// answered as none.
type Pods struct {
	Kube kubernetes.Interface
}

var _ modelgateway.Pods = Pods{}

func (p Pods) Pod(ctx context.Context, namespace, name string) (modelgateway.Pod, bool, error) {
	pod, err := p.Kube.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return modelgateway.Pod{}, false, nil
	case err != nil:
		return modelgateway.Pod{}, false, fmt.Errorf("read the Pod %s/%s: %w", namespace, name, err)
	}
	if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		// A Pod that has ended, or is being deleted, is no live Pod, though its object remains.
		return modelgateway.Pod{}, false, nil
	}
	return modelgateway.Pod{UID: string(pod.UID), ServiceAccount: pod.Spec.ServiceAccountName}, true, nil
}
