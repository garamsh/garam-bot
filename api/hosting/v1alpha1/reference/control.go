package reference

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"time"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// Reasons the place writes for a bot a host does not report on (REP-3).
const (
	ReasonStarting     = "Starting"
	ReasonUnresponsive = "Unresponsive"
	ReasonStopped      = "Stopped"
)

// controllerURL is the interface 6 server every binding of the reference names.
const controllerURL = "https://controller.reference.invalid"

// control serves the fixture's subcommands that change or read the place, on a loopback listener of
// its own that no client of the protocol is given.
func (p *place) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /fixture", func(w http.ResponseWriter, r *http.Request) {
		var args []string
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil || len(args) == 0 {
			http.Error(w, "the body is the subcommand and its arguments, as a JSON array", http.StatusBadRequest)
			return
		}
		answer, err := p.run(args[0], args[1:])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, answer)
	})
	return mux
}

// controlled are the subcommands control serves.
var controlled = map[string]bool{
	"host": true, "restart": true, "end": true, "assign": true, "unassign": true, "availability": true,
	"clock": true, "limits": true, "activity": true, "stop-after-current": true, "start": true,
}

// InstanceAnswer is what host, restart and end print.
type InstanceAnswer struct {
	Instance string `json:"instance"`
}

// AvailabilityAnswer is what availability prints: the bot's availability as the place writes it
// (REP-3).
type AvailabilityAnswer struct {
	Available          bool   `json:"available"`
	Reason             string `json:"reason"`
	ObservedGeneration int64  `json:"observedGeneration,omitempty"`
	Message            string `json:"message,omitempty"`
}

// LimitsAnswer is what limits prints: the burst of the instance's limit, and the seconds it takes to
// give back one call (LIMIT-1).
type LimitsAnswer struct {
	InstanceBurst        int `json:"instanceBurst"`
	InstanceEverySeconds int `json:"instanceEverySeconds"`
}

// done is what a subcommand prints that answers nothing.
type done struct{}

func (p *place) run(name string, args []string) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch name {
	case "host":
		inst := &instance{id: newID(), container: newID(), running: true, changed: make(chan struct{})}
		if len(args) == 2 && args[1] == "--pc" {
			inst.pc, args = true, args[:1]
		}
		switch {
		case len(args) == 1 && args[0] == "--none":
		case len(args) == 1 && args[0] != "":
			inst.namespace = args[0]
		default:
			return nil, errors.New("host takes NAMESPACE and --pc, or --none")
		}
		inst.bots, inst.reports = map[string]assigned{}, map[string]report{}
		inst.activity, inst.draining = map[string]*activity{}, map[string]bool{}
		p.instances[inst.id] = inst
		return InstanceAnswer{Instance: inst.id}, nil
	case "restart", "end":
		if len(args) != 1 {
			return nil, fmt.Errorf("%s takes INSTANCE", name)
		}
		inst, ok := p.instances[args[0]]
		if !ok {
			return nil, errors.New("no such instance")
		}
		inst.stopped(p.clock())
		if name == "end" {
			inst.running = false
			delete(p.instLimits, inst.id)
		} else {
			// The new container has reported nothing yet, and pins its key anew (PIN-1).
			inst.container = newID()
			inst.reports = map[string]report{}
		}
		return InstanceAnswer{Instance: inst.id}, nil
	case "assign":
		return p.assign(args)
	case "unassign":
		inst, err := p.host(name, args)
		if err != nil {
			return nil, err
		}
		inst.remove(args[1], p.clock())
		return done{}, nil
	case "activity":
		inst, err := p.host(name, args)
		if err != nil {
			return nil, err
		}
		return inst.activityOf(args[1]).tasks, nil
	case "stop-after-current", "start":
		inst, err := p.host(name, args)
		if err != nil {
			return nil, err
		}
		bot := args[1]
		if _, ok := inst.bots[bot]; !ok {
			return nil, errors.New("the instance is assigned no such bot")
		}
		switch draining := name == "stop-after-current"; {
		case draining && inst.activityOf(bot).current == "":
			inst.remove(bot, p.clock())
		case draining != inst.draining[bot]:
			inst.draining[bot] = draining
			inst.change()
		}
		return done{}, nil
	case "availability":
		inst, err := p.host(name, args)
		if err != nil {
			return nil, err
		}
		if _, ok := inst.bots[args[1]]; !ok {
			return nil, errors.New("the instance is assigned no such bot")
		}
		return p.availability(inst, args[1]), nil
	case "clock":
		flags := flag.NewFlagSet("clock", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		advance := flags.Duration("advance", 0, "")
		if err := flags.Parse(args); err != nil {
			return nil, errors.New("clock takes --advance DURATION")
		}
		p.offset += *advance
		return done{}, nil
	case "limits":
		if len(args) != 0 {
			return nil, errors.New("limits takes no argument")
		}
		return LimitsAnswer{InstanceBurst: instanceBurst, InstanceEverySeconds: int(instanceEvery / time.Second)}, nil
	}
	return nil, fmt.Errorf("unknown subcommand %q", name)
}

