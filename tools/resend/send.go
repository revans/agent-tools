package main

import (
	"flag"
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/revans/agent-tools/apikit"
)

var eventRe = regexp.MustCompile(`^[a-z_]+\.[a-z_]+$`)

// addresses checks a comma-separated list of email addresses and returns it
// normalised. Resend takes at most 50 recipients.
func addresses(flagName, s string, max int) ([]string, error) {
	var out []string
	for _, a := range strings.Split(s, ",") {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		p, err := mail.ParseAddress(a)
		if err != nil || !strings.Contains(p.Address[strings.LastIndex(p.Address, "@")+1:], ".") {
			return nil, apikit.Usage("--%s: %q is not an email address", flagName, a)
		}
		out = append(out, p.Address)
	}
	if len(out) > max {
		return nil, apikit.Usage("--%s: at most %d addresses (got %d)", flagName, max, len(out))
	}
	return out, nil
}

// ---- send ----

type sendFlags struct {
	from, to, cc, bcc, replyTo, subject, text, html, textFile, htmlFile, idem string
}

func sendCommand() *apikit.Command {
	var f sendFlags
	return &apikit.Command{
		Name:    "send",
		Summary: "send one email (to prove a new domain works); needs --max-safety destructive",
		Usage:   `send --from "Name <you@example.com>" --to a@b.com[,c@d.com] --subject S (--text T | --text-file F | --html H | --html-file F) [--cc A] [--bcc A] [--reply-to A] [--idempotency-key K]`,
		Setup: func(fs *flag.FlagSet) {
			fs.StringVar(&f.from, "from", "", "sender on a verified domain: you@example.com or \"Name <you@example.com>\"")
			fs.StringVar(&f.to, "to", "", "recipients, comma-separated (at most 50)")
			fs.StringVar(&f.cc, "cc", "", "cc recipients, comma-separated")
			fs.StringVar(&f.bcc, "bcc", "", "bcc recipients, comma-separated")
			fs.StringVar(&f.replyTo, "reply-to", "", "reply-to addresses, comma-separated")
			fs.StringVar(&f.subject, "subject", "", "subject line")
			fs.StringVar(&f.text, "text", "", "plain-text body")
			fs.StringVar(&f.html, "html", "", "HTML body")
			fs.StringVar(&f.textFile, "text-file", "", "read the plain-text body from this file")
			fs.StringVar(&f.htmlFile, "html-file", "", "read the HTML body from this file")
			fs.StringVar(&f.idem, "idempotency-key", "", "send once however many times this exact request is repeated (up to 256 characters)")
		},
		Run: func(r *apikit.Run) (any, error) {
			if len(r.Args) != 0 {
				return nil, apikit.Usage("send takes no arguments; give --from, --to, --subject and a body")
			}
			set := flagsSet(r.FS)
			body, err := sendBody(&f, set)
			if err != nil {
				return nil, err
			}
			if err := requireDestructive(r, "sending an email (it goes to real recipients)"); err != nil {
				return nil, err
			}
			res, err := r.Call("email_send", body)
			if err != nil {
				return nil, explainSend(err)
			}
			if r.DryRun() {
				return res.Data, nil
			}
			m, _ := res.Data.(map[string]any)
			return map[string]any{"sent": true, "id": str(m, "id"), "next": "resend email get " + str(m, "id") + "   (last_event says delivered, bounced, ...)"}, nil
		},
	}
}

// explainSend adds the one thing people hit first when a new domain is not ready.
func explainSend(err error) error {
	err = explain(err)
	if strings.Contains(err.Error(), "403") || strings.Contains(strings.ToLower(err.Error()), "domain") {
		return fmt.Errorf("%w (hint: the sender's domain must be added and verified: `resend domain get DOMAIN` shows its records and status)", err)
	}
	return err
}

func sendBody(f *sendFlags, set map[string]bool) (map[string]string, error) {
	if err := onlyFlags("send", "", set, "from", "to", "cc", "bcc", "reply-to", "subject", "text", "html", "text-file", "html-file", "idempotency-key"); err != nil {
		return nil, err
	}
	body := map[string]string{}
	from := strings.TrimSpace(f.from)
	if _, err := mail.ParseAddress(from); err != nil {
		return nil, apikit.Usage("--from must be an address such as you@example.com or \"Name <you@example.com>\"")
	}
	body["from"] = from
	to, err := addresses("to", f.to, 50)
	if err != nil {
		return nil, err
	}
	if len(to) == 0 {
		return nil, apikit.Usage("--to is required")
	}
	body["to"] = strings.Join(to, ",")
	for _, a := range []struct{ flag, key, v string }{{"cc", "cc", f.cc}, {"bcc", "bcc", f.bcc}, {"reply-to", "reply_to", f.replyTo}} {
		if !set[a.flag] {
			continue
		}
		l, err := addresses(a.flag, a.v, 50)
		if err != nil {
			return nil, err
		}
		if len(l) > 0 {
			body[a.key] = strings.Join(l, ",")
		}
	}
	if strings.TrimSpace(f.subject) == "" {
		return nil, apikit.Usage("--subject is required")
	}
	body["subject"] = f.subject
	for _, b := range []struct{ inline, file, key string }{{f.text, f.textFile, "text"}, {f.html, f.htmlFile, "html"}} {
		if b.inline != "" && b.file != "" {
			return nil, apikit.Usage("give --%s or --%s-file, not both", b.key, b.key)
		}
		v := b.inline
		if b.file != "" {
			data, err := os.ReadFile(b.file)
			if err != nil {
				return nil, fmt.Errorf("cannot read --%s-file: %w", b.key, err)
			}
			v = string(data)
		}
		if v != "" {
			body[b.key] = v
		}
	}
	if body["text"] == "" && body["html"] == "" {
		return nil, apikit.Usage("give a body: --text, --text-file, --html or --html-file")
	}
	if set["idempotency-key"] {
		if f.idem == "" || len(f.idem) > 256 {
			return nil, apikit.Usage("--idempotency-key must be 1 to 256 characters")
		}
		body["idempotency_key"] = f.idem
	}
	return body, nil
}

