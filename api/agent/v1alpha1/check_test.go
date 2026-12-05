package v1alpha1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/agent/v1alpha1"
)

func valid() v1alpha1.SessionSpec {
	return v1alpha1.SessionSpec{
		Bot:   v1alpha1.Bot{Name: "mira"},
		Model: v1alpha1.Model{BaseURL: "https://gateway.example", TokenFile: "/run/garam-bot/model/token"},
		Tools: []v1alpha1.Tool{{Name: "memory", URL: "http://127.0.0.1:7701/mcp", TokenFile: "/run/garam-bot/tools/memory"}},
	}
}

func codehub() v1alpha1.Service {
	return v1alpha1.Service{
		Name: v1alpha1.ServiceCodehub, URL: "https://codehub.example",
		TokenFile: v1alpha1.ServiceTokenDir + v1alpha1.ServiceCodehub + "/token",
	}
}

func TestCheckPresented_SVC2(t *testing.T) {
	spec := valid()
	spec.Services = []v1alpha1.Service{codehub()}
	require.NoError(t, v1alpha1.CheckPresented(spec, []string{v1alpha1.ServiceCodehub}), "control: a presented service")
	require.NoError(t, v1alpha1.CheckPresented(valid(), nil), "control: no service named")
	assert.Error(t, v1alpha1.CheckPresented(spec, nil), "a service the adapter does not present")
}

func TestCheckSession_SES1(t *testing.T) {
	require.NoError(t, v1alpha1.CheckSession("s", valid())) // control
	served := valid()
	served.Services = []v1alpha1.Service{codehub()}
	require.NoError(t, v1alpha1.CheckSession("s", served), "control: codehub")
	trusted := valid()
	trusted.Model.TrustFile = "/run/garam-bot/model/trust.pem"
	trusted.Tools[0].URL, trusted.Tools[0].TrustFile = "https://tools.example/memory", "/run/garam-bot/tools/memory/trust.pem"
	require.NoError(t, v1alpha1.CheckSession("s", trusted), "control: trust files for an https gateway and an https tool")
	login := valid()
	login.Model = v1alpha1.Model{UserLogin: true, Name: "a-model"}
	require.NoError(t, v1alpha1.CheckSession("s", login), "control: the user's login without a gateway")
	assert.Error(t, v1alpha1.CheckSession("S", valid()), "an identifier that is not a DNS label")
	for name, change := range map[string]func(*v1alpha1.SessionSpec){
		"the user's login with a gateway URL": func(s *v1alpha1.SessionSpec) {
			s.Model = v1alpha1.Model{UserLogin: true, BaseURL: "https://gateway.example"}
		},
		"the user's login with a token file": func(s *v1alpha1.SessionSpec) {
			s.Model = v1alpha1.Model{UserLogin: true, TokenFile: "/run/garam-bot/model/token"}
		},
		"the user's login with a trust file": func(s *v1alpha1.SessionSpec) {
			s.Model = v1alpha1.Model{UserLogin: true, TrustFile: "/run/garam-bot/model/trust.pem"}
		},
		"no model gateway":      func(s *v1alpha1.SessionSpec) { s.Model = v1alpha1.Model{} },
		"no bot name":           func(s *v1alpha1.SessionSpec) { s.Bot.Name = "" },
		"a relative model URL":  func(s *v1alpha1.SessionSpec) { s.Model.BaseURL = "/v1" },
		"a model URL of ftp":    func(s *v1alpha1.SessionSpec) { s.Model.BaseURL = "ftp://gateway.example" },
		"a relative token file": func(s *v1alpha1.SessionSpec) { s.Model.TokenFile = "token" },
		"a relative trust file": func(s *v1alpha1.SessionSpec) { s.Model.TrustFile = "trust.pem" },
		"an unclean trust file": func(s *v1alpha1.SessionSpec) { s.Model.TrustFile = "/run/garam-bot/../trust.pem" },
		"a trust file for http": func(s *v1alpha1.SessionSpec) {
			s.Model.BaseURL, s.Model.TrustFile = "http://gateway.example", "/run/garam-bot/model/trust.pem"
		},
		"an unclean token file": func(s *v1alpha1.SessionSpec) { s.Tools[0].TokenFile = "/run/../token" },
		"a relative tool trust file": func(s *v1alpha1.SessionSpec) {
			s.Tools[0].URL, s.Tools[0].TrustFile = "https://tools.example/memory", "trust.pem"
		},
		"a tool trust file for http": func(s *v1alpha1.SessionSpec) { s.Tools[0].TrustFile = "/run/garam-bot/tools/memory/trust.pem" },
		"a tool without a name":      func(s *v1alpha1.SessionSpec) { s.Tools[0].Name = "" },
		"a tool repeated":            func(s *v1alpha1.SessionSpec) { s.Tools = append(s.Tools, s.Tools[0]) },
		"a relative working dir":     func(s *v1alpha1.SessionSpec) { s.WorkingDir = "work" },
		"a service of no name in the release": func(s *v1alpha1.SessionSpec) {
			s.Services = []v1alpha1.Service{codehub()}
			s.Services[0].Name = "gitea"
		},
		"a service repeated": func(s *v1alpha1.SessionSpec) { s.Services = []v1alpha1.Service{codehub(), codehub()} },
		"a service URL of http": func(s *v1alpha1.SessionSpec) {
			s.Services = []v1alpha1.Service{codehub()}
			s.Services[0].URL = "http://codehub.example"
		},
		"a relative service token file": func(s *v1alpha1.SessionSpec) {
			s.Services = []v1alpha1.Service{codehub()}
			s.Services[0].TokenFile = "token"
		},
	} {
		spec := valid()
		change(&spec)
		assert.Error(t, v1alpha1.CheckSession("s", spec), name)
	}
}

func TestTaskRequestCheck_TASK1(t *testing.T) {
	ok := v1alpha1.TaskRequest{ID: "task-1.a_b", Input: []v1alpha1.Input{{Text: "hi"}}}
	require.NoError(t, ok.Check()) // control
	assert.Error(t, v1alpha1.TaskRequest{ID: "a/b", Input: ok.Input}.Check(), "an identifier with a slash")
	assert.Error(t, v1alpha1.TaskRequest{ID: "a"}.Check(), "no input")
}
