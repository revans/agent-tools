package main

// Container registry: `registry list`, `registry repository list`, `registry tag list` and
// `registry docker-config`. Repositories appear when an image is pushed, so there is nothing to create, and
// docli cannot tell which ones it "made", so it deletes none of them.
//
// The docker config holds a credential. It is handled like a password: never printed, never in --json, written
// only to a 0600 file the person names.

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/digitalocean/godo"
)

const registryUsage = "usage: docli registry list | repository list [REGISTRY] | tag list REPOSITORY [--registry R] | docker-config [REGISTRY] --file PATH"

func (a *App) cmdRegistry(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "list":
			return a.registryList(args[1:])
		case "docker-config":
			return a.registryDockerConfig(args[1:])
		}
	}
	if len(args) > 1 {
		switch args[0] + " " + args[1] {
		case "repository list":
			return a.repositoryList(args[2:])
		case "tag list":
			return a.registryTagList(args[2:])
		}
	}
	return usagef("%s (try: docli help registry)", registryUsage)
}

// pickRegistry returns the named registry, or the only one when no name was given.
func (r *Run) pickRegistry(name string) (string, error) {
	regs, err := r.Cloud.ListRegistries(r.Ctx)
	if err != nil {
		return "", err
	}
	var names []string
	for _, g := range regs {
		if g.Name == name {
			return name, nil
		}
		names = append(names, g.Name)
	}
	switch {
	case len(names) == 0:
		return "", fmt.Errorf("this account has no container registry. Make one in the control panel")
	case name != "":
		return "", fmt.Errorf("no registry named %q. This account has: %s", name, strings.Join(names, ", "))
	case len(names) > 1:
		return "", usagef("this account has several registries; name one of: %s", strings.Join(names, ", "))
	}
	return names[0], nil
}

type registryJSON struct {
	Name         string `json:"name"`
	Region       string `json:"region"`
	StorageBytes uint64 `json:"storage_bytes"`
	CreatedAt    string `json:"created_at"`
}

type repositoryJSON struct {
	Registry  string `json:"registry"`
	Name      string `json:"name"`
	Image     string `json:"image"`
	Tags      uint64 `json:"tags"`
	Manifests uint64 `json:"manifests"`
	UpdatedAt string `json:"updated_at"`
}

type registryTagJSON struct {
	Tag       string `json:"tag"`
	Digest    string `json:"digest"`
	SizeBytes uint64 `json:"compressed_size_bytes"`
	UpdatedAt string `json:"updated_at"`
}

type dockerConfigJSON struct {
	Registry  string `json:"registry"`
	File      string `json:"file"`
	ReadWrite bool   `json:"read_write"`
	Expires   string `json:"expires_in"` // "never" when no expiry was asked for
}

func rfc3339OrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func megabytes(n uint64) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }

func (a *App) registryList(args []string) error {
	fs, g := a.newFlags("registry list")
	pos, err := a.parseFlags(fs, args, "registry list")
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("usage: docli registry list")
	}
	r, err := a.start(*g)
	if err != nil {
		return err
	}
	regs, err := r.Cloud.ListRegistries(r.Ctx)
	if err != nil {
		return err
	}
	out := []registryJSON{}
	var rows [][]string
	for _, x := range regs {
		v := registryJSON{x.Name, x.Region, x.StorageUsageBytes, rfc3339OrEmpty(x.CreatedAt)}
		out = append(out, v)
		rows = append(rows, []string{v.Name, orDash(v.Region), megabytes(v.StorageBytes), orDash(v.CreatedAt)})
	}
	if g.JSON {
		return r.printJSON(out)
	}
	printTable(a.Stdout, []string{"NAME", "REGION", "STORAGE", "CREATED"}, rows)
	return nil
}

func (a *App) repositoryList(args []string) error {
	fs, g := a.newFlags("registry repository list")
	pos, err := a.parseFlags(fs, args, "registry repository list")
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usagef("usage: docli registry repository list [REGISTRY]")
	}
	r, err := a.start(*g)
	if err != nil {
		return err
	}
	name := ""
	if len(pos) == 1 {
		name = pos[0]
	}
	reg, err := r.pickRegistry(name)
	if err != nil {
		return err
	}
	repos, err := r.Cloud.ListRepositories(r.Ctx, reg)
	if err != nil {
		return err
	}
	out := []repositoryJSON{}
	var rows [][]string
	for _, x := range repos {
		updated := ""
		if x.LatestManifest != nil {
			updated = rfc3339OrEmpty(x.LatestManifest.UpdatedAt)
		}
		v := repositoryJSON{reg, x.Name, godo.RegistryServer + "/" + reg + "/" + x.Name, x.TagCount, x.ManifestCount, updated}
		out = append(out, v)
		rows = append(rows, []string{v.Name, fmt.Sprint(v.Tags), fmt.Sprint(v.Manifests), orDash(v.UpdatedAt), v.Image})
	}
	if g.JSON {
		return r.printJSON(out)
	}
	printTable(a.Stdout, []string{"REPOSITORY", "TAGS", "MANIFESTS", "UPDATED", "IMAGE"}, rows)
	return nil
}

