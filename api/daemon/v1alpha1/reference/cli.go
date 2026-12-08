package reference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

const usage = `usage: daemon-reference --dir DIR <subcommand> [arguments]

  serve [--namespace NAMESPACE] [--login-uid UID]
  file-object FILE
  file-binding FILE
  workspace put FILE
  workspace delete NAME
  restart
  task start BOT SUMMARY
  task end BOT OUTCOME [--link URL] [--ago DURATION]
  credential AUDIENCE [--lifetime DURATION]
  login check HARNESS STATE
  login url HARNESS URL
  login code HARNESS
  denied-socket
  controller-socket
`

// The paths under --dir that serve creates.
const (
	// SocketFile is the API's socket, in a directory of its own.
	SocketFile = "run/api.sock"
	// DeniedSocketFile is a socket serving the same place to no peer at all (T-4).
	DeniedSocketFile = "denied/api.sock"
	// ControllerSocketFile is a socket serving the same place to an admitted peer that is not a uid
	// the place names as its login's, so its login routes are refused (T-5).
	ControllerSocketFile = "controller/api.sock"
	// ControlFile is the socket the fixture subcommands reach the serving process at.
	ControlFile = "control.sock"
)

// controllerOwner is the uid the controller socket names as the place's owner: not the daemon's own,
// so the daemon's account is refused a login (T-5).
func controllerOwner() int { return os.Getuid() + 1 }

// Main runs one subcommand: serve, or a fixture subcommand printing its answer as JSON. It answers the
// process's exit status.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("daemon-reference", flag.ContinueOnError)
	global.SetOutput(stderr)
	dir := global.String("dir", "", "the directory serve and the fixture subcommands share")
	if err := global.Parse(args); err != nil || *dir == "" || global.NArg() == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	name, rest := global.Arg(0), global.Args()[1:]
	var answer any
	var err error
	switch name {
	case "serve":
		err = serve(ctx, *dir, rest, stdout, stderr)
	case "file-object":
		answer, err = sendFile(ctx, *dir, rest, http.MethodPost, "/file-object")
	case "file-binding":
		answer, err = sendFile(ctx, *dir, rest, http.MethodPost, "/file-binding")
	case "workspace":
		answer, err = workspace(ctx, *dir, rest)
	case "task":
		answer, err = task(ctx, *dir, rest)
	case "restart":
		answer, err = noArguments(ctx, *dir, rest, "restart")
	case "credential":
		answer, err = credential(ctx, *dir, rest)
	case "login":
		answer, err = loginFixture(ctx, *dir, rest)
	case "denied-socket":
		if len(rest) > 0 {
			err = usageError("denied-socket takes no arguments")
		} else {
			answer = Socket{Socket: filepath.Join(*dir, DeniedSocketFile)}
		}
	case "controller-socket":
		if len(rest) > 0 {
			err = usageError("controller-socket takes no arguments")
		} else {
			answer = Socket{Socket: filepath.Join(*dir, ControllerSocketFile), Owner: controllerOwner()}
		}
	default:
		err = usageError(fmt.Sprintf("unknown subcommand %q", name))
	}
	var usageErr usageError
	switch {
	case errors.As(err, &usageErr):
		_, _ = fmt.Fprintf(stderr, "%s\n%s", usageErr, usage)
		return 2
	case err != nil:
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	case answer != nil:
		_ = json.NewEncoder(stdout).Encode(answer)
	}
	return 0
}

// usageError is a command line Main cannot run.
type usageError string

func (e usageError) Error() string { return string(e) }

// Socket is serve's ready line, and the denied-socket and controller-socket subcommands' answer. Owner
// is the uid the controller socket names as the place's owner, and absent elsewhere.
type Socket struct {
	Socket string `json:"socket"`
	Owner  int    `json:"owner,omitempty"`
}

// uids is a repeatable --login-uid: the uids a place names as its login's (T-5).
type uids []int

func (u *uids) String() string { return fmt.Sprint(*u) }

func (u *uids) Set(value string) error {
	uid, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("%q is not a uid", value)
	}
	*u = append(*u, uid)
	return nil
}

// Done is the answer of a fixture subcommand that changes the place.
type Done struct {
	Done bool `json:"done"`
}

// CodeAnswer is what the login code subcommand prints: the code the stand-in harness takes.
type CodeAnswer struct {
	Code string `json:"code"`
}

// CredentialAnswer is what the credential subcommand prints.
type CredentialAnswer struct {
	Credential string `json:"credential"`
}