// ---- email ----

func emailCommand() *apikit.Command {
	return &apikit.Command{
		Name:    "email",
		Summary: "read a sent email's status (last_event: delivered, bounced, ...)",
		Usage:   "email get EMAIL_ID",
		Run: func(r *apikit.Run) (any, error) {
			if len(r.Args) != 2 || r.Args[0] != "get" || !uuidRe.MatchString(strings.TrimSpace(r.Args[1])) {
				return nil, apikit.Usage("usage: email get EMAIL_ID (a UUID, as `send` returns)")
			}
			if err := onlyFlags("email", "get", flagsSet(r.FS)); err != nil {
				return nil, err
			}
			res, err := readCall(r, "email_get", map[string]string{"email_id": strings.ToLower(strings.TrimSpace(r.Args[1]))})
			if err != nil {
				return nil, err
			}
			m, _ := res.Data.(map[string]any)
			out := map[string]any{}
			for _, k := range []string{"id", "from", "to", "subject", "created_at", "last_event"} {
				if v, ok := m[k]; ok && v != nil {
					out[k] = v
				}
			}
			return out, nil
		},
	}
}

// ---- webhooks ----

type hookFlags struct {
	url, events, status, save string
	show                      bool
}

func webhooksCommand() *apikit.Command {
	var f hookFlags
	return &apikit.Command{
		Name:    "webhooks",
		Summary: "list, create, change, delete webhooks and rotate their signing secret",
		Usage: `webhooks list
       webhooks create --url https://example.com/hook --events email.delivered,email.bounced,email.complained (--save FILE | --show-secret)
       webhooks update ID [--url U] [--events E,E] [--status enabled|disabled]
       webhooks rotate-secret ID (--save FILE | --show-secret)   the old secret works for 24 more hours
       webhooks delete ID   (needs --max-safety destructive)
Event types look like email.sent, email.delivered, email.bounced, email.complained, email.opened, email.clicked, domain.updated.`,
		Setup: func(fs *flag.FlagSet) {
			fs.StringVar(&f.url, "url", "", "the URL that receives events")
			fs.StringVar(&f.events, "events", "", "event types, comma-separated")
			fs.StringVar(&f.status, "status", "", "update: enabled or disabled")
			fs.StringVar(&f.save, "save", "", "create, rotate-secret: write the signing secret to this file (mode 0600, refuses to overwrite)")
			fs.BoolVar(&f.show, "show-secret", false, "create, rotate-secret: print the signing secret in the output")
		},
		Run: func(r *apikit.Run) (any, error) {
			if len(r.Args) == 0 {
				return nil, apikit.Usage("webhooks needs a subcommand: list, create, update, rotate-secret or delete")
			}
			set := flagsSet(r.FS)
			switch r.Args[0] {
			case "list":
				return hooksList(r, set)
			case "create":
				return hooksCreate(r, &f, set)
			case "update":
				return hooksUpdate(r, &f, set)
			case "rotate-secret":
				return hooksRotate(r, &f, set)
			case "delete":
				return hooksDelete(r, set)
			}
			return nil, apikit.Usage("unknown webhooks subcommand %q (list, create, update, rotate-secret, delete)", r.Args[0])
		},
	}
}

func hookView(h map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"id", "endpoint", "events", "status", "created_at"} {
		if v, ok := h[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

func hooksList(r *apikit.Run, set map[string]bool) (any, error) {
	if err := onlyFlags("webhooks", "list", set); err != nil {
		return nil, err
	}
	if len(r.Args) != 1 {
		return nil, apikit.Usage("webhooks list takes no arguments")
	}
	res, err := readCall(r, "webhooks_list", nil)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, h := range list(res.Data) {
		out = append(out, hookView(h))
	}
	return map[string]any{"webhooks": out, "count": len(out)}, nil
}

func hookURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", apikit.Usage("--url must be a full http(s) URL such as https://example.com/webhooks/resend")
	}
	return u.String(), nil
}

