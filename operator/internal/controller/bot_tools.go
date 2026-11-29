package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

// The annotations by which a secretRef tool's Secret opts in to its tool's server and to the Bots of
// its namespace that may use it (interface 1's TOOL-2). Both are required.
const (
	AnnotationToolServer = "bot.garam.sh/tool-server"
	AnnotationToolBots   = "bot.garam.sh/tool-bots"
)

// toolRefresh is how often a Bot's tools are copied again. No Secret of a watched namespace is watched,
// as the manager may not list them there (operator ADR 0101 decision 3), so a credential changed in its
// Secret reaches the tool proxy within this.
const toolRefresh = time.Minute

// Tools is where the manager copies each Bot's tools for the chart's tool proxy: the Bot's tool Secret
// and its tool catalog, both named by the Bot's UID (operator ADR 0101, ADR 0103, ADR 0105).
type Tools struct {
	// Namespace is the tool credentials' namespace, which holds the tool Secrets and the catalogs alone.
	Namespace string
	// Reader reads past the manager's cache: a secretRef tool's Secret, which the manager may get but
	// not list or watch, and the tool Secrets and catalogs, which its cache does not hold.
	Reader client.Reader
	// Audiences are the audiences the place's own services accept but the API server's issuer
	// (ownaudience.Of), and Issuer reads that issuer: a federated tool of either is given no subject
	// (TOK-1, operator ADR 0106).
	Audiences []string
	Issuer    func(context.Context) (string, error)

	// mu guards issuerURL, the issuer as Issuer last read it.
	mu        sync.Mutex
	issuerURL string
}

// copyTools writes the tool Secret and the tool catalog of bot, so a catalog never names a tool its
// Secret does not hold: first the catalog narrowed to the tools both it and the new one name, then the
// Secret, then the new catalog. A tool enters the catalog only once the Secret holds it, and leaves the
// catalog before it leaves the Secret (operator ADR 0103 decision 2). Every Bot gets both, one that
// declares no tool too.
func (r *BotReconciler) copyTools(ctx context.Context, bot *botv1.Bot) error {
	name := toolsecret.Name(string(bot.UID))
	if name == "" {
		return fmt.Errorf("the Bot's UID %q names no tool Secret", bot.UID)
	}
	held, credentials, err := r.toolsOf(ctx, bot)
	if err != nil {
		return err
	}
	secretData, err := toolsecret.Encode(held, credentials)
	if err != nil {
		return fmt.Errorf("encode the Bot's tool Secret: %w", err)
	}
	next := catalogOf(held, credentials)
	catalogData, err := toolcatalog.Encode(next)
	if err != nil {
		return fmt.Errorf("encode the Bot's tool catalog: %w", err)
	}
	catalogName := toolcatalog.Name(string(bot.UID))
	catalog := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: catalogName, Namespace: r.Tools.Namespace}}
	if err := r.narrowCatalog(ctx, catalog, next); err != nil {
		return err
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.Tools.Namespace}}
	if err := r.writeTool(ctx, secret, func() {
		secret.Labels = toolsecret.Labels(held)
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = secretData
	}); err != nil {
		return err
	}
	catalog = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: catalogName, Namespace: r.Tools.Namespace}}
	return r.writeTool(ctx, catalog, func() {
		catalog.Labels = catalogLabels(held)
		catalog.Data = catalogData
	})
}

// catalogLabels are the labels the tool catalog of bot carries: its tool Secret's, but the mark of a
// tool Secret, so the tool sweep finds the catalog by its Bot's UID.
func catalogLabels(bot toolsecret.Bot) map[string]string {
	labels := toolsecret.Labels(bot)
	delete(labels, toolsecret.LabelToolSecret)
	return labels
}

// narrowCatalog writes catalog, where it exists, down to the tools both it and next name alike, so no
// tool the Secret is about to drop stays listed. An absent catalog is left absent, as the connector
// waits for one, and one not of the catalog's form is narrowed to none.
func (r *BotReconciler) narrowCatalog(ctx context.Context, catalog *corev1.ConfigMap, next toolcatalog.Catalog) error {
	err := r.Tools.Reader.Get(ctx, client.ObjectKeyFromObject(catalog), catalog)
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("read the Bot's tool catalog: %w", err)
	}
	prior, err := toolcatalog.Decode(catalog.Data)
	if err != nil {
		prior = toolcatalog.Catalog{}
	}
	narrowed := next
	narrowed.Tools = []toolcatalog.Tool{}
	for _, tool := range next.Tools {
		if slices.Contains(prior.Tools, tool) {
			narrowed.Tools = append(narrowed.Tools, tool)
		}
	}
	data, err := toolcatalog.Encode(narrowed)
	if err != nil {
		return fmt.Errorf("encode the Bot's narrowed tool catalog: %w", err)
	}
	return r.writeTool(ctx, catalog, func() { catalog.Data = data })
}

