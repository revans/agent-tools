package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/revans/agent-tools/apikit"
)

var (
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

	regions = []string{"us-east-1", "eu-west-1", "sa-east-1", "ap-northeast-1"}

	// pollEvery is how often `domain verify --wait` re-reads the domain; tests shorten it.
	pollEvery = 10 * time.Second
)

// ---- small helpers ----

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func list(data any) []map[string]any {
	l, _ := data.([]any)
	out := make([]map[string]any, 0, len(l))
	for _, e := range l {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func oneOf(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func flagsSet(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

var commonFlags = map[string]bool{"account": true, "config": true, "dry-run": true, "debug": true, "max-safety": true, "pretty": true}

// onlyFlags refuses a flag that does not belong to the subcommand rather than
// ignoring it and doing something other than what was asked.
func onlyFlags(cmd, sub string, set map[string]bool, allowed ...string) error {
	for f := range set {
		if !commonFlags[f] && !oneOf(allowed, f) {
			return apikit.Usage("%s %s does not take --%s", cmd, sub, f)
		}
	}
	return nil
}

// explain adds the likely cause to the statuses people hit first.
func explain(err error) error {
	var he *apikit.HTTPError
	if !errors.As(err, &he) {
		return err
	}
	switch he.Status {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w (hint: Resend did not accept the key, or it is a \"Sending access\" key, which can only send mail; domains and keys need a \"Full access\" key. `resend check` tests it)", err)
	case http.StatusForbidden:
		return fmt.Errorf("%w (hint: the key is not allowed to do this; check it on https://resend.com/api-keys)", err)
	}
	return err
}

// readCall runs a read endpoint for real even under --dry-run: a dry run shows
// the write it would make, and to show it correctly the lookups before it (a
// domain's id, the key about to go) must actually happen.
func readCall(r *apikit.Run, endpoint string, params map[string]string) (*apikit.Result, error) {
	reg, err := r.Registry()
	if err != nil {
		return nil, err
	}
	ep, ok := reg.Get(endpoint)
	if !ok || ep.Safety != apikit.SafetyRead {
		return nil, fmt.Errorf("internal: %q is not a read endpoint", endpoint)
	}
	c, err := r.Client()
	if err != nil {
		return nil, err
	}
	rc := *c
	rc.DryRun = false
	res, err := rc.Call(r.Ctx, ep, params, 1)
	if err != nil {
		return nil, explain(err)
	}
	return res, nil
}

func requireDestructive(r *apikit.Run, what string) error {
	c, err := r.Client()
	if err != nil {
		return err
	}
	if apikit.SafetyRank(c.MaxSafety) < apikit.SafetyRank(apikit.SafetyDestructive) {
		return fmt.Errorf("%s cannot be undone: it only runs with an explicit --max-safety destructive", what)
	}
	return nil
}

// ---- domains ----

func normalizeDomain(s string) (string, error) {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
	if !domainRe.MatchString(n) {
		return "", apikit.Usage("%q is not a domain name such as example.com or mail.example.com", s)
	}
	return n, nil
}

type domainRef struct{ ID, Name string }

// findDomain looks a domain up by name. A miss is not an error here: add uses it
// to stay idempotent.
func findDomain(r *apikit.Run, name string) (map[string]any, error) {
	res, err := readCall(r, "domains_list", nil)
	if err != nil {
		return nil, err
	}
	for _, d := range list(res.Data) {
		if strings.EqualFold(str(d, "name"), name) {
			return d, nil
		}
	}
	return nil, nil
}

// resolveDomain turns a domain name or a domain id into an id. Acting on a guess
// is how a change lands on the wrong domain, so a name that matches nothing is an error.
func resolveDomain(r *apikit.Run, ref string) (domainRef, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return domainRef{}, apikit.Usage("a domain is required (a name such as example.com, or a domain id)")
	}
	if uuidRe.MatchString(ref) {
		return domainRef{ID: strings.ToLower(ref)}, nil
	}
	name, err := normalizeDomain(ref)
	if err != nil {
		return domainRef{}, err
	}
	d, err := findDomain(r, name)
	if err != nil {
		return domainRef{}, err
	}
	if d == nil {
		return domainRef{}, fmt.Errorf("no domain named %q on this Resend team (`resend domains` lists them; `resend domain add %s` creates it)", name, name)
	}
	return domainRef{ID: str(d, "id"), Name: str(d, "name")}, nil
}

func recordViews(d map[string]any) []map[string]any {
	out := []map[string]any{}
	rs, _ := d["records"].([]any)
	for _, e := range rs {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		v := map[string]any{}
		for _, k := range []string{"record", "type", "name", "value", "priority", "ttl", "status"} {
			if x, ok := m[k]; ok && x != nil && x != "" {
				v[k] = x
			}
		}
		out = append(out, v)
	}
	return out
}

func domainView(d map[string]any, withRecords bool) map[string]any {
	v := map[string]any{}
	for _, k := range []string{"id", "name", "status", "region", "capabilities", "open_tracking", "click_tracking", "tls", "tracking_subdomain", "created_at"} {
		if x, ok := d[k]; ok && x != nil && x != "" {
			v[k] = x
		}
	}
	if withRecords {
		v["records"] = recordViews(d)
	}
	return v
}

var domainStatuses = []string{"not_started", "pending", "verified", "partially_verified", "partially_failed", "failed"}

func domainsCommand() *apikit.Command {
	var status string
	return &apikit.Command{
		Name:    "domains",
		Summary: "list the team's domains: name, id, status, region",
		Usage:   "domains [--status verified]",
		Setup: func(fs *flag.FlagSet) {
			fs.StringVar(&status, "status", "", "only domains in this status: "+strings.Join(domainStatuses, ", ")+" (verified = set up and ready to send)")
		},
		Run: func(r *apikit.Run) (any, error) {
			if len(r.Args) != 0 {
				return nil, apikit.Usage("domains takes no arguments")
			}
			if status != "" && !oneOf(domainStatuses, status) {
				return nil, apikit.Usage("--status must be one of %s", strings.Join(domainStatuses, ", "))
			}
			res, err := readCall(r, "domains_list", nil)
			if err != nil {
				return nil, err
			}
			out := []map[string]any{}
			for _, d := range list(res.Data) {
				if status == "" || str(d, "status") == status {
					out = append(out, domainView(d, false))
				}
			}
			return map[string]any{"domains": out, "count": len(out)}, nil
		},
	}
}

type domainFlags struct {
	region, tls, tracking, returnPath string
	open, click                       bool
	wait                              time.Duration
}

func domainCommand() *apikit.Command {
	var f domainFlags
	return &apikit.Command{
		Name:    "domain",
		Summary: "add a domain, read the DNS records it needs, verify it, change or delete it",
		Usage: `domain add NAME [--region us-east-1] [--tls enforced] [--open-tracking] [--click-tracking] [--tracking-subdomain links] [--return-path send]
       domain records NAME           the DNS records to publish, with each one's status
       domain get NAME               the domain and its records
       domain verify NAME [--wait 10m]   ask Resend to check DNS; --wait polls until verified or failed
       domain update NAME [--tls T] [--open-tracking=false] [--click-tracking=false] [--tracking-subdomain S]
       domain delete NAME            (needs --max-safety destructive)
NAME is a domain name (example.com) or a domain id.`,
		Setup: func(fs *flag.FlagSet) {
			fs.StringVar(&f.region, "region", "", "add: us-east-1, eu-west-1, sa-east-1 or ap-northeast-1 (Resend's default is us-east-1; fixed once created)")
			fs.StringVar(&f.tls, "tls", "", "opportunistic or enforced")
			fs.StringVar(&f.tracking, "tracking-subdomain", "", "subdomain for tracking links, e.g. links")
			fs.StringVar(&f.returnPath, "return-path", "", "add: subdomain for the Return-Path (Resend's default is send)")
			fs.BoolVar(&f.open, "open-tracking", false, "track opens")
			fs.BoolVar(&f.click, "click-tracking", false, "track clicks")
			fs.DurationVar(&f.wait, "wait", 0, "verify: keep checking for up to this long, e.g. 10m")
		},
		Run: func(r *apikit.Run) (any, error) {
			if len(r.Args) == 0 {
				return nil, apikit.Usage("domain needs a subcommand: add, records, get, verify, update or delete")
			}
			set := flagsSet(r.FS)
			sub := r.Args[0]
			if len(r.Args) != 2 {
				return nil, apikit.Usage("domain %s needs one NAME (a domain name or id)", sub)
			}
			switch sub {
			case "add":
				return domainAdd(r, &f, set)
			case "records", "get":
				return domainGet(r, sub, set)
			case "verify":
				return domainVerify(r, &f, set)
			case "update":
				return domainUpdate(r, &f, set)
			case "delete":
				return domainDelete(r, set)
			}
			return nil, apikit.Usage("unknown domain subcommand %q (add, records, get, verify, update, delete)", sub)
		},
	}
}

func domainAdd(r *apikit.Run, f *domainFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("domain", "add", set, "region", "tls", "tracking-subdomain", "return-path", "open-tracking", "click-tracking"); err != nil {
		return nil, err
	}
	name, err := normalizeDomain(r.Args[1])
	if err != nil {
		return nil, err
	}
	body := map[string]string{"name": name}
	if set["region"] {
		if !oneOf(regions, f.region) {
			return nil, apikit.Usage("--region must be one of %s", strings.Join(regions, ", "))
		}
		body["region"] = f.region
	}
	if set["tls"] {
		if f.tls != "opportunistic" && f.tls != "enforced" {
			return nil, apikit.Usage("--tls must be opportunistic or enforced")
		}
		body["tls"] = f.tls
	}
	if set["tracking-subdomain"] {
		body["tracking_subdomain"] = f.tracking
	}
	if set["return-path"] {
		body["custom_return_path"] = f.returnPath
	}
	if set["open-tracking"] {
		body["open_tracking"] = fmt.Sprint(f.open)
	}
	if set["click-tracking"] {
		body["click_tracking"] = fmt.Sprint(f.click)
	}
	// Adding twice must not fail or double up: say it exists and show its records.
	if d, err := findDomain(r, name); err != nil {
		return nil, err
	} else if d != nil {
		full, err := readCall(r, "domain_get", map[string]string{"domain_id": str(d, "id")})
		if err != nil {
			return nil, err
		}
		m, _ := full.Data.(map[string]any)
		out := map[string]any{"already_exists": true, "domain": domainView(m, true), "next": nextSteps(name)}
		// Nothing was changed, so say so when the options asked for differ from what exists.
		if set["region"] && str(m, "region") != f.region {
			out["note"] = fmt.Sprintf("the domain already exists in %s; --region %s was not applied (a region cannot be changed: delete and re-add the domain)", str(m, "region"), f.region)
		} else if len(set) > 0 && (set["tls"] || set["tracking-subdomain"] || set["return-path"] || set["open-tracking"] || set["click-tracking"]) {
			out["note"] = "the domain already exists; the options given were not applied (use `resend domain update` for tls and tracking)"
		}
		return out, nil
	}
	res, err := r.Call("domain_create", body)
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	m, _ := res.Data.(map[string]any)
	return map[string]any{"created": domainView(m, true), "next": nextSteps(name)}, nil
}

func nextSteps(name string) []string {
	return []string{
		"publish each record in `records` at the DNS host for " + name + " (the names are relative to the domain)",
		"then run: resend domain verify " + name + " --wait 10m",
		"then, for the app: resend keys create --name " + name + " --domain " + name + " --save FILE",
	}
}

func domainGet(r *apikit.Run, sub string, set map[string]bool) (any, error) {
	if err := onlyFlags("domain", sub, set); err != nil {
		return nil, err
	}
	d, err := resolveDomain(r, r.Args[1])
	if err != nil {
		return nil, err
	}
	res, err := readCall(r, "domain_get", map[string]string{"domain_id": d.ID})
	if err != nil {
		return nil, err
	}
	m, _ := res.Data.(map[string]any)
	if sub == "records" {
		return map[string]any{"domain": str(m, "name"), "status": str(m, "status"), "records": recordViews(m)}, nil
	}
	return domainView(m, true), nil
}

func domainVerify(r *apikit.Run, f *domainFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("domain", "verify", set, "wait"); err != nil {
		return nil, err
	}
	if f.wait < 0 {
		return nil, apikit.Usage("--wait must not be negative")
	}
	d, err := resolveDomain(r, r.Args[1])
	if err != nil {
		return nil, err
	}
	res, err := r.Call("domain_verify", map[string]string{"domain_id": d.ID})
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	deadline := time.Now().Add(f.wait)
	for {
		cur, err := readCall(r, "domain_get", map[string]string{"domain_id": d.ID})
		if err != nil {
			return nil, err
		}
		m, _ := cur.Data.(map[string]any)
		status := str(m, "status")
		done := status == "verified" || status == "failed"
		if done || !time.Now().Add(pollEvery).Before(deadline) {
			out := map[string]any{"domain": str(m, "name"), "status": status, "verified": status == "verified", "records": recordViews(m)}
			if !done && f.wait > 0 {
				out["timed_out"] = true
				out["hint"] = "DNS can take a while to spread; publish any record whose status is not verified, then run verify again"
			}
			if !done && f.wait == 0 {
				out["hint"] = "verification is asynchronous: run `domain verify` with --wait 10m, or `domain get` later"
			}
			return out, nil
		}
		time.Sleep(pollEvery)
	}
}

func domainUpdate(r *apikit.Run, f *domainFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("domain", "update", set, "tls", "tracking-subdomain", "open-tracking", "click-tracking"); err != nil {
		return nil, err
	}
	body := map[string]string{}
	if set["tls"] {
		if f.tls != "opportunistic" && f.tls != "enforced" {
			return nil, apikit.Usage("--tls must be opportunistic or enforced")
		}
		body["tls"] = f.tls
	}
	if set["tracking-subdomain"] {
		if strings.TrimSpace(f.tracking) == "" {
			return nil, apikit.Usage("--tracking-subdomain cannot be empty: once set it can be changed but never removed")
		}
		body["tracking_subdomain"] = f.tracking
	}
	if set["open-tracking"] {
		body["open_tracking"] = fmt.Sprint(f.open)
	}
	if set["click-tracking"] {
		body["click_tracking"] = fmt.Sprint(f.click)
	}
	if len(body) == 0 {
		return nil, apikit.Usage("nothing to change: give --tls, --tracking-subdomain, --open-tracking or --click-tracking")
	}
	d, err := resolveDomain(r, r.Args[1])
	if err != nil {
		return nil, err
	}
	body["domain_id"] = d.ID
	res, err := r.Call("domain_update", body)
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	return map[string]any{"updated": d.ID, "response": res.Data}, nil
}

func domainDelete(r *apikit.Run, set map[string]bool) (any, error) {
	if err := onlyFlags("domain", "delete", set); err != nil {
		return nil, err
	}
	if err := requireDestructive(r, "deleting a domain (mail from it stops, tracking links break)"); err != nil {
		return nil, err
	}
	d, err := resolveDomain(r, r.Args[1])
	if err != nil {
		return nil, err
	}
	// Read it first (a real read, even under --dry-run) so the result names what went.
	cur, err := readCall(r, "domain_get", map[string]string{"domain_id": d.ID})
	if err != nil {
		return nil, fmt.Errorf("cannot find domain %s, so nothing was deleted: %w", d.ID, err)
	}
	cm, _ := cur.Data.(map[string]any)
	view := domainView(cm, false)
	res, err := r.Call("domain_delete", map[string]string{"domain_id": d.ID})
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return map[string]any{"dry_run": true, "would_delete": view, "request": res.Data}, nil
	}
	return map[string]any{"deleted": view}, nil
}

// ---- keys ----

type keyFlags struct {
	name, permission, domain, save string
	showToken                      bool
}

func keysCommand() *apikit.Command {
	var f keyFlags
	return &apikit.Command{
		Name:    "keys",
		Summary: "list, create or delete Resend API keys",
		Usage: `keys list
       keys create --name NAME [--permission sending_access|full_access] [--domain example.com] (--save FILE | --show-token)
       keys delete KEY_ID   (needs --max-safety destructive)
The token is shown once, when the key is created. --save writes it to FILE (mode 0600) and keeps it out of the output.`,
		Setup: func(fs *flag.FlagSet) {
			fs.StringVar(&f.name, "name", "", "create: the key's name (up to 50 characters)")
			fs.StringVar(&f.permission, "permission", "sending_access", "create: sending_access (can only send mail) or full_access")
			fs.StringVar(&f.domain, "domain", "", "create: only allow sending from this domain (name or id; sending_access only)")
			fs.StringVar(&f.save, "save", "", "create: write the token to this file (mode 0600, refuses to overwrite)")
			fs.BoolVar(&f.showToken, "show-token", false, "create: print the token in the output (it will be in logs and transcripts)")
		},
		Run: func(r *apikit.Run) (any, error) {
			if len(r.Args) == 0 {
				return nil, apikit.Usage("keys needs a subcommand: list, create or delete")
			}
			set := flagsSet(r.FS)
			switch r.Args[0] {
			case "list":
				return keysList(r, set)
			case "create":
				return keysCreate(r, &f, set)
			case "delete":
				return keysDelete(r, set)
			}
			return nil, apikit.Usage("unknown keys subcommand %q (list, create, delete)", r.Args[0])
		},
	}
}

func keysList(r *apikit.Run, set map[string]bool) (any, error) {
	if err := onlyFlags("keys", "list", set); err != nil {
		return nil, err
	}
	if len(r.Args) != 1 {
		return nil, apikit.Usage("keys list takes no arguments")
	}
	res, err := readCall(r, "api_keys_list", nil)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, k := range list(res.Data) {
		out = append(out, map[string]any{"id": str(k, "id"), "name": str(k, "name"), "created_at": str(k, "created_at"), "last_used_at": str(k, "last_used_at")})
	}
	return map[string]any{"keys": out, "count": len(out)}, nil
}

func keysCreate(r *apikit.Run, f *keyFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("keys", "create", set, "name", "permission", "domain", "save", "show-token"); err != nil {
		return nil, err
	}
	if len(r.Args) != 1 {
		return nil, apikit.Usage("keys create takes no arguments; give --name")
	}
	name := strings.TrimSpace(f.name)
	if name == "" || len(name) > 50 {
		return nil, apikit.Usage("--name is required and at most 50 characters")
	}
	if f.permission != "sending_access" && f.permission != "full_access" {
		return nil, apikit.Usage("--permission must be sending_access or full_access")
	}
	if f.domain != "" && f.permission != "sending_access" {
		return nil, apikit.Usage("--domain only applies to a sending_access key")
	}
	sink := secretSink{save: f.save, show: f.showToken, flag: "--show-token", what: "token"}
	path, err := sink.prepare()
	if err != nil {
		return nil, err
	}
	body := map[string]string{"name": name, "permission": f.permission}
	if f.domain != "" {
		d, err := resolveDomain(r, f.domain)
		if err != nil {
			return nil, err
		}
		body["domain_id"] = d.ID
	}
	res, err := r.Call("api_key_create", body)
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	m, _ := res.Data.(map[string]any)
	out := map[string]any{"id": str(m, "id"), "name": name, "permission": f.permission}
	if err := sink.deliver(out, "token", str(m, "token"), path, "resend keys delete "+str(m, "id")); err != nil {
		return nil, err
	}
	return out, nil
}

func keysDelete(r *apikit.Run, set map[string]bool) (any, error) {
	if err := onlyFlags("keys", "delete", set); err != nil {
		return nil, err
	}
	if len(r.Args) != 2 || !uuidRe.MatchString(strings.TrimSpace(r.Args[1])) {
		return nil, apikit.Usage("keys delete needs one KEY_ID (a UUID; `keys list` shows them)")
	}
	if err := requireDestructive(r, "deleting an API key (whatever uses it stops working)"); err != nil {
		return nil, err
	}
	id := strings.ToLower(strings.TrimSpace(r.Args[1]))
	res, err := r.Call("api_key_delete", map[string]string{"api_key_id": id})
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return map[string]any{"dry_run": true, "would_delete": id, "request": res.Data}, nil
	}
	return map[string]any{"deleted": id}, nil
}

// secretSink is where a secret that Resend shows only once goes: a file (mode
// 0600, never overwritten) or, when asked, the output. One of the two is required,
// so the secret is never lost and never lands in a transcript by accident.
type secretSink struct {
	save, flag, what string
	show             bool
}

// prepare checks the request before anything is created: a secret made and then
// lost is a leak. It returns the absolute path, or "" when the output is the sink.
func (s secretSink) prepare() (string, error) {
	switch {
	case s.save == "" && !s.show:
		return "", apikit.Usage("the %s is shown only once: give --save FILE to write it to a file, or %s to print it", s.what, s.flag)
	case s.save != "" && s.show:
		return "", apikit.Usage("give --save or %s, not both", s.flag)
	case s.save == "":
		return "", nil
	}
	p, err := filepath.Abs(s.save)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err == nil {
		return "", fmt.Errorf("%s already exists; --save will not overwrite it", p)
	}
	if st, err := os.Stat(filepath.Dir(p)); err != nil || !st.IsDir() {
		return "", fmt.Errorf("the directory for --save does not exist: %s", filepath.Dir(p))
	}
	return p, nil
}

// deliver puts the secret in the file, or in out[field]. undo is the command that
// removes what was created, named in the error if the secret cannot be kept.
func (s secretSink) deliver(out map[string]any, field, value, path, undo string) error {
	if value == "" {
		return fmt.Errorf("Resend answered without the %s; remove what it created with `%s`", s.what, undo)
	}
	if path == "" {
		out[field] = value
		return nil
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = file.WriteString(value + "\n")
		if cerr := file.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return fmt.Errorf("it was created but its %s could not be written to %s (%v); remove it with `%s`", s.what, path, err, undo)
	}
	out["saved_to"] = path
	return nil
}