func serve(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	namespace := flags.String("namespace", "default", "the one namespace the place holds")
	login := &uids{}
	flags.Var(login, "login-uid", "a uid the place names as its login's (T-5); repeatable")
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		return usageError("serve takes only --namespace and --login-uid")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	// The uids the place names as its login's (T-5). A place that names none keeps no login, whatever
	// account the daemon runs as; the conformance fixture names the person's uid.
	server := New(Options{Namespace: *namespace, Admitted: []int{os.Getuid()}, Owners: []int(*login)})
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for _, file := range []string{SocketFile, DeniedSocketFile, ControllerSocketFile, ControlFile} {
		l, err := v1alpha1.Listen(filepath.Join(dir, file), -1)
		if err != nil {
			return err
		}
		listeners = append(listeners, l)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The denied socket admits nobody; the controller socket admits the same peer as the API socket
	// but names another uid as the place's owner, so the daemon's account is refused its login (T-5).
	handlers := []http.Handler{
		server.Handler(), server.handler(nil, nil), server.handler(server.opts.Admitted, []int{controllerOwner()}), server.control(),
	}
	failed := make(chan error, len(handlers))
	for i, h := range handlers {
		go func() { failed <- Serve(ctx, listeners[i], h) }()
	}
	if err := json.NewEncoder(stdout).Encode(Socket{Socket: filepath.Join(dir, SocketFile)}); err != nil {
		return fmt.Errorf("print the ready line: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

// control serves the fixture subcommands, to the serving account alone.
func (s *Server) control() http.Handler {
	mux := http.NewServeMux()
	done := func(w http.ResponseWriter, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer(w, http.StatusOK, Done{Done: true})
	}
	mux.HandleFunc("POST /file-object", func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err == nil {
			err = s.AddFile(data)
		}
		done(w, err)
	})
	mux.HandleFunc("POST /file-binding", func(w http.ResponseWriter, r *http.Request) {
		var b v1alpha1.Binding
		err := json.NewDecoder(r.Body).Decode(&b)
		if err == nil {
			err = s.AddFileBinding(b)
		}
		done(w, err)
	})
	mux.HandleFunc("PUT /workspace", func(w http.ResponseWriter, r *http.Request) {
		var ws v1alpha1.Workspace
		err := json.NewDecoder(r.Body).Decode(&ws)
		if err == nil {
			err = s.PutWorkspace(ws)
		}
		done(w, err)
	})
	mux.HandleFunc("DELETE /workspace/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.DeleteWorkspace(r.PathValue("name"))
		done(w, nil)
	})
	mux.HandleFunc("POST /task/start", func(w http.ResponseWriter, r *http.Request) {
		done(w, s.StartTask(r.URL.Query().Get("bot"), r.URL.Query().Get("summary")))
	})
	mux.HandleFunc("POST /task/end", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var links []v1alpha1.Link
		for _, link := range q["link"] {
			links = append(links, v1alpha1.Link{URL: link})
		}
		ago, err := time.ParseDuration(q.Get("ago"))
		if err == nil {
			err = s.EndTask(q.Get("bot"), q.Get("outcome"), links, ago)
		}
		done(w, err)
	})
	mux.HandleFunc("POST /login/check", func(w http.ResponseWriter, r *http.Request) {
		done(w, s.CheckLogin(r.URL.Query().Get("harness"), r.URL.Query().Get("state")))
	})
	mux.HandleFunc("POST /login/url", func(w http.ResponseWriter, r *http.Request) {
		done(w, s.SetLoginURL(r.URL.Query().Get("harness"), r.URL.Query().Get("url")))
	})
	mux.HandleFunc("POST /login/code", func(w http.ResponseWriter, r *http.Request) {
		code, err := s.LoginCode(r.URL.Query().Get("harness"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer(w, http.StatusOK, CodeAnswer{Code: code})
	})
	mux.HandleFunc("POST /restart", func(w http.ResponseWriter, _ *http.Request) {
		s.Restart()
		done(w, nil)
	})
	mux.HandleFunc("POST /credential", func(w http.ResponseWriter, r *http.Request) {
		life, err := time.ParseDuration(r.URL.Query().Get("lifetime"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		credential, err := s.Credential(r.URL.Query().Get("audience"), life)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer(w, http.StatusOK, CredentialAnswer{Credential: credential})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !v1alpha1.Admitted(r.Context(), []int{os.Getuid()}) {
			http.Error(w, "the peer's uid is not admitted", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// call sends one request to the serving process's control socket and decodes its answer into v.
func call(ctx context.Context, dir, method, path string, body []byte, v any) error {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, ControlFile))
		},
	}}
	request, err := http.NewRequestWithContext(ctx, method, "http://control"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("reach the serving process: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: %s", method, path, strings.TrimSpace(string(data)))
	}
	return json.Unmarshal(data, v)
}

func sendFile(ctx context.Context, dir string, args []string, method, path string) (any, error) {
	if len(args) != 1 {
		return nil, usageError(strings.TrimPrefix(path, "/") + " takes FILE")
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return nil, err
	}
	var answer Done
	err = call(ctx, dir, method, path, data, &answer)
	return answer, err
}

func workspace(ctx context.Context, dir string, args []string) (any, error) {
	switch {
	case len(args) == 2 && args[0] == "put":
		return sendFile(ctx, dir, args[1:], http.MethodPut, "/workspace")
	case len(args) == 2 && args[0] == "delete":
		var answer Done
		err := call(ctx, dir, http.MethodDelete, "/workspace/"+url.PathEscape(args[1]), nil, &answer)
		return answer, err
	}
	return nil, usageError("workspace takes put FILE or delete NAME")
}

func task(ctx context.Context, dir string, args []string) (any, error) {
	const form = "task takes start BOT SUMMARY or end BOT OUTCOME [--link URL] [--ago DURATION]"
	var answer Done
	switch {
	case len(args) == 3 && args[0] == "start":
		query := url.Values{"bot": {args[1]}, "summary": {args[2]}}
		err := call(ctx, dir, http.MethodPost, "/task/start?"+query.Encode(), nil, &answer)
		return answer, err
	case len(args) >= 3 && args[0] == "end":
		flags := flag.NewFlagSet("task end", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		link := flags.String("link", "", "")
		ago := flags.Duration("ago", 0, "")
		if err := flags.Parse(args[3:]); err != nil || flags.NArg() > 0 {
			return nil, usageError(form)
		}
		query := url.Values{"bot": {args[1]}, "outcome": {args[2]}, "ago": {ago.String()}}
		if *link != "" {
			query.Set("link", *link)
		}
		err := call(ctx, dir, http.MethodPost, "/task/end?"+query.Encode(), nil, &answer)
		return answer, err
	}
	return nil, usageError(form)
}

func noArguments(ctx context.Context, dir string, args []string, name string) (any, error) {
	if len(args) > 0 {
		return nil, usageError(name + " takes no arguments")
	}
	var answer Done
	err := call(ctx, dir, http.MethodPost, "/"+name, nil, &answer)
	return answer, err
}

func credential(ctx context.Context, dir string, args []string) (any, error) {
	flags := flag.NewFlagSet("credential", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	lifetime := flags.Duration("lifetime", 10*time.Minute, "")
	var positional []string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return nil, usageError("credential takes AUDIENCE and --lifetime")
		}
		if args = flags.Args(); len(args) > 0 {
			positional, args = append(positional, args[0]), args[1:]
		}
	}
	if len(positional) != 1 {
		return nil, usageError("credential takes AUDIENCE and --lifetime")
	}
	query := url.Values{"audience": {positional[0]}, "lifetime": {lifetime.String()}}
	var answer CredentialAnswer
	err := call(ctx, dir, http.MethodPost, "/credential?"+query.Encode(), nil, &answer)
	return answer, err
}

func loginFixture(ctx context.Context, dir string, args []string) (any, error) {
	switch {
	case len(args) == 3 && args[0] == "check":
		var answer Done
		err := call(ctx, dir, http.MethodPost, "/login/check?"+url.Values{"harness": {args[1]}, "state": {args[2]}}.Encode(), nil, &answer)
		return answer, err
	case len(args) == 3 && args[0] == "url":
		var answer Done
		err := call(ctx, dir, http.MethodPost, "/login/url?"+url.Values{"harness": {args[1]}, "url": {args[2]}}.Encode(), nil, &answer)
		return answer, err
	case len(args) == 2 && args[0] == "code":
		var answer CodeAnswer
		err := call(ctx, dir, http.MethodPost, "/login/code?"+url.Values{"harness": {args[1]}}.Encode(), nil, &answer)
		return answer, err
	}
	return nil, usageError("login takes check HARNESS STATE, url HARNESS URL or code HARNESS")
}