func hookEvents(s string) (string, error) {
	var evs []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		if !eventRe.MatchString(e) {
			return "", apikit.Usage("%q is not an event type: they look like email.delivered or domain.updated", e)
		}
		evs = append(evs, e)
	}
	if len(evs) == 0 {
		return "", apikit.Usage("--events needs at least one event type, e.g. email.delivered,email.bounced")
	}
	return strings.Join(evs, ","), nil
}

func hookID(r *apikit.Run, sub string) (string, error) {
	if len(r.Args) != 2 || !uuidRe.MatchString(strings.TrimSpace(r.Args[1])) {
		return "", apikit.Usage("webhooks %s needs one webhook ID (a UUID; `webhooks list` shows them)", sub)
	}
	return strings.ToLower(strings.TrimSpace(r.Args[1])), nil
}

func hooksCreate(r *apikit.Run, f *hookFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("webhooks", "create", set, "url", "events", "save", "show-secret"); err != nil {
		return nil, err
	}
	if len(r.Args) != 1 {
		return nil, apikit.Usage("webhooks create takes no arguments; give --url and --events")
	}
	u, err := hookURL(f.url)
	if err != nil {
		return nil, err
	}
	evs, err := hookEvents(f.events)
	if err != nil {
		return nil, err
	}
	sink := secretSink{save: f.save, show: f.show, flag: "--show-secret", what: "signing secret"}
	path, err := sink.prepare()
	if err != nil {
		return nil, err
	}
	res, err := r.Call("webhook_create", map[string]string{"endpoint": u, "events": evs})
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	m, _ := res.Data.(map[string]any)
	out := map[string]any{"id": str(m, "id"), "endpoint": u, "events": strings.Split(evs, ",")}
	if err := sink.deliver(out, "signing_secret", str(m, "signing_secret"), path, "resend webhooks delete "+str(m, "id")); err != nil {
		return nil, err
	}
	return out, nil
}

func hooksUpdate(r *apikit.Run, f *hookFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("webhooks", "update", set, "url", "events", "status"); err != nil {
		return nil, err
	}
	id, err := hookID(r, "update")
	if err != nil {
		return nil, err
	}
	body := map[string]string{"webhook_id": id}
	if set["url"] {
		u, err := hookURL(f.url)
		if err != nil {
			return nil, err
		}
		body["endpoint"] = u
	}
	if set["events"] {
		evs, err := hookEvents(f.events)
		if err != nil {
			return nil, err
		}
		body["events"] = evs
	}
	if set["status"] {
		if f.status != "enabled" && f.status != "disabled" {
			return nil, apikit.Usage("--status must be enabled or disabled")
		}
		body["status"] = f.status
	}
	if len(body) == 1 {
		return nil, apikit.Usage("nothing to change: give --url, --events or --status")
	}
	res, err := r.Call("webhook_update", body)
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	return map[string]any{"updated": id}, nil
}

func hooksRotate(r *apikit.Run, f *hookFlags, set map[string]bool) (any, error) {
	if err := onlyFlags("webhooks", "rotate-secret", set, "save", "show-secret"); err != nil {
		return nil, err
	}
	id, err := hookID(r, "rotate-secret")
	if err != nil {
		return nil, err
	}
	sink := secretSink{save: f.save, show: f.show, flag: "--show-secret", what: "signing secret"}
	path, err := sink.prepare()
	if err != nil {
		return nil, err
	}
	res, err := r.Call("webhook_rotate_secret", map[string]string{"webhook_id": id})
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return res.Data, nil
	}
	m, _ := res.Data.(map[string]any)
	out := map[string]any{"id": id, "note": "the previous secret keeps verifying payloads for 24 hours"}
	// Rotation has nothing to undo: if the new secret cannot be kept, rotate again.
	if err := sink.deliver(out, "signing_secret", str(m, "signing_secret"), path, "resend webhooks rotate-secret "+id+" --show-secret"); err != nil {
		return nil, err
	}
	return out, nil
}

func hooksDelete(r *apikit.Run, set map[string]bool) (any, error) {
	if err := onlyFlags("webhooks", "delete", set); err != nil {
		return nil, err
	}
	id, err := hookID(r, "delete")
	if err != nil {
		return nil, err
	}
	if err := requireDestructive(r, "deleting a webhook (events stop being delivered)"); err != nil {
		return nil, err
	}
	cur, err := readCall(r, "webhook_get", map[string]string{"webhook_id": id})
	if err != nil {
		return nil, fmt.Errorf("cannot find webhook %s, so nothing was deleted: %w", id, err)
	}
	cm, _ := cur.Data.(map[string]any)
	view := hookView(cm)
	res, err := r.Call("webhook_delete", map[string]string{"webhook_id": id})
	if err != nil {
		return nil, explain(err)
	}
	if r.DryRun() {
		return map[string]any{"dry_run": true, "would_delete": view, "request": res.Data}, nil
	}
	return map[string]any{"deleted": view}, nil
}
