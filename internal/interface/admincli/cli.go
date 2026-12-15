// SPDX-License-Identifier: AGPL-3.0-only

// Package admincli is the command line of the operators: `relay admin`. It calls the admin API of a running relay
// with an API token (ADR-0009 §3), and never opens the database, so it works the same wherever the relay runs.
package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mycroblog/relay/internal/interface/adminapi"
)

// The variables that tell the command line where the relay is and who asks.
const (
	URLVariable   = "RELAY_ADMIN_URL"
	TokenVariable = "RELAY_ADMIN_TOKEN" //nolint:gosec // G101: the name of a variable, not a credential
)

const usage = `usage: relay admin [-json] <command>

  me                                     who the token stands for
  settings                               show the relay's settings
  settings set [-join-mode approval|open] [-display-name ...] [-summary ...] [-retention 72h]
      [-log-limit bytes] [-attribute-retention 720h] [-width n] [condition]
  participants [-approval pending|accepted|rejected|left]
  participant <host>                     one participant, with how the delivery to it fares
  approve | refuse | pause | resume <host>
  condition <host> [condition]           change a participant's own condition
  blocks                                 the blocked domains
  block <domain> [reason]
  unblock <domain>
  keys                                   the relay's key, and a change of keys that goes on
  keys end-rotation                      end a change of keys before every participant switched
  operators                              the relay's operators
  changes [-target ...] [-limit n] [-cursor ...]

A condition is any of these; a list is separated by commas, and an empty one removes it:
  [-include-tags a,b] [-exclude-tags a,b] [-include-langs ja,en] [-exclude-langs ja,en] [-reject-unlabeled=true|false]

` + URLVariable + ` is the relay's address, such as https://relay.example, and ` + TokenVariable + ` an API
token that an operator issued in the admin screen`

// ErrUsage is a command that is not understood.
var ErrUsage = errors.New(usage)

type client struct {
	base, token string
	http        *http.Client
	out         io.Writer
	json        bool
}

