package bot

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/manifest"
)

// BotsInterval is how often a host of several reads its Bots' directory again (ADR 0047 decision 1).
const BotsInterval = 5 * time.Second

// The states of a hosted Bot's part, as a host of several's status names them. A part that cannot
// start is in the Reason it failed with, ReasonBotInvalid or ReasonFailed.
const (
	// PartStarting is a part that has read its Bot and not yet written its status.
	PartStarting = "Starting"
	// PartRunning is a part running its Bot.
	PartRunning = "Running"
)

// HostStatus is the status file of a host of several: the host's own state and heartbeat, and each
// Bot file it read with the state of its part. Probe reads its state and heartbeat as it reads a host
// of one's.
type HostStatus struct {
	State     State       `json:"state"`
	Heartbeat time.Time   `json:"heartbeat"`
	Namespace string      `json:"namespace"`
	Bots      []HostedBot `json:"bots"`
	// AwaitingAssignment is a host of an assignment that has read none yet.
	AwaitingAssignment bool `json:"awaitingAssignment,omitempty"`
}

// HostedBot is one file of a host of several's directory and the part that runs its Bot. For a host of
// an assignment, File is the assigned Bot's name, or its place in the assignment where it has none.
type HostedBot struct {
	File       string `json:"file"`
	Name       string `json:"name,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	// State is PartStarting, PartRunning, or the Reason the part could not start.
	State string `json:"state"`
	// Message is why the part could not start.
	Message string `json:"message,omitempty"`
	// Since is when the part entered its state.
	Since time.Time `json:"since"`
}

// ErrNotHosting is returned by ProbeHosting for a host that does not run a part for every Bot it was
// given.
var ErrNotHosting = errors.New("the host does not run every bot")

// ErrBotNotNamed is returned for a question about one bot asked of a host of several without its name.
var ErrBotNotNamed = errors.New("a host of several bots answers this for one bot: give --bot")

// BotStatusFile is the status file of the hosted bot name, beside the host's at statusFile.
func BotStatusFile(statusFile, name string) (string, error) {
	if err := validBotName(name); err != nil {
		return "", err
	}

	return filepath.Join(filepath.Dir(statusFile), "bots", name, "status.json"), nil
}

// BotInboxDir is the inbox of the hosted bot name, in the host's inboxDir.
func BotInboxDir(inboxDir, name string) (string, error) {
	if err := validBotName(name); err != nil {
		return "", err
	}

	return filepath.Join(inboxDir, name), nil
}

// validBotName refuses a name no Bot can hold, so none reaches a path outside the host's directories.
func validBotName(name string) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("bot name %q: %s", name, strings.Join(errs, "; "))
	}

	return nil
}

// The configurations a host of several refuses at start.
var (
	errTwoBotSources   = errors.New("--bot-file and --bots-dir are two sources of Bots; give one")
	errNoNamespace     = errors.New("--bots-dir needs --namespace, the one namespace the host runs Bots of")
	errHostMailbox     = errors.New("--mailbox-url names one bot's mailbox; a host of several takes each bot's messages from its inbox")
	errHostToolSubject = errors.New("--tool-subject-dir holds one bot's subjects; a bot with a federated tool runs in a host of one")
)

// host runs one part per Bot in BotsDir until ctx ends.
func (s *service) host(ctx context.Context) error {
	o := s.options
	switch {
	case o.BotFile != "":
		return errTwoBotSources
	case o.Namespace == "":
		return errNoNamespace
	case o.MailboxURL != "" || o.MailboxOrigin != "" || o.GaramRootFile != "" || o.BotGRN != "":
		return errHostMailbox
	case o.ToolSubjectDir != "":
		return errHostToolSubject
	case o.BotsInterval <= 0:
		return fmt.Errorf("bots interval %s: want a positive duration", o.BotsInterval)
	}
	if errs := validation.IsDNS1123Label(o.Namespace); len(errs) > 0 {
		return fmt.Errorf("--namespace %q: %s", o.Namespace, strings.Join(errs, "; "))
	}
	if _, err := os.ReadDir(o.BotsDir); err != nil {
		return fmt.Errorf("read --bots-dir: %w", err)
	}
	h := &host{options: o, slots: map[string]*slot{}}
	defer h.stopAll()
	h.reload(ctx)
	if err := h.write(StateRunning); err != nil {
		return err
	}
	o.Logger.Info("host running", "namespace", o.Namespace, "botsDir", o.BotsDir)

	heartbeat := time.NewTicker(o.HeartbeatInterval)
	defer heartbeat.Stop()
	reload := time.NewTicker(o.BotsInterval)
	defer reload.Stop()
	for {
		select {
		case <-ctx.Done():
			o.Logger.Info("host stopping", "namespace", o.Namespace)
			h.stopAll()

			return h.write(StateStopped)
		case <-reload.C:
			h.reload(ctx)
		case <-heartbeat.C:
			if err := h.write(StateRunning); err != nil {
				o.Logger.Error("host status not written", "error", err)
			}
		}
	}
}

// host is a host of several's parts, one slot per file of its directory.
type host struct {
	options Options

	mu    sync.Mutex
	slots map[string]*slot
	// keys holds each Bot's key by its name, for the life of the process: a server pins the first key
	// of the host's instance for a Bot (interface 7 PIN-1), so a part started again signs with it.
	keys map[string]*ecdsa.PrivateKey

	// Set by a host of an assignment alone: whether it has read none yet, what it gives each part, and
	// who is told of a Bot whose part does not run.
	awaiting bool
	prepare  func(part *service, bot *v1alpha1.Bot)
	failed   func(name string, generation int64, reason Reason, message string)
}

// slot is one Bot file and the part running its Bot, if any.
type slot struct {
	// binding is the Bot's controller binding, which a host of an assignment has alone.
	binding json.RawMessage
	HostedBot
	// key is what the file was read as: the Bot as interface 1 states it, or the file's content where
	// it holds no Bot. A slot whose key is unchanged is left as it is.
	key string
	// stop ends the part and waits for it; nil where none runs.
	stop func()
}

// verdict is what one file of the directory asks for: a part running bot, or none and why.
type verdict struct {
	key     string
	bot     *v1alpha1.Bot
	reason  Reason
	message string
}

// reload reads the directory again and starts, stops and restarts parts to match it. A directory that
// cannot be read leaves every part as it is.
func (h *host) reload(ctx context.Context) {
	o := h.options
	files, err := readBotFiles(o.BotsDir)
	if err != nil {
		o.Logger.Error("bots directory not read; keeping the bots hosted", "error", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for file, sl := range h.slots {
		if _, present := files[file]; !present {
			h.stopLocked(sl)
			delete(h.slots, file)
		}
	}
	claimed := map[string]string{}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		v := h.judge(file, files[file], claimed)
		sl, present := h.slots[file]
		if present && sl.key == v.key {
			continue
		}
		if present {
			h.stopLocked(sl)
		}
		sl = &slot{key: v.key, HostedBot: HostedBot{File: file, Since: o.Now()}}
		h.slots[file] = sl
		if v.bot == nil {
			sl.State, sl.Message = string(v.reason), v.message
			o.Logger.Warn("bot file not hosted", "file", file, "reason", v.reason, "error", v.message)
			continue
		}
		sl.Name, sl.Generation = v.bot.Name, v.bot.Generation
		h.startLocked(ctx, sl, v.bot)
	}
}

// judge reads one file's content as a Bot this host runs. claimed holds the names earlier files took.
func (h *host) judge(file string, content []byte, claimed map[string]string) verdict {
	invalid := func(format string, args ...any) verdict {
		return verdict{key: string(content), reason: ReasonBotInvalid, message: fmt.Sprintf(format, args...)}
	}
	object, err := manifest.Parse(content)
	if err != nil {
		return invalid("%v", err)
	}
	bot, ok := object.(*v1alpha1.Bot)
	if !ok {
		return invalid("holds a %s, not a Bot", object.GetObjectKind().GroupVersionKind().Kind)
	}
	if bot.Namespace == "" {
		bot.Namespace = h.options.Namespace
	}
	if bot.Namespace != h.options.Namespace {
		return invalid("Bot %s is of namespace %s, not the host's %s", bot.Name, bot.Namespace, h.options.Namespace)
	}
	if err := validBotName(bot.Name); err != nil {
		return invalid("%v", err)
	}
	if other, taken := claimed[bot.Name]; taken {
		return invalid("Bot %s is declared by %s already", bot.Name, other)
	}
	claimed[bot.Name] = file
	key, err := json.Marshal(bot)
	if err != nil {
		return invalid("%v", err)
	}

	return verdict{key: string(key), bot: bot}
}

// startLocked starts a part for bot in sl, with a status and inbox of its own. h.mu is held.
// keyOf answers what makes the key of the part of the Bot name: one key, made when first asked for.
func (h *host) keyOf(name string) func() (*ecdsa.PrivateKey, error) {
	return func() (*ecdsa.PrivateKey, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if key, held := h.keys[name]; held {
			return key, nil
		}
		key, err := NewKey()
		if err != nil {
			return nil, err
		}
		if h.keys == nil {
			h.keys = map[string]*ecdsa.PrivateKey{}
		}
		h.keys[name] = key
		return key, nil
	}
}

func (h *host) startLocked(ctx context.Context, sl *slot, bot *v1alpha1.Bot) {
	o := h.options
	part := o
	part.BotsDir, part.Namespace = "", ""
	part.Logger = o.Logger.With("bot", bot.Name)
	var err error
	if part.StatusFile, err = BotStatusFile(o.StatusFile, bot.Name); err == nil {
		err = os.MkdirAll(filepath.Dir(part.StatusFile), 0o755)
	}
	if err == nil && o.InboxDir != "" {
		if part.InboxDir, err = BotInboxDir(o.InboxDir, bot.Name); err == nil {
			err = os.MkdirAll(part.InboxDir, 0o770)
		}
	}
	if err != nil {
		h.markLocked(sl, string(ReasonFailed), err.Error())
		if h.failed != nil {
			h.failed(bot.Name, bot.Generation, ReasonFailed, err.Error())
		}
		return
	}
	sl.State = PartStarting
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	sl.stop = func() {
		cancel()
		<-done
	}
	runner := &service{options: part, started: func() { h.mark(sl, PartRunning, "") }, newKey: h.keyOf(bot.Name), binding: sl.binding}
	if h.prepare != nil {
		h.prepare(runner, bot)
	}
	failed := h.failed
	go func() {
		defer close(done)
		err := runner.runBot(ctx, bot)
		if ctx.Err() != nil {
			return
		}
		// runBot returns before ctx ends only on a start that failed.
		h.mark(sl, string(ReasonOf(err)), fmt.Sprint(err))
		if failed != nil {
			failed(bot.Name, bot.Generation, ReasonOf(err), fmt.Sprint(err))
		}
		part.Logger.Error("bot not started", "reason", ReasonOf(err), "error", err)
	}()
}

// stopLocked stops sl's part, if one runs. h.mu is held, and released while the part stops, since the
// part marks its slot.
func (h *host) stopLocked(sl *slot) {
	if sl.stop == nil {
		return
	}
	stop := sl.stop
	sl.stop = nil
	h.mu.Unlock()
	stop()
	h.mu.Lock()
	h.markLocked(sl, string(StateStopped), "")
}

func (h *host) stopAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sl := range h.slots {
		h.stopLocked(sl)
	}
}

func (h *host) mark(sl *slot, state, message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.markLocked(sl, state, message)
}

func (h *host) markLocked(sl *slot, state, message string) {
	sl.State, sl.Message, sl.Since = state, message, h.options.Now()
}

// write replaces the host's status file.
func (h *host) write(state State) error {
	h.mu.Lock()
	status := HostStatus{State: state, Heartbeat: h.options.Now(), Namespace: h.options.Namespace, Bots: []HostedBot{}, AwaitingAssignment: h.awaiting}
	for _, file := range slices.Sorted(maps.Keys(h.slots)) {
		status.Bots = append(status.Bots, h.slots[file].HostedBot)
	}
	h.mu.Unlock()

	return writeJSON(h.options.StatusFile, status)
}

// readBotFiles reads the regular files of dir, following links, skipping a name that starts with "."
// so a writer can rename a file into place.
func readBotFiles(dir string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		files[entry.Name()] = content
	}

	return files, nil
}

// ProbeHosting reads the status file at path and returns nil only while Probe would, and the host runs
// a part for every Bot it was given, each having read its Bot. A host of one runs its one part while it
// runs. Otherwise it returns an error wrapping ErrNotRunning or ErrNotHosting that says why.
func ProbeHosting(path string, now time.Time) error {
	if _, err := probe(path, now); err != nil {
		return err
	}
	bots, several, err := hostedBots(path)
	if err != nil || !several {
		return err
	}
	var status HostStatus
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &status)
	}
	if err != nil {
		return fmt.Errorf("%w: status unreadable: %w", ErrNotRunning, err)
	}
	if status.AwaitingAssignment {
		return fmt.Errorf("%w: no assignment read yet", ErrNotHosting)
	}
	var waiting []string
	for _, b := range bots {
		if b.State != PartRunning {
			waiting = append(waiting, fmt.Sprintf("%s (%s)", b.File, b.State))
		}
	}
	if len(waiting) > 0 {
		return fmt.Errorf("%w: %d of %d bot files have no running part: %s", ErrNotHosting, len(waiting), len(bots), strings.Join(waiting, ", "))
	}

	return nil
}

// ProbeBotAvailable is ProbeAvailable for the bot name. A host of several answers it from that bot's own
// status file and refuses an empty name with ErrBotNotNamed. A host of one answers it for its one bot,
// and an empty name is that bot.
func ProbeBotAvailable(path, name string, now time.Time) error {
	_, several, err := hostedBots(path)
	if err != nil {
		return err
	}
	if !several {
		status, err := probe(path, now)
		if err != nil {
			return err
		}
		if name != "" && name != status.Bot.Name {
			return fmt.Errorf("%w: the process runs bot %s, not %s", ErrNotRunning, status.Bot.Name, name)
		}

		return ProbeAvailable(path, now)
	}
	if name == "" {
		return ErrBotNotNamed
	}
	file, err := BotStatusFile(path, name)
	if err != nil {
		return err
	}

	return ProbeAvailable(file, now)
}

// hostedBots reads the status file at path and answers its bots, and whether it is a host of several's.
func hostedBots(path string) ([]HostedBot, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("%w: no status: %w", ErrNotRunning, err)
	}
	var status struct {
		Bots *[]HostedBot `json:"bots"`
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return nil, false, fmt.Errorf("%w: status unreadable: %w", ErrNotRunning, err)
	}
	if status.Bots == nil {
		return nil, false, nil
	}

	return *status.Bots, true, nil
}
