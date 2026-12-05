// resend manages Resend (resend.com) sending domains and API keys from the command
// line, so a new email domain can be set up without the dashboard. It is built on
// apikit: every API call is a TOML endpoint (see `resend endpoints`).
package main

import (
	"context"
	_ "embed"
	"net/http"

	"github.com/revans/agent-tools/apikit"
)

//go:embed endpoints.toml
var builtin string

var version = "0.1.0"

const apiBase = "https://api.resend.com"

const starter = `# resend config. Create an API key at https://resend.com/api-keys with "Full access"
# (domains need it; a "Sending access" key can only send mail). The key can be written
# three ways: api_key, api_key_env (the name of an environment variable) or
# api_key_command (a command that prints it).

default = "main"

[accounts.main]
api_key_command = "cat ~/.config/resend/token"
`

func service() *apikit.Service {
	return &apikit.Service{
		Name:      "resend",
		Summary:   "set up Resend email domains: add, read DNS records, verify, API keys",
		Version:   version,
		Starter:   starter,
		Builtin:   builtin,
		UserAgent: "agent-tools-resend/" + version,
		NewClient: newClient,
		Check:     check,
		Commands:  []*apikit.Command{domainsCommand(), domainCommand(), keysCommand(), sendCommand(), emailCommand(), webhooksCommand()},
	}
}

func newClient(name string, acct map[string]any) (*apikit.Client, error) {
	key, err := apikit.ResolveSecret(name, acct, "api_key")
	if err != nil {
		return nil, err
	}
	return &apikit.Client{
		BaseURL: apikit.OptString(acct, "base_url", apiBase),
		// The key goes in a header, never in the URL: URLs end up in logs.
		Auth:       apikit.Bearer{Token: key},
		HTTP:       &http.Client{},
		RetryLimit: 3, // Resend allows 10 requests a second per team; a 429 is retried
	}, nil
}

func check(ctx context.Context, r *apikit.Run) (any, error) {
	res, err := readCall(r, "domains_list", map[string]string{"limit": "1"})
	if err != nil {
		return nil, err
	}
	_ = res
	return map[string]any{"status": "ok", "access": "full (it can list domains)"}, nil
}

func main() { apikit.Main(service()) }
