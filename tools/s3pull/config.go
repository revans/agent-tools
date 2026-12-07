package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/revans/agent-tools/apikit"
)

// tool is the name of s3pull's table in the shared config file.
const tool = "s3pull"

// starter is what `s3pull -init` adds to ~/.config/agent-tools/config.toml.
// The keys are read from GIERD_AWS_* environment variables, so the file holds no secret.
const starter = `# s3pull config. The keys can be written three ways, exactly one per field:
# the value itself, NAME_env (the name of an environment variable) or NAME_command
# (a command that prints it). Prefer _env or _command: this file then holds no secret.

default = "gierd"

[accounts.gierd]
access_key_id_env     = "GIERD_AWS_ACCESS_KEY_ID"
secret_access_key_env = "GIERD_AWS_SECRET_ACCESS_KEY"
region_env            = "GIERD_AWS_REGION"          # or region = "us-east-1"; detected from the bucket when omitted
# session_token_env   = "GIERD_AWS_SESSION_TOKEN"   # only for temporary credentials
# bucket = "my-bucket"                              # so -bucket can be left out
`

// hasField reports whether an account sets a credential field in any of its three forms.
func hasField(acct map[string]any, key string) bool {
	for _, k := range []string{key, key + "_env", key + "_command"} {
		if _, ok := acct[k]; ok {
			return true
		}
	}
	return false
}

// optField reads an optional setting written as the value, NAME_env or NAME_command.
// A missing field is "", but an _env that is set in the config and empty in the
// environment is an error, so a typo does not silently fall back to detection.
func optField(account string, acct map[string]any, key string) (string, error) {
	if !hasField(acct, key) {
		return "", nil
	}
	return apikit.ResolveSecret(account, acct, key)
}

// credsFromConfig reads one account from the shared config file (or the file named by
// configPath). The account is the named one, else the default, else the only one.
func credsFromConfig(configPath, account string) (creds, error) {
	var c creds
	cfg, err := apikit.LoadConfig(tool, configPath)
	if err != nil {
		if errors.Is(err, apikit.ErrNoConfig) {
			return c, fmt.Errorf("%w\nOr pass -creds FILE", err)
		}
		return c, err
	}
	name, acct, err := cfg.Account(account)
	if err != nil {
		return c, err
	}
	if c.key, err = apikit.ResolveSecret(name, acct, "access_key_id"); err != nil {
		return c, err
	}
	if c.secret, err = apikit.ResolveSecret(name, acct, "secret_access_key"); err != nil {
		return c, err
	}
	if hasField(acct, "session_token") {
		if c.token, err = apikit.ResolveSecret(name, acct, "session_token"); err != nil {
			return c, err
		}
	}
	if c.region, err = optField(name, acct, "region"); err != nil {
		return c, err
	}
	if c.bucket, err = optField(name, acct, "bucket"); err != nil {
		return c, err
	}
	return c, nil
}

// initConfig adds the starter [s3pull] table to the shared user config file.
func initConfig() (string, error) {
	dest := apikit.UserConfigPath(apikit.ConfigHome())
	if err := apikit.InitShared(tool, starter, dest); err != nil {
		return "", err
	}
	return filepath.Clean(dest), nil
}