// writeTool creates object, or brings it back to what apply makes of it, read live and written only
// where apply changes it. It carries no owner reference, which cannot cross namespaces: the tool sweep
// deletes it once its Bot is gone.
func (r *BotReconciler) writeTool(ctx context.Context, object client.Object, apply func()) error {
	err := r.Tools.Reader.Get(ctx, client.ObjectKeyFromObject(object), object)
	switch {
	case apierrors.IsNotFound(err):
		apply()
		err = r.Create(ctx, object)
	case err != nil:
	default:
		before := object.DeepCopyObject()
		apply()
		if equality.Semantic.DeepEqual(before, object) {
			return nil
		}
		err = r.Update(ctx, object)
	}
	if err != nil {
		return fmt.Errorf("write %T %s/%s: %w", object, object.GetNamespace(), object.GetName(), err)
	}
	return nil
}

// toolsOf is bot as its tool Secret holds it, each tool it declares with its mode, and each secretRef
// tool's credential where its Secret opts in.
func (r *BotReconciler) toolsOf(ctx context.Context, bot *botv1.Bot) (toolsecret.Bot, map[string]string, error) {
	held := toolsecret.Bot{Namespace: bot.Namespace, Name: bot.Name, UID: string(bot.UID), Tools: []toolsecret.Tool{}}
	credentials := map[string]string{}
	for _, tool := range bot.Spec.Permissions.Tools {
		copied := toolsecret.Tool{Name: tool.Name, Server: tool.Server, Mode: toolsecret.ModeGaram}
		switch {
		case tool.Federated != nil:
			copied.Mode = toolsecret.ModeFederated
			copied.TokenURL, copied.Audience, copied.Scope = tool.Federated.TokenURL, tool.Federated.Audience,
				tool.Federated.Scope
		case tool.SecretRef != "":
			copied.Mode = toolsecret.ModeSecretRef
			credential, err := r.credentialOf(ctx, bot, tool)
			if err != nil {
				return toolsecret.Bot{}, nil, err
			}
			if credential != "" {
				credentials[tool.Name] = credential
			}
		}
		held.Tools = append(held.Tools, copied)
	}
	return held, credentials, nil
}

// credentialOf is the value tool's secretRef names, read live, or "" where the place holds the tool
// unavailable: the Bot does not list the reference in permissions.secrets, the Secret or its key is
// absent or empty, or the Secret does not opt in to the tool's server and to the Bot (TOOL-2). No value
// is ever logged or put in an error.
func (r *BotReconciler) credentialOf(ctx context.Context, bot *botv1.Bot, tool botv1.ToolPermission) (string, error) {
	if !slices.Contains(bot.Spec.Permissions.Secrets, tool.SecretRef) {
		return "", nil
	}
	name, key, err := botv1.ParseSecretKeyRef(string(tool.SecretRef))
	if err != nil {
		return "", nil
	}
	secret := &corev1.Secret{}
	err = r.Tools.Reader.Get(ctx, client.ObjectKey{Namespace: bot.Namespace, Name: name}, secret)
	switch {
	case apierrors.IsNotFound(err):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read the Secret of the tool %q: %w", tool.Name, err)
	}
	if secret.Annotations[AnnotationToolServer] != tool.Server ||
		!slices.ContainsFunc(strings.Split(secret.Annotations[AnnotationToolBots], ","), func(named string) bool {
			return strings.TrimSpace(named) == bot.Name
		}) {
		return "", nil
	}
	return strings.TrimSpace(string(secret.Data[key])), nil
}

// catalogOf is the catalog of held: each federated tool with its audience, and each secretRef tool the
// place holds a credential for. A garam tool and a secretRef tool of no credential are held unavailable,
// so neither is listed. A federated tool of an audience of the place's own is listed, and the connector
// holds it unavailable, as only the connector knows its place's audiences (ADR 0103 decision 3).
func catalogOf(held toolsecret.Bot, credentials map[string]string) toolcatalog.Catalog {
	catalog := toolcatalog.Catalog{Namespace: held.Namespace, Name: held.Name, UID: held.UID, Tools: []toolcatalog.Tool{}}
	for _, tool := range held.Tools {
		switch _, credential := credentials[tool.Name]; {
		case tool.Mode == toolsecret.ModeFederated:
			catalog.Tools = append(catalog.Tools, toolcatalog.Tool{
				Name: tool.Name, Mode: toolcatalog.ModeFederated, Audience: tool.Audience,
			})
		case tool.Mode == toolsecret.ModeSecretRef && credential:
			catalog.Tools = append(catalog.Tools, toolcatalog.Tool{Name: tool.Name, Mode: toolcatalog.ModeSecretRef})
		}
	}
	return catalog
}