// Run runs one command.
func Run(ctx context.Context, args, environ []string, stdout io.Writer) error {
	c := &client{out: stdout, http: &http.Client{
		Timeout: time.Minute,
		// The token goes to the address given, and nowhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if len(args) > 0 && args[0] == "-json" {
		c.json, args = true, args[1:]
	}
	if len(args) == 0 {
		return ErrUsage
	}
	if args[0] == "help" {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	for _, kv := range environ {
		switch k, v, _ := strings.Cut(kv, "="); k {
		case URLVariable:
			c.base = strings.TrimRight(v, "/")
		case TokenVariable:
			c.token = v
		}
	}
	if err := c.check(); err != nil {
		return err
	}
	return c.run(ctx, args[0], args[1:])
}

func (c *client) check() error {
	if c.base == "" || c.token == "" {
		return errors.New(URLVariable + " and " + TokenVariable + " are required")
	}
	u, err := url.Parse(c.base)
	if err != nil || u.Host == "" || u.Path != "" {
		return errors.New(URLVariable + ": must be like https://relay.example")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || (u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()))) {
		return errors.New(URLVariable + ": must be https, so that nobody reads the token on the way; http only for this machine")
	}
	return nil
}

func (c *client) run(ctx context.Context, cmd string, args []string) error {
	one := func() (string, error) {
		if len(args) != 1 || args[0] == "" {
			return "", ErrUsage
		}
		return url.PathEscape(strings.ToLower(args[0])), nil
	}
	switch cmd {
	case "settings":
		if len(args) > 0 && args[0] == "set" {
			return c.setSettings(ctx, args[1:])
		}
	case "participants":
		return c.participants(ctx, args)
	case "participant":
		host, err := one()
		if err != nil {
			return err
		}
		var v adminapi.ParticipantDetail
		return c.show(ctx, http.MethodGet, "/participants/"+host, nil, &v, func(w io.Writer) { writeDetail(w, v) })
	case "approve", "refuse", "pause", "resume":
		host, err := one()
		if err != nil {
			return err
		}
		var v adminapi.Participant
		return c.show(ctx, http.MethodPost, "/participants/"+host+"/"+cmd, nil, &v, func(w io.Writer) { writeParticipants(w, v) })
	case "condition":
		return c.condition(ctx, args)
	case "block":
		if len(args) < 1 || args[0] == "" {
			return ErrUsage
		}
		return c.call(ctx, http.MethodPut, "/blocks/"+url.PathEscape(args[0]), map[string]string{"reason": strings.Join(args[1:], " ")}, nil)
	case "unblock":
		domain, err := one()
		if err != nil {
			return err
		}
		return c.call(ctx, http.MethodDelete, "/blocks/"+domain, nil, nil)
	case "changes":
		return c.changes(ctx, args)
	case "keys":
		if len(args) == 1 && args[0] == "end-rotation" {
			var v adminapi.Keys
			return c.show(ctx, http.MethodPost, "/keys/end-rotation", nil, &v, func(w io.Writer) { writeKeys(w, v) })
		}
	}
	if len(args) != 0 {
		return ErrUsage
	}
	switch cmd {
	case "me":
		var v adminapi.Me
		return c.show(ctx, http.MethodGet, "/me", nil, &v, func(w io.Writer) { row(w, v.Kind, v.Name, access(v.Write)) })
	case "settings":
		var v adminapi.Settings
		return c.show(ctx, http.MethodGet, "/settings", nil, &v, func(w io.Writer) { writeSettings(w, v) })
	case "blocks":
		var v []adminapi.Block
		return c.show(ctx, http.MethodGet, "/blocks", nil, &v, func(w io.Writer) {
			for _, b := range v {
				row(w, b.Domain, stamp(&b.CreatedAt), b.Reason)
			}
		})
	case "keys":
		var v adminapi.Keys
		return c.show(ctx, http.MethodGet, "/keys", nil, &v, func(w io.Writer) { writeKeys(w, v) })
	case "operators":
		var v []adminapi.Operator
		return c.show(ctx, http.MethodGet, "/operators", nil, &v, func(w io.Writer) {
			for _, o := range v {
				row(w, o.Id, o.Name)
			}
		})
	}
	return ErrUsage
}

// call makes a request, and reads the answer into v unless it is nil.
func (c *client) call(ctx context.Context, method, path string, body, v any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+adminapi.BaseURL+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		var e adminapi.Error
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			return fmt.Errorf("the relay answered %s", res.Status)
		}
		if e.Message != nil {
			return fmt.Errorf("%s: %s", e.Error, *e.Message)
		}
		return errors.New(e.Error)
	}
	if v == nil || len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("the relay's answer: %w", err)
	}
	return nil
}

// show makes a request and writes the answer: as JSON when asked, as write does otherwise.
func (c *client) show(ctx context.Context, method, path string, body, v any, write func(io.Writer)) error {
	if err := c.call(ctx, method, path, body, v); err != nil {
		return err
	}
	if c.json {
		e := json.NewEncoder(c.out)
		e.SetIndent("", "  ")
		return e.Encode(v)
	}
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	write(w)
	return w.Flush()
}

func flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parse reads the flags, and requires that nothing follows them.
func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n\n%w", err, ErrUsage)
	}
	if fs.NArg() != 0 {
		return ErrUsage
	}
	return nil
}

// conditionFlags change the parts of a condition that are given.
func conditionFlags(fs *flag.FlagSet, v *adminapi.Condition) {
	list := func(name string, to **[]string) {
		fs.Func(name, "", func(s string) error {
			l := []string{}
			for p := range strings.SplitSeq(s, ",") {
				if p = strings.TrimSpace(p); p != "" {
					l = append(l, p)
				}
			}
			*to = &l
			return nil
		})
	}
	list("include-tags", &v.IncludeTags)
	list("exclude-tags", &v.ExcludeTags)
	list("include-langs", &v.IncludeLangs)
	list("exclude-langs", &v.ExcludeLangs)
	fs.BoolFunc("reject-unlabeled", "", func(s string) error {
		b, err := strconv.ParseBool(s)
		v.RejectUnlabeled = &b
		return err
	})
}

