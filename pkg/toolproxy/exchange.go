package toolproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	toolproxy "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// maxExchangeAnswer bounds an issuer's answer read.
const maxExchangeAnswer = 64 << 10

// exchanged is an exchange's token and how long its issuer says it lives, zero where it says nothing.
type exchanged struct {
	token string
	life  time.Duration
}

// exchange exchanges subject at f's issuer by RFC 8693 (FED-1). Its error never carries the subject.
func exchange(ctx context.Context, client *http.Client, f Federated, subject string) (exchanged, error) {
	form := url.Values{
		"grant_type":           {toolproxy.GrantTypeTokenExchange},
		"subject_token":        {subject},
		"subject_token_type":   {toolproxy.TokenTypeJWT},
		"audience":             {f.Audience},
		"requested_token_type": {toolproxy.TokenTypeAccessToken},
	}
	if f.Scope != "" {
		form.Set("scope", f.Scope)
	}
	tokenURL := *f.TokenURL
	// A user in the URL would be sent as Basic authentication, which FED-1 sends none of.
	tokenURL.User = nil
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return exchanged{}, errors.New("the exchange could not be made")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		// The client's error names the URL alone, never the form.
		return exchanged{}, fmt.Errorf("the issuer could not be reached: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return exchanged{}, fmt.Errorf("the issuer answered %d", response.StatusCode)
	}
	var answer toolproxy.ExchangeAnswer
	if err := json.NewDecoder(io.LimitReader(response.Body, maxExchangeAnswer)).Decode(&answer); err != nil {
		return exchanged{}, errors.New("the issuer's answer is no JSON object")
	}
	if answer.AccessToken == "" || !strings.EqualFold(answer.TokenType, "Bearer") || answer.ExpiresIn < 0 {
		return exchanged{}, errors.New("the issuer's answer is no Bearer token")
	}
	// The life is capped before it is multiplied, so no expires_in overflows a Duration.
	seconds := min(answer.ExpiresIn, int64(toolproxy.MaxTokenLife/time.Second))
	return exchanged{token: answer.AccessToken, life: time.Duration(seconds) * time.Second}, nil
}