func (a *App) registryTagList(args []string) error {
	fs, g := a.newFlags("registry tag list")
	regFlag := fs.String("registry", "", "")
	pos, err := a.parseFlags(fs, args, "registry tag list")
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: docli registry tag list REPOSITORY [--registry R]")
	}
	r, err := a.start(*g)
	if err != nil {
		return err
	}
	reg, err := r.pickRegistry(*regFlag)
	if err != nil {
		return err
	}
	tags, err := r.Cloud.ListRepositoryTags(r.Ctx, reg, pos[0])
	if err != nil {
		return err
	}
	out := []registryTagJSON{}
	var rows [][]string
	for _, x := range tags {
		v := registryTagJSON{x.Tag, x.ManifestDigest, x.CompressedSizeBytes, rfc3339OrEmpty(x.UpdatedAt)}
		out = append(out, v)
		rows = append(rows, []string{v.Tag, megabytes(v.SizeBytes), orDash(v.UpdatedAt), v.Digest})
	}
	if g.JSON {
		return r.printJSON(out)
	}
	printTable(a.Stdout, []string{"TAG", "COMPRESSED", "UPDATED", "DIGEST"}, rows)
	return nil
}

// rememberDockerSecrets registers every credential inside a docker config, raw and decoded, for scrubbing.
func (a *App) rememberDockerSecrets(cfg []byte) error {
	var doc struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	// the parse error is dropped on purpose: it can quote the input
	if json.Unmarshal(cfg, &doc) != nil || len(doc.Auths) == 0 {
		return fmt.Errorf("DigitalOcean's answer is not a docker config with a credential in it")
	}
	for _, v := range doc.Auths {
		a.rememberSecret(v.Auth)
		if dec, err := base64.StdEncoding.DecodeString(v.Auth); err == nil {
			a.rememberSecret(string(dec))
			if user, pass, ok := strings.Cut(string(dec), ":"); ok {
				a.rememberSecret(user)
				a.rememberSecret(pass)
			}
		}
	}
	return nil
}

func (a *App) registryDockerConfig(args []string) error {
	fs, g := a.newFlags("registry docker-config")
	file := fs.String("file", "", "")
	force := fs.Bool("force", false, "")
	write := fs.Bool("write", false, "")
	expiry := fs.Duration("expiry", time.Hour, "")
	noExpiry := fs.Bool("no-expiry", false, "")
	pos, err := a.parseFlags(fs, args, "registry docker-config")
	if err != nil {
		return err
	}
	if len(pos) > 1 || *file == "" {
		return usagef("usage: docli registry docker-config [REGISTRY] --file PATH [--write] [--expiry 1h | --no-expiry] [--force]")
	}
	expirySet := false
	fs.Visit(func(f *flag.Flag) { expirySet = expirySet || f.Name == "expiry" })
	if *noExpiry && expirySet {
		return usagef("give --expiry or --no-expiry, not both")
	}
	if !*noExpiry && *expiry < time.Second {
		return usagef("--expiry must be at least 1s")
	}
	if err := checkSecretTargetFlag("--file", *file, *force); err != nil {
		return usagef("%v", err)
	}
	r, err := a.start(*g)
	if err != nil {
		return err
	}
	name := ""
	if len(pos) == 1 {
		name = pos[0]
	}
	reg, err := r.pickRegistry(name)
	if err != nil {
		return err
	}
	req := &godo.RegistryDockerCredentialsRequest{ReadWrite: *write}
	access, lasts := "pull only", expiry.String()
	if *write {
		access = "pull AND push"
	}
	p := Plan{Action: "registry.docker-config", Summary: fmt.Sprintf("make a docker credential for registry %q", reg)}
	if *noExpiry {
		lasts = "never"
		p.Warnings = []string{"this credential does not expire; anyone who gets the file can use the registry until you revoke it"}
	} else {
		secs := int(expiry.Seconds())
		req.ExpirySeconds = &secs
	}
	p.Steps = []string{"access: " + access, "expires in: " + lasts, "written to " + *file + " (mode 0600), never printed"}
	ok, err := r.Approve(p, approveOpts{})
	if !ok || err != nil {
		return err
	}
	cfg, err := r.Cloud.RegistryDockerConfig(r.Ctx, reg, req)
	if err != nil {
		return err
	}
	if err := r.rememberDockerSecrets(cfg); err != nil {
		return err
	}
	if err := writeSecretFile(*file, string(cfg), *force); err != nil {
		return err
	}
	if g.JSON {
		return r.printJSON(dockerConfigJSON{reg, *file, *write, lasts})
	}
	fmt.Fprintf(a.Stdout, "Wrote a docker config for %s to %s (mode 0600), %s, expires in %s\n", reg, *file, access, lasts)
	return nil
}
