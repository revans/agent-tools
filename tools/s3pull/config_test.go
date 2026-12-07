package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shared puts a config file in a scratch XDG_CONFIG_HOME and returns its path.
func shared(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("S3PULL_CONFIG", "")
	dir := filepath.Join(home, "agent-tools")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInitWritesStarterThatReadsGierdVars(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("S3PULL_CONFIG", "")
	dest, err := initConfig()
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(dest)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 600", st.Mode().Perm())
	}
	if _, err := credsFromConfig("", ""); err == nil || !strings.Contains(err.Error(), "GIERD_AWS_ACCESS_KEY_ID") {
		t.Errorf("with the vars unset, the error should name GIERD_AWS_ACCESS_KEY_ID, got %v", err)
	}
	t.Setenv("GIERD_AWS_ACCESS_KEY_ID", "AKIAEXAMPLE")
	t.Setenv("GIERD_AWS_SECRET_ACCESS_KEY", "s3cret")
	t.Setenv("GIERD_AWS_REGION", "us-west-2")
	c, err := credsFromConfig("", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.key != "AKIAEXAMPLE" || c.secret != "s3cret" || c.token != "" || c.region != "us-west-2" {
		t.Errorf("got %+v", c)
	}
	if _, err := initConfig(); err == nil {
		t.Error("a second init must not overwrite the table")
	}
}

func TestAccountsRegionBucketAndToken(t *testing.T) {
	shared(t, `
[s3pull]
default = "a"
[s3pull.accounts.a]
access_key_id = "KA"
secret_access_key_command = "echo SA"
session_token_env = "TOK"
region_env = "REG"
bucket = "bk"
[s3pull.accounts.b]
access_key_id = "KB"
secret_access_key = "SB"
`, 0o600)
	t.Setenv("TOK", "tt")
	t.Setenv("REG", "eu-west-1")
	c, err := credsFromConfig("", "")
	if err != nil {
		t.Fatal(err)
	}
	want := creds{key: "KA", secret: "SA", token: "tt", region: "eu-west-1", bucket: "bk"}
	if c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
	c, err = credsFromConfig("", "b")
	if err != nil || c.key != "KB" || c.token != "" {
		t.Errorf("account b: %+v %v", c, err)
	}
	if _, err := credsFromConfig("", "nope"); err == nil {
		t.Error("an unknown account must fail")
	}
}

func TestSharedFileOthersCanReadIsRefused(t *testing.T) {
	shared(t, "[s3pull]\n[s3pull.accounts.a]\naccess_key_id=\"k\"\nsecret_access_key=\"s\"\n", 0o644)
	if _, err := credsFromConfig("", ""); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("want a chmod 600 error, got %v", err)
	}
}

func TestNoConfigSaysHowToProceed(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("S3PULL_CONFIG", "")
	t.Chdir(t.TempDir())
	_, err := credsFromConfig("", "")
	if err == nil || !strings.Contains(err.Error(), "-creds") {
		t.Errorf("got %v", err)
	}
}
