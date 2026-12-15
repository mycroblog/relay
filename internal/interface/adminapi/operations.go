// SPDX-License-Identifier: AGPL-3.0-only

package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	appadmin "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/participation"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	domain "github.com/mycroblog/relay/internal/domain/participation"
)

// GetMe tells who is logged in.
func (a *API) GetMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, meOf(a.Admin.MeOf(principalOf(r.Context()))))
}

// Logout ends the session.
func (a *API) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := a.Admin.Logout(r.Context(), c.Value); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/admin", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

// begun answers with the options of a ceremony, and keeps its secret in the browser.
func (a *API) begun(w http.ResponseWriter, r *http.Request, c appadmin.Ceremony, err error) {
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.setCeremony(w, c.Secret)
	writeJSON(w, http.StatusOK, c.Options)
}

// GetLoginMethods tells how an operator can log in.
func (a *API) GetLoginMethods(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, LoginMethods{Relay: a.Admin.Host, Oidc: a.Admin.OIDC != nil})
}

// BeginPasskeyLogin starts a login with a passkey.
func (a *API) BeginPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	c, err := a.Admin.BeginLogin(r.Context())
	a.begun(w, r, c, err)
}

// credential reads what navigator.credentials gave, as it came.
func credential(r *http.Request) ([]byte, error) {
	var v json.RawMessage
	if err := body(r, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// FinishPasskeyLogin ends a login with a passkey.
func (a *API) FinishPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	secret := a.ceremony(w, r)
	b, err := credential(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	l, err := a.Admin.FinishLogin(r.Context(), secret, b)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.loggedIn(w, l)
}

// BeginOIDC starts a login, an enrollment or a link with the OIDC provider.
func (a *API) BeginOIDC(w http.ResponseWriter, r *http.Request) {
	var v BeginOIDCJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	invitation := ""
	if v.Invitation != nil {
		invitation = *v.Invitation
	}
	redirect, secret, err := a.Admin.BeginOIDC(r.Context(), string(v.Purpose), invitation, principalOf(r.Context()))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.setCeremony(w, secret)
	writeJSON(w, http.StatusOK, Redirect{Redirect: redirect})
}

// toScreen sends the browser on to a page of the screen, with the code of an error when there is one.
func (a *API) toScreen(w http.ResponseWriter, r *http.Request, page string, err error) {
	q := url.Values{}
	if err != nil {
		rec := &recorder{header: http.Header{}}
		a.fail(rec, r, err)
		q.Set("error", rec.code)
	}
	to := a.Screen + page
	if len(q) > 0 {
		to += "?" + q.Encode()
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// recorder takes the answer that fail writes, for its code.
type recorder struct {
	header http.Header
	code   string
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(int)     {}
func (r *recorder) Write(b []byte) (int, error) {
	var e Error
	if json.Unmarshal(b, &e) == nil {
		r.code = e.Error
	}
	return len(b), nil
}

// OidcCallback ends a login with the OIDC provider.
func (a *API) OidcCallback(w http.ResponseWriter, r *http.Request, params OidcCallbackParams) {
	secret := a.ceremony(w, r)
	var state, code string
	if params.State != nil {
		state = *params.State
	}
	if params.Code != nil {
		code = *params.Code
	}
	res, err := a.Admin.FinishOIDC(r.Context(), secret, state, code)
	switch {
	case err != nil:
		a.toScreen(w, r, "/login", err)
	case res.Login != nil:
		a.setSession(w, *res.Login)
		a.toScreen(w, r, "/", nil)
	default:
		a.toScreen(w, r, "/account", nil)
	}
}

// EnrollInfo tells what an invitation is for.
func (a *API) EnrollInfo(w http.ResponseWriter, r *http.Request) {
	var v InvitationSecret
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	i, err := a.Admin.Invitation(r.Context(), v.Invitation)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, InvitationInfo{Kind: InvitationInfoKind(i.Kind), Name: i.Name})
}

// BeginEnroll starts the registration of a new operator's passkey.
func (a *API) BeginEnroll(w http.ResponseWriter, r *http.Request) {
	var v BeginEnrollJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	var name, key string
	if v.Name != nil {
		name = *v.Name
	}
	if v.PasskeyName != nil {
		key = *v.PasskeyName
	}
	c, err := a.Admin.BeginEnroll(r.Context(), v.Invitation, name, key)
	a.begun(w, r, c, err)
}

// FinishEnroll ends the registration of a new operator.
func (a *API) FinishEnroll(w http.ResponseWriter, r *http.Request) {
	secret := a.ceremony(w, r)
	b, err := credential(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	l, err := a.Admin.FinishEnroll(r.Context(), secret, b)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.loggedIn(w, l)
}

// ListOperators lists the operators.
func (a *API) ListOperators(w http.ResponseWriter, r *http.Request) {
	ops, err := a.Admin.Operators(r.Context(), principalOf(r.Context()))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]Operator, 0, len(ops))
	for _, o := range ops {
		out = append(out, Operator{Id: o.ID, Name: o.Name})
	}
	writeJSON(w, http.StatusOK, out)
}

// done answers without a body, or with the error.
func (a *API) done(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RemoveOperator removes an operator.
func (a *API) RemoveOperator(w http.ResponseWriter, r *http.Request, id string) {
	a.done(w, r, a.Admin.RemoveOperator(r.Context(), principalOf(r.Context()), id))
}

// Invite invites another operator.
func (a *API) Invite(w http.ResponseWriter, r *http.Request) {
	var v InviteJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	u, expires, err := a.Admin.Invite(r.Context(), principalOf(r.Context()), v.Name)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, Invitation{Url: u, Expires: expires})
}

// ListPasskeys lists the passkeys of the operator in the session.
func (a *API) ListPasskeys(w http.ResponseWriter, r *http.Request) {
	keys, err := a.Admin.Passkeys(r.Context(), principalOf(r.Context()))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]Passkey, 0, len(keys))
	for _, k := range keys {
		out = append(out, Passkey{Id: k.ID, Name: k.Name, Created: k.Created, Used: optTime(k.Used)})
	}
	writeJSON(w, http.StatusOK, out)
}

// BeginPasskey starts the registration of another passkey.
func (a *API) BeginPasskey(w http.ResponseWriter, r *http.Request) {
	var v BeginPasskeyJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	name := ""
	if v.Name != nil {
		name = *v.Name
	}
	c, err := a.Admin.BeginPasskey(r.Context(), principalOf(r.Context()), name)
	a.begun(w, r, c, err)
}

// FinishPasskey ends the registration of another passkey.
func (a *API) FinishPasskey(w http.ResponseWriter, r *http.Request) {
	secret := a.ceremony(w, r)
	b, err := credential(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.done(w, r, a.Admin.FinishPasskey(r.Context(), principalOf(r.Context()), secret, b))
}

// RemovePasskey removes a passkey.
func (a *API) RemovePasskey(w http.ResponseWriter, r *http.Request, id string) {
	a.done(w, r, a.Admin.RemovePasskey(r.Context(), principalOf(r.Context()), id))
}

// ListIdentities lists the accounts at the OIDC provider of the operator in the session.
func (a *API) ListIdentities(w http.ResponseWriter, r *http.Request) {
	ids, err := a.Admin.Identities(r.Context(), principalOf(r.Context()))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]Identity, 0, len(ids))
	for _, i := range ids {
		out = append(out, Identity{Issuer: i.Issuer, Subject: i.Subject})
	}
	writeJSON(w, http.StatusOK, out)
}

