package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/revans/agent-tools/apikit"
)

const (
	testKey    = "re_SEKRET_test_key"
	domID      = "d91cd9bd-1176-453e-8fc1-35364d380206"
	keyID      = "dacf4072-4119-4d88-932f-6202748ac7c8"
	mailID     = "49a3999c-0ce1-4ea6-ab68-afcd6dc8bf21"
	testHookID = "479e3145-dd38-476b-932c-529ceb705947"
)

type seenReq struct{ Method, Path, Body string }

// fakeResend behaves the way Resend's documented API does: Bearer key required,
// errors are {statusCode,name,message}, and a created domain starts not_started.
type fakeResend struct {
	srv        *httptest.Server
	mu         sync.Mutex
	seen       []seenReq
	domains    map[string]map[string]any
	getsSeen   int
	verifyAt   int // the domain reads as verified from this many GETs on (0 = never)
	restricted bool
	lastIdem   string
}

func newFake(t *testing.T) *fakeResend {
	f := &fakeResend{domains: map[string]map[string]any{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.seen = append(f.seen, seenReq{r.Method, r.URL.Path, string(b)})
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.String(), testKey) {
			t.Errorf("the key must never be in the URL")
		}
		fail := func(code int, name, msg string) {
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"statusCode":%d,"name":%q,"message":%q}`, code, name, msg)
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			fail(400, "validation_error", "API key is invalid")
			return
		}
		if f.restricted {
			fail(401, "restricted_api_key", "This API key is restricted to only send emails.")
			return
		}
		p := r.URL.Path
		switch {
		case p == "/domains" && r.Method == "POST":
			var in map[string]any
			_ = json.Unmarshal(b, &in)
			d := map[string]any{"id": domID, "name": in["name"], "status": "not_started", "region": "us-east-1",
				"records": []any{
					map[string]any{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=MIG", "status": "not_started", "ttl": "Auto"},
					map[string]any{"record": "SPF", "name": "send", "type": "MX", "value": "feedback-smtp.us-east-1.amazonses.com", "priority": 10, "status": "not_started", "ttl": "Auto"},
				}}
			if rg, ok := in["region"]; ok {
				d["region"] = rg
			}
			f.domains[domID] = d
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(d)
		case p == "/domains" && r.Method == "GET":
			data := []any{}
			for _, d := range f.domains {
				data = append(data, d)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "has_more": false, "data": data})
		case strings.HasPrefix(p, "/domains/"):
			rest := strings.TrimPrefix(p, "/domains/")
			id := strings.TrimSuffix(rest, "/verify")
			d, ok := f.domains[id]
			if !ok {
				fail(404, "not_found", "Domain not found")
				return
			}
			switch {
			case strings.HasSuffix(rest, "/verify") && r.Method == "POST":
				fmt.Fprintf(w, `{"object":"domain","id":%q}`, id)
			case r.Method == "GET":
				f.getsSeen++
				if f.verifyAt > 0 && f.getsSeen >= f.verifyAt {
					d["status"] = "verified"
				}
				_ = json.NewEncoder(w).Encode(d)
			case r.Method == "PATCH":
				fmt.Fprintf(w, `{"object":"domain","id":%q}`, id)
			case r.Method == "DELETE":
				delete(f.domains, id)
				fmt.Fprintf(w, `{"object":"domain","id":%q,"deleted":true}`, id)
			}
		case p == "/emails" && r.Method == "POST":
			f.lastIdem = r.Header.Get("Idempotency-Key")
			var in map[string]any
			_ = json.Unmarshal(b, &in)
			if _, ok := in["to"].([]any); !ok {
				fail(422, "validation_error", "to must be an array")
				return
			}
			fmt.Fprint(w, `{"id":"`+mailID+`"}`)
		case p == "/emails/"+mailID && r.Method == "GET":
			fmt.Fprint(w, `{"id":"`+mailID+`","from":"a@example.com","to":["b@example.com"],"subject":"hi","last_event":"delivered","html":"<p>big</p>"}`)
		case p == "/webhooks" && r.Method == "POST":
			w.WriteHeader(201)
			fmt.Fprint(w, `{"object":"webhook","id":"`+testHookID+`","signing_secret":"whsec_SECRET_VALUE"}`)
		case p == "/webhooks" && r.Method == "GET":
			fmt.Fprint(w, `{"object":"list","has_more":false,"data":[{"id":"`+testHookID+`","endpoint":"https://x.example/h","events":["email.bounced"],"status":"enabled","created_at":"2026-12-04"}]}`)
		case p == "/webhooks/"+testHookID && r.Method == "GET":
			fmt.Fprint(w, `{"object":"webhook","id":"`+testHookID+`","endpoint":"https://x.example/h","events":["email.bounced"],"status":"enabled"}`)
		case p == "/webhooks/"+testHookID && r.Method == "PATCH":
			fmt.Fprint(w, `{"object":"webhook","id":"`+testHookID+`"}`)
		case p == "/webhooks/"+testHookID && r.Method == "DELETE":
			fmt.Fprint(w, `{"object":"webhook","id":"`+testHookID+`","deleted":true}`)
		case p == "/webhooks/"+testHookID+"/signing-secret/rotate" && r.Method == "POST":
			fmt.Fprint(w, `{"object":"webhook","signing_secret":"whsec_ROTATED"}`)
		case p == "/api-keys" && r.Method == "POST":
			fmt.Fprintf(w, `{"id":%q,"object":"api_key","token":"re_NEW_TOKEN_VALUE"}`, keyID)
		case p == "/api-keys" && r.Method == "GET":
			fmt.Fprint(w, `{"object":"list","has_more":false,"data":[{"id":"`+keyID+`","name":"Production","created_at":"2026-04-08","last_used_at":null}]}`)
		case strings.HasPrefix(p, "/api-keys/") && r.Method == "DELETE":
			fmt.Fprintf(w, `{"object":"api_key","id":%q,"deleted":true}`, keyID)
		default:
			fail(404, "not_found", "Route not found")
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeResend) writes() []seenReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var w []seenReq
	for _, s := range f.seen {
		if s.Method != "GET" {
			w = append(w, s)
		}
	}
	return w
}

func setup(t *testing.T, f *fakeResend) func(args ...string) (int, string, string) {
	t.Helper()
	pollEvery = time.Millisecond
	cfg := filepath.Join(t.TempDir(), "config.toml")
	body := fmt.Sprintf("default='main'\n[accounts.main]\napi_key=%q\nbase_url=%q\n", testKey, f.srv.URL)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := apikit.RunArgs(service(), append(args, "--config", cfg), &out, &errb)
		return code, out.String(), errb.String()
	}
}

func TestAddCreatesAndShowsRecords(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	code, out, errs := run("domain", "add", "Mail.Example.com", "--region", "eu-west-1")
	if code != 0 {
		t.Fatalf("code %d: %s %s", code, out, errs)
	}
	for _, want := range []string{`"created"`, "resend._domainkey", "eu-west-1", "feedback-smtp", "resend domain verify mail.example.com"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	w := f.writes()
	if len(w) != 1 || !strings.Contains(w[0].Body, `"name":"mail.example.com"`) {
		t.Errorf("want one create with the lower-cased name, got %+v", w)
	}
}

func TestAddIsIdempotent(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	if code, _, e := run("domain", "add", "example.com"); code != 0 {
		t.Fatal(e)
	}
	code, out, _ := run("domain", "add", "example.com")
	if code != 0 || !strings.Contains(out, `"already_exists":true`) || !strings.Contains(out, "resend._domainkey") {
		t.Errorf("second add should report the existing domain with its records: %d %s", code, out)
	}
	if n := len(f.writes()); n != 1 {
		t.Errorf("the second add must not create again: %d writes", n)
	}
}

func TestAddValidates(t *testing.T) {
	run := setup(t, newFake(t))
	for _, args := range [][]string{
		{"domain", "add", "not a domain"},
		{"domain", "add", "localhost"},
		{"domain", "add", "example.com", "--region", "mars-1"},
		{"domain", "add", "example.com", "--tls", "maybe"},
		{"domain", "add", "example.com", "--wait", "1m"},
	} {
		if code, _, _ := run(args...); code != 2 {
			t.Errorf("%v: want usage error (2), got %d", args, code)
		}
	}
}

func TestDryRunAddSendsNothing(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	code, out, _ := run("domain", "add", "example.com", "--dry-run")
	if code != 0 || !strings.Contains(out, "example.com") {
		t.Errorf("dry run: %d %s", code, out)
	}
	if n := len(f.writes()); n != 0 || len(f.domains) != 0 {
		t.Errorf("a dry run must send no write: %d writes, %d domains", n, len(f.domains))
	}
}

func TestRecordsByNameAndUnknownName(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	code, out, _ := run("domain", "records", "example.com")
	if code != 0 || !strings.Contains(out, `"priority":10`) || strings.Contains(out, `"id"`) {
		t.Errorf("records: %d %s", code, out)
	}
	code, _, errs := run("domain", "records", "other.com")
	if code == 0 || !strings.Contains(errs, "no domain named") {
		t.Errorf("unknown domain should fail clearly: %d %s", code, errs)
	}
}

func TestVerifyWaitsUntilVerified(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	f.mu.Lock()
	f.verifyAt = 3
	f.mu.Unlock()
	code, out, errs := run("domain", "verify", "example.com", "--wait", "5s")
	if code != 0 || !strings.Contains(out, `"verified":true`) {
		t.Fatalf("verify --wait: %d %s %s", code, out, errs)
	}
}

func TestVerifyTimesOutWithAHint(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	code, out, _ := run("domain", "verify", "example.com", "--wait", "30ms")
	if code != 0 || !strings.Contains(out, `"timed_out":true`) || !strings.Contains(out, `"verified":false`) {
		t.Errorf("a timeout is a result, not a crash: %d %s", code, out)
	}
	code, out, _ = run("domain", "verify", "example.com")
	if code != 0 || strings.Contains(out, "timed_out") || !strings.Contains(out, "asynchronous") {
		t.Errorf("without --wait: %d %s", code, out)
	}
}

func TestDeleteNeedsDestructive(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	code, _, errs := run("domain", "delete", "example.com")
	if code == 0 || !strings.Contains(errs, "--max-safety destructive") || len(f.domains) != 1 {
		t.Errorf("delete without the flag must refuse: %d %s", code, errs)
	}
	code, out, _ := run("domain", "delete", "example.com", "--max-safety", "destructive", "--dry-run")
	if code != 0 || !strings.Contains(out, "would_delete") || len(f.domains) != 1 {
		t.Errorf("dry run delete: %d %s", code, out)
	}
	code, out, _ = run("domain", "delete", "example.com", "--max-safety", "destructive")
	if code != 0 || !strings.Contains(out, `"deleted"`) || len(f.domains) != 0 {
		t.Errorf("delete: %d %s", code, out)
	}
}

func TestUpdateSendsOnlyGivenFields(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	if code, _, e := run("domain", "update", "example.com", "--tls", "enforced", "--click-tracking=false"); code != 0 {
		t.Fatal(e)
	}
	w := f.writes()
	last := w[len(w)-1]
	if last.Method != "PATCH" || !strings.Contains(last.Body, `"tls":"enforced"`) || !strings.Contains(last.Body, `"click_tracking":false`) || strings.Contains(last.Body, "open_tracking") {
		t.Errorf("want a PATCH with tls and click_tracking only: %+v", last)
	}
	if code, _, _ := run("domain", "update", "example.com"); code != 2 {
		t.Errorf("an update with nothing to change is a usage error, got %d", code)
	}
}

func TestKeysCreateSavesTokenToFile(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	path := filepath.Join(t.TempDir(), "token")
	code, out, errs := run("keys", "create", "--name", "example.com", "--domain", "example.com", "--save", path)
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if strings.Contains(out, "re_NEW_TOKEN_VALUE") {
		t.Errorf("the token must not be in the output when --save is used:\n%s", out)
	}
	got, _ := os.ReadFile(path)
	if strings.TrimSpace(string(got)) != "re_NEW_TOKEN_VALUE" {
		t.Errorf("file holds %q", got)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("token file mode %v, want 0600", st.Mode().Perm())
	}
	w := f.writes()
	last := w[len(w)-1]
	if !strings.Contains(last.Body, `"permission":"sending_access"`) || !strings.Contains(last.Body, `"domain_id":"`+domID+`"`) {
		t.Errorf("default is a sending key scoped to the domain: %s", last.Body)
	}
}

func TestKeysCreateRefusesBeforeCreating(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	existing := filepath.Join(t.TempDir(), "token")
	os.WriteFile(existing, []byte("keep"), 0o600)
	for name, args := range map[string][]string{
		"no way to get the token": {"keys", "create", "--name", "x"},
		"both":                    {"keys", "create", "--name", "x", "--save", "a", "--show-token"},
		"existing file":           {"keys", "create", "--name", "x", "--save", existing},
		"missing dir":             {"keys", "create", "--name", "x", "--save", "/no/such/dir/t"},
		"domain on a full key":    {"keys", "create", "--name", "x", "--permission", "full_access", "--domain", "example.com", "--show-token"},
	} {
		if code, _, _ := run(args...); code == 0 {
			t.Errorf("%s: should fail", name)
		}
	}
	if n := len(f.writes()); n != 0 {
		t.Errorf("no key may be created when the request was refused first: %d writes", n)
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep" {
		t.Errorf("an existing file was overwritten")
	}
}

func TestKeysShowTokenListAndDelete(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	code, out, _ := run("keys", "create", "--name", "x", "--show-token")
	if code != 0 || !strings.Contains(out, "re_NEW_TOKEN_VALUE") {
		t.Errorf("--show-token: %d %s", code, out)
	}
	if code, out, _ = run("keys", "list"); code != 0 || !strings.Contains(out, "Production") || strings.Contains(out, "re_") {
		t.Errorf("list: %d %s", code, out)
	}
	if code, _, _ = run("keys", "delete", keyID); code == 0 {
		t.Errorf("key delete without --max-safety destructive must refuse")
	}
	if code, out, _ = run("keys", "delete", keyID, "--max-safety", "destructive"); code != 0 || !strings.Contains(out, keyID) {
		t.Errorf("delete: %d %s", code, out)
	}
	if code, _, _ = run("keys", "delete", "not-a-uuid", "--max-safety", "destructive"); code != 2 {
		t.Errorf("a bad id is a usage error, got %d", code)
	}
}

func TestSendingOnlyKeyGetsAHint(t *testing.T) {
	f := newFake(t)
	f.restricted = true
	run := setup(t, f)
	code, _, errs := run("domains")
	if code == 0 || !strings.Contains(errs, "Full access") {
		t.Errorf("a restricted key should say what to do: %d %s", code, errs)
	}
	if code, _, errs = run("check"); code == 0 || !strings.Contains(errs, "Full access") {
		t.Errorf("check: %d %s", code, errs)
	}
}

func TestCheckAndStarterConfig(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	if code, out, e := run("check"); code != 0 || !strings.Contains(out, "ok") {
		t.Errorf("check: %d %s %s", code, out, e)
	}
	if !strings.Contains(starter, "~/.config/resend/token") {
		t.Errorf("the starter config should show the token-file form")
	}
}

func TestKeyCommandFormReadsTheTokenFile(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte(testKey+"\n"), 0o600)
	cfg := filepath.Join(dir, "config.toml")
	body := fmt.Sprintf("default='main'\n[accounts.main]\napi_key_command=%q\nbase_url=%q\n", "cat "+tok, f.srv.URL)
	os.WriteFile(cfg, []byte(body), 0o600)
	var out, errb bytes.Buffer
	if code := apikit.RunArgs(service(), []string{"domains", "--config", cfg}, &out, &errb); code != 0 {
		t.Errorf("api_key_command: %d %s", code, errb.String())
	}
}

func TestAddExistingWarnsWhenOptionsWereNotApplied(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	_, out, _ := run("domain", "add", "example.com", "--region", "eu-west-1")
	if !strings.Contains(out, "was not applied") {
		t.Errorf("a different region on an existing domain must be called out: %s", out)
	}
	_, out, _ = run("domain", "add", "example.com", "--region", "us-east-1")
	if strings.Contains(out, "not applied") {
		t.Errorf("the same region needs no warning: %s", out)
	}
	if n := len(f.writes()); n != 1 {
		t.Errorf("still only the first create: %d", n)
	}
}

func TestDomainsStatusFilter(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	run("domain", "add", "example.com")
	code, out, _ := run("domains", "--status", "verified")
	if code != 0 || !strings.Contains(out, `"count":0`) {
		t.Errorf("a not_started domain is not set up yet: %d %s", code, out)
	}
	f.mu.Lock()
	f.domains[domID]["status"] = "verified"
	f.mu.Unlock()
	if code, out, _ = run("domains", "--status", "verified"); code != 0 || !strings.Contains(out, `"count":1`) {
		t.Errorf("verified filter: %d %s", code, out)
	}
	if code, out, _ = run("domains"); !strings.Contains(out, "example.com") {
		t.Errorf("no filter lists all: %s", out)
	}
	if code, _, _ = run("domains", "--status", "done"); code != 2 {
		t.Errorf("unknown status is a usage error, got %d", code)
	}
}

func sendArgs(extra ...string) []string {
	return append([]string{"send", "--from", "Me <me@example.com>", "--to", "a@x.com, b@y.org", "--subject", "hi", "--text", "hello"}, extra...)
}

func TestSendNeedsDestructiveAndSendsAnArray(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	if code, _, errs := run(sendArgs()...); code == 0 || !strings.Contains(errs, "--max-safety destructive") {
		t.Errorf("send without the flag must refuse: %d %s", code, errs)
	}
	if n := len(f.writes()); n != 0 {
		t.Fatalf("nothing may be sent: %d", n)
	}
	code, out, errs := run(sendArgs("--max-safety", "destructive", "--idempotency-key", "k1")...)
	if code != 0 || !strings.Contains(out, mailID) || !strings.Contains(out, "email get") {
		t.Fatalf("send: %d %s %s", code, out, errs)
	}
	w := f.writes()
	if len(w) != 1 || !strings.Contains(w[0].Body, `"to":["a@x.com","b@y.org"]`) || strings.Contains(w[0].Body, "idempotency") {
		t.Errorf("recipients must be a JSON array and the key a header, not a body field: %+v", w)
	}
	if f.lastIdem != "k1" {
		t.Errorf("Idempotency-Key header = %q", f.lastIdem)
	}
}

func TestSendDryRunAndValidation(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	if code, _, _ := run(sendArgs("--max-safety", "destructive", "--dry-run")...); code != 0 || len(f.writes()) != 0 {
		t.Errorf("dry run must send nothing: %d", len(f.writes()))
	}
	bodyFile := filepath.Join(t.TempDir(), "b.html")
	os.WriteFile(bodyFile, []byte("<p>x</p>"), 0o600)
	for name, args := range map[string][]string{
		"bad from":       {"send", "--from", "nope", "--to", "a@x.com", "--subject", "s", "--text", "t"},
		"bad to":         {"send", "--from", "a@x.com", "--to", "a@localhost", "--subject", "s", "--text", "t"},
		"no to":          {"send", "--from", "a@x.com", "--subject", "s", "--text", "t"},
		"no subject":     {"send", "--from", "a@x.com", "--to", "b@x.com", "--text", "t"},
		"no body":        {"send", "--from", "a@x.com", "--to", "b@x.com", "--subject", "s"},
		"text and file":  {"send", "--from", "a@x.com", "--to", "b@x.com", "--subject", "s", "--html", "t", "--html-file", bodyFile},
		"stray flag":     {"send", "--from", "a@x.com", "--to", "b@x.com", "--subject", "s", "--text", "t", "--region", "x"},
		"empty idem key": {"send", "--from", "a@x.com", "--to", "b@x.com", "--subject", "s", "--text", "t", "--idempotency-key", ""},
	} {
		if code, _, _ := run(append(args, "--max-safety", "destructive")...); code == 0 {
			t.Errorf("%s: should fail", name)
		}
	}
	if n := len(f.writes()); n != 0 {
		t.Errorf("a refused send must not reach Resend: %d", n)
	}
	code, _, _ := run("send", "--from", "a@x.com", "--to", "b@x.com", "--subject", "s", "--html-file", bodyFile, "--max-safety", "destructive")
	var sent map[string]any
	_ = json.Unmarshal([]byte(f.writes()[0].Body), &sent)
	if code != 0 || sent["html"] != "<p>x</p>" {
		t.Errorf("--html-file should be read: %d %+v", code, f.writes())
	}
}

func TestEmailGetShowsStatusOnly(t *testing.T) {
	run := setup(t, newFake(t))
	code, out, _ := run("email", "get", mailID)
	if code != 0 || !strings.Contains(out, `"last_event":"delivered"`) || strings.Contains(out, "big") {
		t.Errorf("email get: %d %s", code, out)
	}
	if code, _, _ = run("email", "get", "nope"); code != 2 {
		t.Errorf("bad id is a usage error, got %d", code)
	}
}

func TestWebhooksCreateSavesSecret(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	path := filepath.Join(t.TempDir(), "secret")
	code, out, errs := run("webhooks", "create", "--url", "https://x.example/h", "--events", "email.delivered, email.bounced", "--save", path)
	if code != 0 || strings.Contains(out, "whsec_") || !strings.Contains(out, testHookID) {
		t.Fatalf("create: %d %s %s", code, out, errs)
	}
	got, _ := os.ReadFile(path)
	st, _ := os.Stat(path)
	if strings.TrimSpace(string(got)) != "whsec_SECRET_VALUE" || st.Mode().Perm() != 0o600 {
		t.Errorf("secret file %q mode %v", got, st.Mode().Perm())
	}
	if b := f.writes()[0].Body; !strings.Contains(b, `"events":["email.delivered","email.bounced"]`) {
		t.Errorf("events must be an array: %s", b)
	}
}

func TestWebhooksRefuseBeforeCreating(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	for name, args := range map[string][]string{
		"no secret sink": {"webhooks", "create", "--url", "https://x.example/h", "--events", "email.sent"},
		"bad url":        {"webhooks", "create", "--url", "ftp://x", "--events", "email.sent", "--show-secret"},
		"bad event":      {"webhooks", "create", "--url", "https://x.example/h", "--events", "Delivered", "--show-secret"},
		"no events":      {"webhooks", "create", "--url", "https://x.example/h", "--show-secret"},
		"empty update":   {"webhooks", "update", testHookID},
		"bad status":     {"webhooks", "update", testHookID, "--status", "paused"},
	} {
		if code, _, _ := run(args...); code == 0 {
			t.Errorf("%s: should fail", name)
		}
	}
	if n := len(f.writes()); n != 0 {
		t.Errorf("refused requests must not reach Resend: %d", n)
	}
}

func TestWebhooksListUpdateRotateDelete(t *testing.T) {
	f := newFake(t)
	run := setup(t, f)
	if code, out, _ := run("webhooks", "list"); code != 0 || !strings.Contains(out, "email.bounced") {
		t.Errorf("list: %d %s", code, out)
	}
	if code, _, e := run("webhooks", "update", testHookID, "--status", "disabled"); code != 0 {
		t.Errorf("update: %s", e)
	}
	if b := f.writes()[0]; b.Method != "PATCH" || !strings.Contains(b.Body, `"status":"disabled"`) || strings.Contains(b.Body, "events") {
		t.Errorf("want a PATCH with status only: %+v", b)
	}
	code, out, _ := run("webhooks", "rotate-secret", testHookID, "--show-secret")
	if code != 0 || !strings.Contains(out, "whsec_ROTATED") || !strings.Contains(out, "24 hours") {
		t.Errorf("rotate: %d %s", code, out)
	}
	if code, _, _ = run("webhooks", "delete", testHookID); code == 0 {
		t.Errorf("delete without --max-safety destructive must refuse")
	}
	if code, out, _ = run("webhooks", "delete", testHookID, "--max-safety", "destructive"); code != 0 || !strings.Contains(out, "email.bounced") {
		t.Errorf("delete should name what went: %d %s", code, out)
	}
}
