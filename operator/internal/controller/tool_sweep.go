package controller

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

const (
	// toolSweepGrace is how long a tool Secret's Bot must be found gone before its Secret and catalog are
	// deleted (operator ADR 0101 decision 4).
	toolSweepGrace = 10 * time.Minute
	// toolSweepEvery is how often the tool credentials' namespace is swept.
	toolSweepEvery = time.Minute
)

// ToolSweep deletes the tool Secret and the tool catalog of a removed Bot, on owner evidence: a live
// read of the Bot answers NotFound or another UID, and has done so for toolSweepGrace since it was
// first found so. The first finding is held in memory, so a restart starts the grace again. Neither is
// deleted where the read fails otherwise, or where the Bot's namespace is not watched (operator ADR 0101
// decision 4). It runs on the elected manager alone.
type ToolSweep struct {
	// Namespace is the tool credentials' namespace.
	Namespace string
	// Watched are the namespaces the manager watches, and nil where it watches every one.
	Watched map[string]bool
	// Reader reads the API server live, past the manager's cache; Writer deletes.
	Reader client.Reader
	Writer client.Writer
	// Now is the clock, time.Now where nil.
	Now func() time.Time

	mu    sync.Mutex
	found map[types.UID]time.Time
}

// Start sweeps every toolSweepEvery until ctx ends. A failed sweep is logged and tried again.
func (s *ToolSweep) Start(ctx context.Context) error {
	ticker := time.NewTicker(toolSweepEvery)
	defer ticker.Stop()
	for {
		if err := s.Sweep(ctx); err != nil {
			logf.FromContext(ctx).Error(err, "Sweeping the tool Secrets of removed Bots failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// toolBot is a Bot as its tool objects' labels name it.
type toolBot struct {
	namespace, name string
	uid             types.UID
}

// Sweep is one pass over the tool credentials' namespace. It reads the tool Secrets' and catalogs'
// metadata alone, never a value. A failed delete is logged and the pass goes on to the other Bots; Sweep
// returns every such failure, joined.
func (s *ToolSweep) Sweep(ctx context.Context) error {
	bots := map[types.UID]toolBot{}
	for _, kind := range []string{"Secret", "ConfigMap"} {
		listed := &metav1.PartialObjectMetadataList{}
		listed.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(kind + "List"))
		if err := s.Reader.List(ctx, listed, client.InNamespace(s.Namespace),
			client.HasLabels{toolsecret.LabelBotUID}); err != nil {
			return fmt.Errorf("list the tool %ss: %w", kind, err)
		}
		for _, object := range listed.Items {
			labels := object.GetLabels()
			uid := labels[toolsecret.LabelBotUID]
			if object.GetName() != toolsecret.Name(uid) {
				continue // not of the manager's naming, so not the manager's
			}
			bots[types.UID(uid)] = toolBot{labels[toolsecret.LabelBotNamespace], labels[toolsecret.LabelBotName],
				types.UID(uid)}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.found == nil {
		s.found = map[types.UID]time.Time{}
	}
	for uid := range s.found {
		if _, listed := bots[uid]; !listed {
			delete(s.found, uid)
		}
	}
	var failed []error
	for uid, bot := range bots {
		gone, err := s.gone(ctx, bot)
		if err != nil {
			// No evidence either way, so the finding stands as it was, and the other Bots are swept.
			logf.FromContext(ctx).Error(err, "Reading a tool Secret's Bot failed")
			continue
		}
		if !gone {
			delete(s.found, uid)
			continue
		}
		first, seen := s.found[uid]
		if !seen {
			s.found[uid] = s.now()
			continue
		}
		if s.now().Sub(first) < toolSweepGrace {
			continue
		}
		if err := removeTools(ctx, s.Writer, s.Namespace, bot.uid); err != nil {
			// The finding stands, so the next pass deletes it again, and the other Bots are swept.
			logf.FromContext(ctx).Error(err, "Deleting the tool Secret and catalog of a removed Bot failed",
				"namespace", bot.namespace, "name", bot.name, "uid", bot.uid)
			failed = append(failed, err)
			continue
		}
		delete(s.found, uid)
		logf.FromContext(ctx).Info("Deleted the tool Secret and catalog of a removed Bot",
			"namespace", bot.namespace, "name", bot.name, "uid", bot.uid)
	}
	return errors.Join(failed...)
}

// gone reports whether a live read of bot answers it removed: NotFound, or a Bot of another UID. A Bot
// of a namespace not watched, or of no namespace or name, is never found gone.
func (s *ToolSweep) gone(ctx context.Context, bot toolBot) (bool, error) {
	if bot.namespace == "" || bot.name == "" || (s.Watched != nil && !s.Watched[bot.namespace]) {
		return false, nil
	}
	live := &metav1.PartialObjectMetadata{}
	live.SetGroupVersionKind(botv1.GroupVersion.WithKind("Bot"))
	err := s.Reader.Get(ctx, client.ObjectKey{Namespace: bot.namespace, Name: bot.name}, live)
	switch {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read the Bot %s/%s: %w", bot.namespace, bot.name, err)
	}
	return live.UID != bot.uid, nil
}

// removeTools deletes the tool catalog of the Bot of uid in namespace, then its tool Secret, so a
// catalog never names a tool its Secret does not hold. Either absent already counts as deleted.
func removeTools(ctx context.Context, writer client.Writer, namespace string, uid types.UID) error {
	meta := metav1.ObjectMeta{Name: toolcatalog.Name(string(uid)), Namespace: namespace}
	if err := writer.Delete(ctx, &corev1.ConfigMap{ObjectMeta: meta}); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete the tool catalog %s: %w", meta.Name, err)
	}
	meta.Name = toolsecret.Name(string(uid))
	if err := writer.Delete(ctx, &corev1.Secret{ObjectMeta: meta}); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete the tool Secret %s: %w", meta.Name, err)
	}
	return nil
}

func (s *ToolSweep) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}
