package controller

import (
	"context"
	"fmt"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/garamsh/garam-bot/operator/internal/ownaudience"
)

// The Bot's subjects, each its own ServiceAccount token for a federated tool's audience, which the
// runtime sends the connector's session tokens call as TOK-1's subjects: one projected volume of a file
// per tool, named by the tool (operator ADR 0106).
const (
	toolSubjectDir    = "/var/run/secrets/garam-tools"
	toolSubjectVolume = "tool-subjects"
)

// toolSubject is a federated tool the Bot's Pod is given a subject for: its name, which names the
// subject's file, and its audience, which the subject is issued for.
type toolSubject struct {
	name, audience string
}

// toolSubjectsOf are bot's federated tools the Pod is given a subject for, in the order the Bot
// declares them: each whose audience no service of the place's own accepts (TOK-1). A federated tool
// of an audience of the place's own is given none, and logged once while that lasts. With no tool proxy
// there are none, and the API server's issuer is read only for a Bot that declares a federated tool.
func (r *BotReconciler) toolSubjectsOf(ctx context.Context, bot *botv1.Bot) ([]toolSubject, error) {
	if r.Tools == nil {
		return nil, nil
	}
	var subjects []toolSubject
	issuer := ""
	for _, tool := range bot.Spec.Permissions.Tools {
		if tool.Federated == nil {
			continue
		}
		if issuer == "" {
			read, err := r.Tools.issuer(ctx)
			if err != nil {
				return nil, fmt.Errorf("read the API server's issuer: %w", err)
			}
			issuer = read
		}
		key := string(bot.UID) + "/" + tool.Name
		if ownaudience.Holds(r.Tools.Audiences, issuer, tool.Federated.Audience) {
			if _, logged := r.refused.LoadOrStore(key, true); !logged {
				logf.FromContext(ctx).Info("Mounting no subject for the Bot's federated tool: a service of the "+
					"place's own accepts its audience, so the tool stays unavailable",
					"tool", tool.Name, "audience", tool.Federated.Audience)
			}
			continue
		}
		r.refused.Delete(key)
		subjects = append(subjects, toolSubject{name: tool.Name, audience: tool.Federated.Audience})
	}
	return subjects, nil
}

// issuer is the API server's ServiceAccount issuer, read once and held as read, as the connector holds
// it.
func (t *Tools) issuer(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.issuerURL != "" {
		return t.issuerURL, nil
	}
	url, err := t.Issuer(ctx)
	if err != nil {
		return "", err
	}
	if url == "" {
		return "", fmt.Errorf("the API server names no issuer")
	}
	t.issuerURL = url
	return url, nil
}

// toolSubjectsVolume is the projected volume of subjects, one ServiceAccount token per tool, of the
// connector credentials' lifetime and mode.
func toolSubjectsVolume(subjects []toolSubject) corev1.Volume {
	tokens := make([]corev1.VolumeProjection, 0, len(subjects))
	for _, subject := range subjects {
		tokens = append(tokens, corev1.VolumeProjection{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: subject.audience, ExpirationSeconds: ptr.To[int64](credentialLifetime), Path: subject.name,
		}})
	}
	return corev1.Volume{Name: toolSubjectVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		Sources: tokens, DefaultMode: ptr.To[int32](botFileMode),
	}}}
}
