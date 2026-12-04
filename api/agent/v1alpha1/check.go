package v1alpha1

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
)

var (
	sessionPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	taskPattern    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// CheckSession returns the first rule of SES-1 that the session identifier id or spec breaks, nil
// when neither breaks one.
func CheckSession(id string, spec SessionSpec) error {
	if !sessionPattern.MatchString(id) {
		return fmt.Errorf("session %q is not a DNS label", id)
	}
	if spec.Bot.Name == "" {
		return errors.New("bot.name is empty")
	}
	if err := checkModel(spec.Model); err != nil {
		return err
	}
	names := map[string]bool{}
	for _, t := range spec.Tools {
		if t.Name == "" || names[t.Name] {
			return fmt.Errorf("tool name %q is empty or repeated", t.Name)
		}
		names[t.Name] = true
		if err := checkEndpoint("tool "+t.Name, t.URL, t.TokenFile); err != nil {
			return err
		}
		if err := checkTrust("tool "+t.Name, t.URL, t.TrustFile); err != nil {
			return err
		}
	}
	if spec.WorkingDir != "" && !absolute(spec.WorkingDir) {
		return fmt.Errorf("workingDir %q is not an absolute, clean path", spec.WorkingDir)
	}

	return nil
}

// Check returns the first rule of TASK-1 the request breaks, nil when it breaks none.
func (t TaskRequest) Check() error {
	if !taskPattern.MatchString(t.ID) {
		return fmt.Errorf("task id %q is not 1 to 128 of [A-Za-z0-9._-]", t.ID)
	}
	if len(t.Input) == 0 {
		return errors.New("input is empty")
	}

	return nil
}

// checkModel holds a model to the gateway's endpoint, or to none of it with the user's login
// (MODEL-1).
func checkModel(m Model) error {
	if m.UserLogin {
		if m.BaseURL != "" || m.TokenFile != "" || m.TrustFile != "" {
			return errors.New("model.userLogin is given with the gateway's baseUrl, tokenFile or trustFile")
		}

		return nil
	}
	if err := checkEndpoint("model", m.BaseURL, m.TokenFile); err != nil {
		return err
	}

	return checkTrust("model", m.BaseURL, m.TrustFile)
}

func checkEndpoint(what, rawURL, tokenFile string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%s URL %q is not an absolute http or https URL", what, rawURL)
	}
	if !absolute(tokenFile) {
		return fmt.Errorf("%s tokenFile %q is not an absolute, clean path", what, tokenFile)
	}

	return nil
}

// checkTrust refuses a trust file that is not an absolute, clean path, or is given for a URL that is
// not https (MODEL-2, TOOL-2).
func checkTrust(what, rawURL, trustFile string) error {
	if trustFile == "" {
		return nil
	}
	if !absolute(trustFile) {
		return fmt.Errorf("%s trustFile %q is not an absolute, clean path", what, trustFile)
	}
	if u, _ := url.Parse(rawURL); u.Scheme != "https" {
		return fmt.Errorf("%s trustFile is given for %q, which is not an https URL", what, rawURL)
	}

	return nil
}

func absolute(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p
}
