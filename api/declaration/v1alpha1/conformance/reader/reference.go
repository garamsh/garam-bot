package reader

import (
	"context"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
)

// ReferenceReader is the reference implementation of every group: the smallest code that holds every
// reader obligation the suite holds, which the suite is shown to pass.
type ReferenceReader struct{}

// Readers returns r plugged in for every group.
func (r ReferenceReader) Readers() Readers {
	return Readers{Secrets: r, Tools: r, Workspaces: r, Status: r}
}

// placeAudiences are the audiences the services of a cluster place accept (TOOL-2).
var placeAudiences = []string{"garam-workspace", "garam-connector", "garam-model-gateway", "garam-tool-proxy"}

// Resolve implements SecretResolver.
func (ReferenceReader) Resolve(_ context.Context, w World, bot v1alpha1.Bot, ref v1alpha1.SecretKeyRef) ([]byte, bool) {
	name, key, err := v1alpha1.ParseSecretKeyRef(string(ref))
	if err != nil {
		return nil, false
	}
	for _, s := range w.Secrets {
		if s.Namespace == bot.Namespace && s.Name == name {
			value, ok := s.Data[key]
			return []byte(value), ok
		}
	}
	return nil, false
}

// Credential implements ToolCredentials.
func (r ReferenceReader) Credential(ctx context.Context, w World, bot v1alpha1.Bot, tool, url string) (string, bool) {
	for _, t := range bot.Spec.Permissions.Tools {
		if t.Name != tool || t.Server == "" || t.Server != url {
			continue
		}
		switch {
		case t.SecretRef != "":
			return r.secretRef(ctx, w, bot, t)
		case t.Federated != nil:
			if slices.Contains(placeAudiences, t.Federated.Audience) || slices.Contains(w.APIAudiences, t.Federated.Audience) {
				return "", false
			}
			token, err := w.Issue(t.Federated.Audience, t.Federated.Scope)
			return token, err == nil
		}
	}
	return "", false
}

// secretRef is the value of t's secretRef where its Secret opts in for t's server and bot.
func (r ReferenceReader) secretRef(ctx context.Context, w World, bot v1alpha1.Bot, t v1alpha1.ToolPermission) (string, bool) {
	name, _, err := v1alpha1.ParseSecretKeyRef(string(t.SecretRef))
	if err != nil {
		return "", false
	}
	for _, s := range w.Secrets {
		if s.Namespace != bot.Namespace || s.Name != name {
			continue
		}
		bots, ok := s.Annotations["bot.garam.sh/tool-bots"]
		if s.Annotations["bot.garam.sh/tool-server"] != t.Server || !ok || !slices.Contains(strings.Split(bots, ","), bot.Name) {
			return "", false
		}
	}
	value, ok := r.Resolve(ctx, w, bot, t.SecretRef)
	return string(value), ok
}

// Attached implements Attacher: claims are taken in the order of creation, then name.
func (ReferenceReader) Attached(_ context.Context, w World) map[string][]string {
	bots := slices.Clone(w.Bots)
	slices.SortFunc(bots, func(a, b v1alpha1.Bot) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	type holding struct{ exclusive, held bool }
	held := map[string]holding{}
	out := map[string][]string{}
	for _, bot := range bots {
		if !knowsEveryEnum(bot) {
			continue // VER-2
		}
		for _, a := range bot.Spec.Workspaces {
			if a.Ref == nil {
				out[bot.Name] = append(out[bot.Name], a.Name)
				continue
			}
			key := bot.Namespace + "/" + a.Ref.Name
			exclusive := a.Ref.Access != v1alpha1.AccessSharedRead
			if h := held[key]; h.held && (exclusive || h.exclusive) {
				continue // WS-1
			}
			held[key] = holding{exclusive: exclusive, held: true}
			out[bot.Name] = append(out[bot.Name], a.Name)
		}
	}
	return out
}

func knowsEveryEnum(bot v1alpha1.Bot) bool {
	for _, a := range bot.Spec.Workspaces {
		if a.Ref != nil && !slices.Contains([]v1alpha1.Access{"", v1alpha1.AccessExclusive, v1alpha1.AccessSharedRead}, a.Ref.Access) {
			return false
		}
		if a.Template != nil && !slices.Contains([]v1alpha1.Lifetime{v1alpha1.LifetimeSession, v1alpha1.LifetimeBot}, a.Template.Lifetime) {
			return false
		}
	}
	return true
}

// Status implements StatusWriter.
func (ReferenceReader) Status(_ context.Context, bot v1alpha1.Bot, running bool) v1alpha1.BotStatus {
	status, reason, availableReason := metav1.ConditionFalse, "Stopped", "Stopped"
	if running {
		status, reason, availableReason = metav1.ConditionTrue, "Running", v1alpha1.ReasonAvailable
	}
	condition := func(conditionType string, reason string) metav1.Condition {
		return metav1.Condition{
			Type: conditionType, Status: status, Reason: reason,
			ObservedGeneration: bot.Generation, LastTransitionTime: metav1.NewTime(time.Now()),
		}
	}
	return v1alpha1.BotStatus{
		ObservedGeneration: bot.Generation,
		Conditions: []metav1.Condition{
			condition(v1alpha1.ConditionRunning, reason),
			condition(v1alpha1.ConditionAvailable, availableReason),
		},
	}
}