// host answers the host instance args name first, of a subcommand taking INSTANCE NAME. The caller
// holds mu.
func (p *place) host(subcommand string, args []string) (*instance, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("%s takes INSTANCE NAME", subcommand)
	}
	inst, ok := p.instances[args[0]]
	if !ok || inst.namespace == "" {
		return nil, errors.New("no such host instance")
	}
	return inst, nil
}

// assign assigns a Bot of the host's namespace to it, or assigns it again changed, as the place's
// scheduling does. A Bot with --binding is one that controller declared. The caller holds mu.
func (p *place) assign(args []string) (any, error) {
	flags := flag.NewFlagSet("assign", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	generation := flags.Int64("generation", 1, "")
	binding := flags.String("binding", "", "")
	positional, err := parseInterleaved(flags, args)
	if err != nil || *generation < 1 {
		return nil, errors.New("assign takes INSTANCE NAME, --generation N and --binding NAME")
	}
	inst, err := p.host("assign", positional)
	if err != nil {
		return nil, err
	}
	name := positional[1]
	owner := string(declaration.OwnerCluster)
	if *binding != "" {
		owner = *binding
	}
	bot, err := json.Marshal(map[string]any{
		"apiVersion": declaration.GroupVersion.String(), "kind": "Bot",
		"metadata": map[string]any{
			"name": name, "namespace": inst.namespace, "generation": *generation,
			"labels": map[string]string{declaration.LabelManagedBy: owner},
		},
		"spec": map[string]any{
			"persona": map[string]any{"role": "A Bot the hosting reference assigns."},
			"agent":   map[string]any{"harness": "reference"},
		},
	})
	if err != nil {
		return nil, err
	}
	a := assigned{bot: bot}
	if *binding != "" {
		if a.binding, err = json.Marshal(daemon.Binding{
			Name: *binding, BotTokenURL: controllerURL + "/" + *binding, Trust: p.trust,
		}); err != nil {
			return nil, err
		}
	}
	inst.bots[name] = a
	inst.change()
	return done{}, nil
}

// availability is the bot's availability as the place writes it from the host's reports (REP-3). The
// caller holds mu.
func (p *place) availability(inst *instance, name string) AvailabilityAnswer {
	latest, reported := inst.reports[name]
	switch {
	case !inst.running:
		return AvailabilityAnswer{Reason: ReasonStopped}
	case !reported:
		return AvailabilityAnswer{Reason: ReasonStarting}
	case p.clock().Sub(latest.taken) > v1alpha1.ReportStale:
		return AvailabilityAnswer{Reason: ReasonUnresponsive}
	}
	return AvailabilityAnswer{
		Available: latest.body.Available, Reason: latest.body.Reason,
		ObservedGeneration: latest.body.ObservedGeneration, Message: latest.body.Message,
	}
}

// newRoot makes a self-signed P-256 root, as PEM, valid a year from now: the root every binding of
// the reference names for its controller. The reference has no controller, so no certificate chains
// to it.
func newRoot(now time.Time) (string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "hosting reference controller root"},
		NotBefore: now, NotAfter: now.AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}