// RemoveIdentity removes an account at the OIDC provider.
func (a *API) RemoveIdentity(w http.ResponseWriter, r *http.Request) {
	var v Identity
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	a.done(w, r, a.Admin.RemoveIdentity(r.Context(), principalOf(r.Context()), v.Issuer, v.Subject))
}

func tokenOf(t appadmin.Token) Token {
	return Token{Id: t.ID, Name: t.Name, Write: t.Write, Operator: t.Operator, Expires: t.Expires, Created: optTime(t.Created), Used: optTime(t.Used)}
}

// ListTokens lists the API tokens.
func (a *API) ListTokens(w http.ResponseWriter, r *http.Request) {
	ts, err := a.Admin.Tokens(r.Context(), principalOf(r.Context()))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]Token, 0, len(ts))
	for _, t := range ts {
		out = append(out, tokenOf(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// IssueToken issues an API token.
func (a *API) IssueToken(w http.ResponseWriter, r *http.Request) {
	var v IssueTokenJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	ttl := time.Duration(0)
	if v.Days != nil {
		ttl = time.Duration(*v.Days) * 24 * time.Hour
	}
	secret, t, err := a.Admin.IssueToken(r.Context(), principalOf(r.Context()), v.Name, v.Write, ttl)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, IssuedToken{Token: secret, Info: tokenOf(t)})
}

// RevokeToken removes an API token.
func (a *API) RevokeToken(w http.ResponseWriter, r *http.Request, id string) {
	a.done(w, r, a.Admin.RevokeToken(r.Context(), principalOf(r.Context()), id))
}

// operates answers for a principal that may not do what it asked.
func (a *API) operates(w http.ResponseWriter, r *http.Request, write bool) bool {
	if err := principalOf(r.Context()).Operates(write); err != nil {
		a.fail(w, r, err)
		return false
	}
	return true
}

// conditionOf is a condition as the API shows it, every list present.
func conditionOf(c filter.Condition) Condition {
	list := func(v []string) *[]string {
		if v == nil {
			v = []string{}
		}
		return &v
	}
	return Condition{IncludeTags: list(c.IncludeTags), ExcludeTags: list(c.ExcludeTags), IncludeLangs: list(c.IncludeLangs),
		ExcludeLangs: list(c.ExcludeLangs), RejectUnlabeled: &c.RejectUnlabeled}
}

// conditionFrom reads a condition given to the API, and bounds it.
func conditionFrom(v Condition) (filter.Condition, error) {
	var c filter.Condition
	n := 0
	for _, f := range []struct {
		in  *[]string
		out *[]string
	}{{v.IncludeTags, &c.IncludeTags}, {v.ExcludeTags, &c.ExcludeTags}, {v.IncludeLangs, &c.IncludeLangs}, {v.ExcludeLangs, &c.ExcludeLangs}} {
		if f.in == nil {
			continue
		}
		for _, s := range *f.in {
			if s = strings.TrimSpace(s); s == "" || len(s) > 200 {
				return filter.Condition{}, fmt.Errorf("%w: a tag or language of 1 to 200 bytes", participation.ErrInput)
			}
			*f.out = append(*f.out, s)
			n++
		}
	}
	if n > 1000 {
		return filter.Condition{}, fmt.Errorf("%w: at most 1000 tags and languages", participation.ErrInput)
	}
	if v.RejectUnlabeled != nil {
		c.RejectUnlabeled = *v.RejectUnlabeled
	}
	return c.Normalized(), nil
}

func (a *API) settings(ctx context.Context) (Settings, error) {
	p, err := a.Participation.Store.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	i, err := a.Intake.Store.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	width, err := a.Delivery.Width(ctx)
	if err != nil {
		return Settings{}, err
	}
	return Settings{JoinMode: SettingsJoinMode(p.JoinMode), DisplayName: p.DisplayName, Summary: p.Summary, Condition: conditionOf(i.Condition),
		RetentionSeconds: int64(i.Retention / time.Second), LogLimit: i.LogLimit, AttributeRetentionSeconds: int64(i.AttributeRetention / time.Second),
		Width: width}, nil
}

// GetSettings returns the relay's settings.
func (a *API) GetSettings(w http.ResponseWriter, r *http.Request) {
	if !a.operates(w, r, false) {
		return
	}
	s, err := a.settings(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

// PutSettings changes the relay's settings: each module takes and records its part, and only what changes.
func (a *API) PutSettings(w http.ResponseWriter, r *http.Request) {
	if !a.operates(w, r, true) {
		return
	}
	var v Settings
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	c, err := conditionFrom(v.Condition)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if err := a.putSettings(ctx, v, c); err != nil {
		a.fail(w, r, err)
		return
	}
	s, err := a.settings(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *API) putSettings(ctx context.Context, v Settings, c filter.Condition) error {
	p, err := a.Participation.Store.Settings(ctx)
	if err != nil {
		return err
	}
	i, err := a.Intake.Store.Settings(ctx)
	if err != nil {
		return err
	}
	nextP := participation.Settings{JoinMode: domain.JoinMode(v.JoinMode), DisplayName: strings.TrimSpace(v.DisplayName), Summary: strings.TrimSpace(v.Summary)}
	nextI := intake.Settings{Condition: c, Retention: time.Duration(v.RetentionSeconds) * time.Second, LogLimit: v.LogLimit,
		AttributeRetention: time.Duration(v.AttributeRetentionSeconds) * time.Second}
	if nextP != p {
		if err := a.Participation.PutSettings(ctx, nextP); err != nil {
			return err
		}
	}
	if string(mustJSON(intake.StateOf(nextI))) != string(mustJSON(intake.StateOf(i))) {
		if err := a.Intake.PutSettings(ctx, nextI); err != nil {
			return err
		}
	}
	return a.Delivery.SetWidth(ctx, v.Width)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func (a *API) keys(ctx context.Context) (Keys, error) {
	st, pending, err := a.Rotation.State(ctx)
	if pending == nil {
		pending = []string{}
	}
	return Keys{Current: st.Current, Previous: opt(st.Previous), Pending: pending}, err
}

// GetKeys tells the relay's key and the change of keys that goes on.
func (a *API) GetKeys(w http.ResponseWriter, r *http.Request) {
	if !a.operates(w, r, false) {
		return
	}
	k, err := a.keys(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

// EndRotation ends a change of keys (ADR-0005 §5).
func (a *API) EndRotation(w http.ResponseWriter, r *http.Request) {
	if !a.operates(w, r, true) {
		return
	}
	if err := a.Rotation.End(r.Context()); err != nil {
		a.fail(w, r, err)
		return
	}
	k, err := a.keys(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func participantOf(r participation.Record) Participant {
	return Participant{Host: r.Host, Actor: r.Actor, Inbox: r.Inbox, Method: ParticipantMethod(r.Method), Approval: ApprovalState(r.Approval),
		Delivery: string(r.Delivery), Software: opt(r.Software.Name), SoftwareVersion: opt(r.Software.Version), Condition: conditionOf(r.Condition),
		CreatedAt: r.CreatedAt, DeliveringSince: optTime(r.DeliveringSince), LastResponseError: opt(r.LastResponseError)}
}

// ListParticipants lists the participants.
func (a *API) ListParticipants(w http.ResponseWriter, r *http.Request, params ListParticipantsParams) {
	if !a.operates(w, r, false) {
		return
	}
	approval := domain.Approval("")
	if params.Approval != nil {
		approval = domain.Approval(*params.Approval)
	}
	rs, err := a.Participation.Store.Participants(r.Context(), approval)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]Participant, 0, len(rs))
	for _, p := range rs {
		out = append(out, participantOf(p))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) participant(ctx context.Context, host string) (participation.Record, error) {
	r, found, err := a.Participation.Store.Participant(ctx, host)
	if err != nil {
		return participation.Record{}, err
	}
	if !found {
		return participation.Record{}, participation.ErrUnknown
	}
	return r, nil
}

// administers answers for a principal that may not see, or change, the participant at host.
func (a *API) administers(w http.ResponseWriter, r *http.Request, host string, write bool) bool {
	if err := principalOf(r.Context()).Administers(host, write); err != nil {
		a.fail(w, r, err)
		return false
	}
	return true
}

// GetParticipant returns a participant with how the delivery to it fares.
func (a *API) GetParticipant(w http.ResponseWriter, r *http.Request, host Host) {
	host = strings.ToLower(host)
	if !a.administers(w, r, host, false) {
		return
	}
	ctx := r.Context()
	p, err := a.participant(ctx, host)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	st, err := a.Delivery.Status(ctx, host, !p.Condition.Empty())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	b := participantOf(p)
	d := ParticipantDetail{Actor: b.Actor, Approval: b.Approval, Condition: b.Condition, CreatedAt: b.CreatedAt, DeliveringSince: b.DeliveringSince,
		Delivery: b.Delivery, Host: b.Host, Inbox: b.Inbox, LastResponseError: b.LastResponseError, Method: ParticipantDetailMethod(b.Method),
		Software: b.Software, SoftwareVersion: b.SoftwareVersion}
	d.Status.Group, d.Status.Detached, d.Status.Behind = st.Group, st.Detached, st.Behind
	if h := st.Health; h != nil {
		d.Status.Health = &struct {
			Failures   int        `json:"failures"`
			NextTry    *time.Time `json:"next_try,omitempty"`
			Reason     string     `json:"reason"`
			StuckTries *int       `json:"stuck_tries,omitempty"`
		}{Failures: h.Failures, NextTry: optTime(h.NextTry), Reason: h.Reason}
		if h.StuckTries > 0 {
			d.Status.Health.StuckTries = ptr(h.StuckTries)
		}
	}
	d.Status.LastTaken, d.Status.LastFailed, d.Status.LastFailure = optTime(st.Report.Taken), optTime(st.Report.Failed), opt(st.Report.Failure)
	d.Status.GivenUp.Counts = map[string]int64{}
	for reason, n := range st.Report.Counts {
		d.Status.GivenUp.Counts[string(reason)] = n
	}
	type recent = struct {
		Activity *string                           `json:"activity,omitempty"`
		At       time.Time                         `json:"at"`
		Reason   DeliveryStatusGivenUpRecentReason `json:"reason"`
		Record   *string                           `json:"record,omitempty"`
		Response *string                           `json:"response,omitempty"`
	}
	d.Status.GivenUp.Recent = make([]recent, 0, len(st.Report.Recent))
	for _, g := range st.Report.Recent {
		d.Status.GivenUp.Recent = append(d.Status.GivenUp.Recent, recent{Reason: DeliveryStatusGivenUpRecentReason(g.Reason), Record: opt(g.Record),
			Activity: opt(g.Activity), Response: opt(g.Response), At: g.At})
	}
	writeJSON(w, http.StatusOK, d)
}

func (a *API) decide(w http.ResponseWriter, r *http.Request, host string, f func(context.Context, string) (domain.Participant, error)) {
	if !a.operates(w, r, true) {
		return
	}
	host = strings.ToLower(host)
	if _, err := f(r.Context(), host); err != nil {
		a.fail(w, r, err)
		return
	}
	p, err := a.participant(r.Context(), host)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, participantOf(p))
}

// ApproveParticipant accepts a server.
func (a *API) ApproveParticipant(w http.ResponseWriter, r *http.Request, host Host) {
	a.decide(w, r, host, a.Participation.Approve)
}

// RefuseParticipant refuses a server, or ends its participation.
func (a *API) RefuseParticipant(w http.ResponseWriter, r *http.Request, host Host) {
	a.decide(w, r, host, a.Participation.Refuse)
}

// PauseParticipant stops the delivery to a participant.
func (a *API) PauseParticipant(w http.ResponseWriter, r *http.Request, host Host) {
	a.decide(w, r, host, a.Participation.Pause)
}

// ResumeParticipant starts the delivery to a participant again.
func (a *API) ResumeParticipant(w http.ResponseWriter, r *http.Request, host Host) {
	a.decide(w, r, host, a.Participation.Resume)
}

// PutCondition changes a participant's own condition; its administrator may too (FR-235).
func (a *API) PutCondition(w http.ResponseWriter, r *http.Request, host Host) {
	host = strings.ToLower(host)
	if !a.administers(w, r, host, true) {
		return
	}
	var v Condition
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	c, err := conditionFrom(v)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.Participation.SetCondition(r.Context(), host, c); err != nil {
		a.fail(w, r, err)
		return
	}
	p, err := a.participant(r.Context(), host)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, participantOf(p))
}

// ListBlocks lists the blocked domains.
func (a *API) ListBlocks(w http.ResponseWriter, r *http.Request) {
	if !a.operates(w, r, false) {
		return
	}
	bs, err := a.Participation.Store.BlockList(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]Block, 0, len(bs))
	for _, b := range bs {
		out = append(out, Block{Domain: b.Domain, Reason: b.Reason, CreatedAt: b.Created})
	}
	writeJSON(w, http.StatusOK, out)
}

// PutBlock blocks a domain.
func (a *API) PutBlock(w http.ResponseWriter, r *http.Request, domain string) {
	if !a.operates(w, r, true) {
		return
	}
	var v PutBlockJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	reason := ""
	if v.Reason != nil {
		reason = strings.TrimSpace(*v.Reason)
	}
	if len(reason) > 1000 {
		a.fail(w, r, fmt.Errorf("%w: a reason of at most 1000 bytes", participation.ErrInput))
		return
	}
	a.done(w, r, a.Participation.Block(r.Context(), domain, reason))
}

// RemoveBlock removes a block.
func (a *API) RemoveBlock(w http.ResponseWriter, r *http.Request, domain string) {
	if !a.operates(w, r, true) {
		return
	}
	removed, err := a.Participation.Unblock(r.Context(), domain)
	if err == nil && !removed {
		err = participation.ErrUnknown
	}
	a.done(w, r, err)
}

// ListChanges pages the record of changes, newest first.
func (a *API) ListChanges(w http.ResponseWriter, r *http.Request, params ListChangesParams) {
	var target, cursor string
	var limit int
	if params.Target != nil {
		target = *params.Target
	}
	if params.Cursor != nil {
		cursor = *params.Cursor
	}
	if params.Limit != nil {
		limit = *params.Limit
	}
	from, err := appadmin.ParseCursor(cursor)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	cs, next, err := appadmin.Changes(r.Context(), principalOf(r.Context()), a.Sources, target, from, limit)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The changes are written as they are: their JSON is the schema's.
	out := struct {
		Changes any     `json:"changes"`
		Next    *string `json:"next,omitempty"`
	}{Changes: cs}
	if cs == nil {
		out.Changes = []any{}
	}
	if next != nil {
		out.Next = ptr(next.Encode())
	}
	writeJSON(w, http.StatusOK, out)
}

// BeginServerLogin starts the login of a participant's administrator.
func (a *API) BeginServerLogin(w http.ResponseWriter, r *http.Request) {
	var v BeginServerLoginJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	l, err := a.Admin.BeginServerLogin(r.Context(), v.Host, string(v.By))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if l.Secret != "" {
		a.setCeremony(w, l.Secret)
	}
	writeJSON(w, http.StatusOK, ServerLogin{Redirect: opt(l.Redirect), Name: opt(l.Name), Url: opt(l.URL), Value: opt(l.Value), Expires: optTime(l.Expires)})
}

// CheckDomain logs a participant's administrator in when the value is published.
func (a *API) CheckDomain(w http.ResponseWriter, r *http.Request) {
	var v CheckDomainJSONRequestBody
	if err := body(r, &v); err != nil {
		a.fail(w, r, err)
		return
	}
	l, err := a.Admin.CheckDomain(r.Context(), v.Host)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.loggedIn(w, l)
}

// ServerCallback ends the login of a participant's administrator with their account.
func (a *API) ServerCallback(w http.ResponseWriter, r *http.Request, _ ServerCallbackParams) {
	l, err := a.Admin.FinishServerLogin(r.Context(), a.ceremony(w, r), r.URL.Query())
	if err != nil {
		a.toScreen(w, r, "/server/login", err)
		return
	}
	a.setSession(w, l)
	a.toScreen(w, r, "/server", nil)
}
