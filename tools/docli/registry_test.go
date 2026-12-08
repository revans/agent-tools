package main

import (
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeRegistryCred = "dop_v1_fakeregistrycredential0123456789"

var fakeRegistryAuth = base64.StdEncoding.EncodeToString([]byte(fakeRegistryCred + ":" + fakeRegistryCred))

// registries is the fake /v2/registries: one registry, two pages of repositories, one with a slash in its name.
func (f *fakeDO) registries(w http.ResponseWriter, r *http.Request, parts []string) {
	switch {
	case len(parts) == 1:
		f.writeJSON(w, 200, map[string]any{"registries": []map[string]any{{"name": "acme", "region": "nyc3", "storage_usage_bytes": 2500000}}})
	case len(parts) == 3 && parts[2] == "repositoriesV2":
		if r.URL.Query().Get("page_token") == "" {
			next := "http://" + r.Host + "/v2/registries/acme/repositoriesV2?page_token=two"
			f.writeJSON(w, 200, map[string]any{
				"repositories": []map[string]any{{"name": "web", "tag_count": 2, "manifest_count": 3}},
				"links":        map[string]any{"pages": map[string]any{"next": next}}})
			return
		}
		f.writeJSON(w, 200, map[string]any{"repositories": []map[string]any{{"name": "team/worker", "tag_count": 1}}})
	case len(parts) >= 5 && parts[2] == "repositories" && parts[len(parts)-1] == "tags":
		f.writeJSON(w, 200, map[string]any{"tags": []map[string]any{{"tag": "latest", "manifest_digest": "sha256:abc", "compressed_size_bytes": 1000000}}})
	case len(parts) == 3 && parts[2] == "docker-credentials":
		f.writeJSON(w, 200, map[string]any{"auths": map[string]any{"registry.digitalocean.com": map[string]string{"auth": fakeRegistryAuth}}})
	default:
		f.errorOut(w, 404, "not found")
	}
}

func TestRegistryLists(t *testing.T) {
	e := newEnv(t)
	e.mustRun("registry", "list")
	contain(t, e.out.String(), "acme")
	e.mustRun("registry", "repository", "list")
	for _, want := range []string{"web", "team/worker", "registry.digitalocean.com/acme/web"} {
		contain(t, e.out.String(), want)
	}
	e.mustRun("registry", "tag", "list", "team/worker")
	contain(t, e.out.String(), "latest")
	if log := strings.Join(e.fake.Log, "\n"); !strings.Contains(log, "/repositories/team%2Fworker/tags") {
		t.Errorf("the slash in the repository name was not escaped:\n%s", log)
	}
	e.expect(exitError, "registry", "repository", "list", "nonesuch")
}

func TestRegistryDockerConfig(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(t.TempDir(), "config.json")
	all := func() string { return e.out.String() + e.errb.String() }

	e.expect(exitUsage, "registry", "docker-config")
	e.expect(exitUsage, "registry", "docker-config", "--file", path, "--expiry", "2h", "--no-expiry")
	e.expect(exitRefused, "registry", "docker-config", "--file", path) // nobody to confirm
	e.mustRun("registry", "docker-config", "--file", path, "--dry-run")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a file was written without approval")
	}
	if log := strings.Join(e.fake.Log, "\n"); strings.Contains(log, "docker-credentials") {
		t.Fatal("a credential was requested without approval")
	}

	e.mustRun("registry", "docker-config", "--file", path, "--yes", "--json", "--debug")
	if s := all(); strings.Contains(s, fakeRegistryCred) || strings.Contains(s, fakeRegistryAuth) {
		t.Fatalf("the credential was printed:\n%s", s)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), fakeRegistryAuth) {
		t.Fatalf("file: %v %s", err, b)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	log := strings.Join(e.fake.Log, "\n")
	if !strings.Contains(log, "expiry_seconds=3600") || !strings.Contains(log, "read_write=false") {
		t.Errorf("defaults are not pull only for one hour:\n%s", log)
	}
	e.expect(exitUsage, "registry", "docker-config", "--file", path, "--yes") // will not overwrite
}