func (c *client) setSettings(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return ErrUsage
	}
	// The flags are read twice: first to refuse a mistake before anything is asked of the relay.
	read := func(v *adminapi.Settings) error {
		fs := flags("settings set")
		fs.Func("join-mode", "", func(s string) error { v.JoinMode = adminapi.SettingsJoinMode(s); return nil })
		fs.StringVar(&v.DisplayName, "display-name", v.DisplayName, "")
		fs.StringVar(&v.Summary, "summary", v.Summary, "")
		seconds := func(to *int64) func(string) error {
			return func(s string) error {
				d, err := time.ParseDuration(s)
				*to = int64(d / time.Second)
				return err
			}
		}
		fs.Func("retention", "", seconds(&v.RetentionSeconds))
		fs.Func("attribute-retention", "", seconds(&v.AttributeRetentionSeconds))
		fs.Int64Var(&v.LogLimit, "log-limit", v.LogLimit, "")
		fs.IntVar(&v.Width, "width", v.Width, "")
		conditionFlags(fs, &v.Condition)
		return parse(fs, args)
	}
	if err := read(&adminapi.Settings{}); err != nil {
		return err
	}
	var v adminapi.Settings
	if err := c.call(ctx, http.MethodGet, "/settings", nil, &v); err != nil {
		return err
	}
	if err := read(&v); err != nil {
		return err
	}
	var now adminapi.Settings
	return c.show(ctx, http.MethodPut, "/settings", v, &now, func(w io.Writer) { writeSettings(w, now) })
}

func (c *client) condition(ctx context.Context, args []string) error {
	if len(args) < 2 || args[0] == "" {
		return ErrUsage
	}
	read := func(v *adminapi.Condition) error {
		fs := flags("condition")
		conditionFlags(fs, v)
		return parse(fs, args[1:])
	}
	if err := read(&adminapi.Condition{}); err != nil {
		return err
	}
	path := "/participants/" + url.PathEscape(strings.ToLower(args[0]))
	var p adminapi.Participant
	if err := c.call(ctx, http.MethodGet, path, nil, &p); err != nil {
		return err
	}
	if err := read(&p.Condition); err != nil {
		return err
	}
	var now adminapi.Participant
	return c.show(ctx, http.MethodPut, path+"/condition", p.Condition, &now, func(w io.Writer) { writeCondition(w, now.Condition) })
}

func (c *client) participants(ctx context.Context, args []string) error {
	fs := flags("participants")
	approval := fs.String("approval", "", "")
	if err := parse(fs, args); err != nil {
		return err
	}
	path := "/participants"
	if *approval != "" {
		path += "?" + url.Values{"approval": {*approval}}.Encode()
	}
	var v []adminapi.Participant
	return c.show(ctx, http.MethodGet, path, nil, &v, func(w io.Writer) { writeParticipants(w, v...) })
}

func (c *client) changes(ctx context.Context, args []string) error {
	fs := flags("changes")
	target, cursor := fs.String("target", "", ""), fs.String("cursor", "", "")
	limit := fs.Int("limit", 50, "")
	if err := parse(fs, args); err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if *target != "" {
		q.Set("target", *target)
	}
	if *cursor != "" {
		q.Set("cursor", *cursor)
	}
	var v adminapi.ChangePage
	return c.show(ctx, http.MethodGet, "/changes?"+q.Encode(), nil, &v, func(w io.Writer) {
		for _, ch := range v.Changes {
			row(w, stamp(&ch.At), string(ch.Who.Kind)+":"+ch.Who.Name, ch.Action, ch.Target, compact(ch.Before)+" -> "+compact(ch.After))
		}
		if v.Next != nil {
			row(w, "more: -cursor "+*v.Next)
		}
	})
}
