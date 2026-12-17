//go:build interop

package interop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// server is one real server: how to act on it as its user `poster`, and how to read its database. The tests
// look in the database because a server's own search fetches what it does not know.
type server struct {
	host string
	db   string
	// join makes the server follow the relay, and joined reads what it thinks of it.
	join   func(ctx context.Context, relay string) error
	joined string // SQL: 1 when the relay is accepted
	// followed reads whether the relay follows the server's own relay back; only Akkoma minds.
	followed string
	// leave makes it leave the relay: join joins it again.
	leave func(ctx context.Context, relay string) error
	// SQL with %[1]s for the URI as a literal: whether the server has the live post, its text, the display
	// name of the actor, whether anyone is recorded as boosting or liking the post.
	has, text, name, boosted, liked string
	// pinned reads whether the post is among its author's pins.
	pinned string
	// moved reads whether the server holds that the author moved.
	moved string

	post   func(ctx context.Context, text, visibility string) (post, error)
	edit   func(ctx context.Context, p post, text string) error
	remove func(ctx context.Context, p post) error
	boost  func(ctx context.Context, p post) error
	// unboost takes the boost back.
	unboost func(ctx context.Context, p post) error
	like    func(ctx context.Context, p post) error
	pin     func(ctx context.Context, p post) error
	// unpin is set where a deleted post keeps its place among the few that can be pinned.
	unpin  func(ctx context.Context, p post) error
	rename func(ctx context.Context, name string) error
}

// post is a post on its own server.
type post struct{ id, uri string }

// discard takes away a post that may be pinned.
func (s *server) discard(t *testing.T, p post) {
	ctx := context.WithoutCancel(t.Context())
	if s.unpin != nil {
		if err := s.unpin(ctx, p); err != nil {
			t.Errorf("%s: unpinning: %v", s.host, err)
		}
	}
	if err := s.remove(ctx, p); err != nil {
		t.Errorf("%s: deleting: %v", s.host, err)
	}
}

// queries bounds the processes that read the databases at a time.
var queries = make(chan struct{}, 16)

// sql runs a query that returns at most one value.
func sql(ctx context.Context, db, query string) (string, error) {
	queries <- struct{}{}
	defer func() { <-queries }()
	out, err := exec.CommandContext(ctx, "docker", "exec", "relay-interop-db-1",
		"psql", "-U", "postgres", "-d", db, "-AtX", "-v", "ON_ERROR_STOP=1", "-c", query).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// read runs one of the server's queries about uri.
func (s *server) read(ctx context.Context, query, uri string) (string, error) {
	return sql(ctx, s.db, fmt.Sprintf(query, "'"+strings.ReplaceAll(uri, "'", "''")+"'"))
}

// run runs a command in a container of the stack.
func run(ctx context.Context, service string, args ...string) error {
	out, err := exec.CommandContext(ctx, "docker", append([]string{"compose", "-p", "relay-interop", "exec", "-T", service}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", service, err, out)
	}
	return nil
}

// api calls a JSON API. A nil body sends none, and out may be nil.
func api(ctx context.Context, c *http.Client, token, method, u string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s = %d: %.300s", method, u, res.StatusCode, b)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s %s: %w: %.300s", method, u, err, b)
	}
	return nil
}

// mastodonAPI fills in the actions of a server that speaks Mastodon's client API.
func mastodonAPI(s *server, c *http.Client, token string) {
	base := "https://" + s.host + "/api/v1"
	act := func(action string) func(context.Context, post) error {
		return func(ctx context.Context, p post) error {
			return api(ctx, c, token, http.MethodPost, base+"/statuses/"+p.id+"/"+action, nil, nil)
		}
	}
	s.post = func(ctx context.Context, text, visibility string) (post, error) {
		var o struct{ ID, URI string }
		err := api(ctx, c, token, http.MethodPost, base+"/statuses", map[string]any{"status": text, "visibility": visibility}, &o)
		return post{o.ID, o.URI}, err
	}
	s.edit = func(ctx context.Context, p post, text string) error {
		return api(ctx, c, token, http.MethodPut, base+"/statuses/"+p.id, map[string]any{"status": text}, nil)
	}
	s.remove = func(ctx context.Context, p post) error {
		return api(ctx, c, token, http.MethodDelete, base+"/statuses/"+p.id, nil, nil)
	}
	s.boost, s.unboost, s.like, s.pin = act("reblog"), act("unreblog"), act("favourite"), act("pin")
	s.rename = func(ctx context.Context, name string) error {
		return api(ctx, c, token, http.MethodPatch, base+"/accounts/update_credentials", map[string]any{"display_name": name}, nil)
	}
}

func mastodon(service, host, db, token string, c *http.Client) *server {
	s := &server{host: host, db: db,
		joined:  `SELECT count(*) FROM relays WHERE inbox_url = %[1]s AND state = 2`,
		has:     `SELECT count(*) FROM statuses WHERE uri = %[1]s AND deleted_at IS NULL`,
		text:    `SELECT text FROM statuses WHERE uri = %[1]s AND deleted_at IS NULL`,
		name:    `SELECT display_name FROM accounts WHERE uri = %[1]s`,
		boosted: `SELECT count(*) FROM statuses b JOIN statuses s ON s.id = b.reblog_of_id WHERE s.uri = %[1]s AND b.deleted_at IS NULL`,
		liked:   `SELECT count(*) FROM favourites f JOIN statuses s ON s.id = f.status_id WHERE s.uri = %[1]s`,
		pinned:  `SELECT count(*) FROM status_pins p JOIN statuses s ON s.id = p.status_id WHERE s.uri = %[1]s`,
		moved:   `SELECT count(*) FROM accounts WHERE uri = %[1]s AND moved_to_account_id IS NOT NULL`,
		join: func(ctx context.Context, relay string) error {
			err := run(ctx, service, "bin/rails", "runner",
				`Relay.where(inbox_url: "https://`+relay+`/inbox").first_or_create!.enable!`)
			return err
		}}
	s.leave = func(ctx context.Context, relay string) error {
		return run(ctx, service, "bin/rails", "runner", `Relay.find_by!(inbox_url: "https://`+relay+`/inbox").disable!`)
	}
	mastodonAPI(s, c, token)
	return s
}

func misskey(admin, token string, c *http.Client) *server {
	s := &server{host: "misskey.test", db: "misskey",
		joined:  `SELECT count(*) FROM relay WHERE inbox = %[1]s AND status = 'accepted'`,
		has:     `SELECT count(*) FROM note WHERE uri = %[1]s`,
		text:    `SELECT text FROM note WHERE uri = %[1]s`,
		name:    `SELECT name FROM "user" WHERE uri = %[1]s`,
		boosted: `SELECT count(*) FROM note b JOIN note s ON s.id = b."renoteId" WHERE s.uri = %[1]s`,
		liked:   `SELECT count(*) FROM note_reaction r JOIN note s ON s.id = r."noteId" WHERE s.uri = %[1]s`,
		pinned:  `SELECT count(*) FROM user_note_pining p JOIN note s ON s.id = p."noteId" WHERE s.uri = %[1]s`,
		moved:   `SELECT count(*) FROM "user" WHERE uri = %[1]s AND "movedToUri" IS NOT NULL`}
	call := func(ctx context.Context, token, endpoint string, body map[string]any, out any) error {
		body["i"] = token
		return api(ctx, c, "", http.MethodPost, "https://misskey.test/api/"+endpoint, body, out)
	}
	s.join = func(ctx context.Context, relay string) error {
		return call(ctx, admin, "admin/relays/add", map[string]any{"inbox": "https://" + relay + "/inbox"}, nil)
	}
	s.leave = func(ctx context.Context, relay string) error {
		return call(ctx, admin, "admin/relays/remove", map[string]any{"inbox": "https://" + relay + "/inbox"}, nil)
	}
	s.unboost = func(ctx context.Context, p post) error {
		return call(ctx, token, "notes/unrenote", map[string]any{"noteId": p.id}, nil)
	}
	s.post = func(ctx context.Context, text, visibility string) (post, error) {
		var o struct {
			CreatedNote struct{ ID string } `json:"createdNote"`
		}
		if visibility == "unlisted" {
			visibility = "home"
		}
		err := call(ctx, token, "notes/create", map[string]any{"text": text, "visibility": visibility}, &o)
		return post{o.CreatedNote.ID, "https://misskey.test/notes/" + o.CreatedNote.ID}, err
	}
	s.remove = func(ctx context.Context, p post) error {
		return call(ctx, token, "notes/delete", map[string]any{"noteId": p.id}, nil)
	}
	s.boost = func(ctx context.Context, p post) error {
		return call(ctx, token, "notes/create", map[string]any{"renoteId": p.id, "visibility": "public"}, nil)
	}
	s.like = func(ctx context.Context, p post) error {
		return call(ctx, token, "notes/reactions/create", map[string]any{"noteId": p.id, "reaction": "👍"}, nil)
	}
	s.pin = func(ctx context.Context, p post) error {
		return call(ctx, token, "i/pin", map[string]any{"noteId": p.id}, nil)
	}
	s.rename = func(ctx context.Context, name string) error {
		return call(ctx, token, "i/update", map[string]any{"name": name}, nil)
	}
	return s
}

func akkoma(token string, c *http.Client) *server {
	s := &server{host: "akkoma.test", db: "akkoma",
		joined: `SELECT count(*) FROM following_relationships f JOIN users u ON u.id = f.follower_id JOIN users t ON t.id = f.following_id
			WHERE u.ap_id = 'https://akkoma.test/relay' AND t.ap_id = %[1]s AND f.state = 2`,
		followed: `SELECT count(*) FROM following_relationships f JOIN users u ON u.id = f.follower_id JOIN users t ON t.id = f.following_id
			WHERE u.ap_id = %[1]s AND t.ap_id = 'https://akkoma.test/relay' AND f.state = 2`,
		has:     `SELECT count(*) FROM objects WHERE data->>'id' = %[1]s AND data->>'type' <> 'Tombstone'`,
		text:    `SELECT data->>'content' FROM objects WHERE data->>'id' = %[1]s`,
		name:    `SELECT name FROM users WHERE ap_id = %[1]s`,
		boosted: `SELECT count(*) FROM activities WHERE data->>'type' = 'Announce' AND data->>'object' = %[1]s`,
		liked:   `SELECT count(*) FROM activities WHERE data->>'type' = 'Like' AND data->>'object' = %[1]s`,
		pinned:  `SELECT count(*) FROM users WHERE pinned_objects ? %[1]s`,
		moved:   `SELECT 0 FROM users WHERE ap_id = %[1]s`, // it keeps no such thing
		join: func(ctx context.Context, relay string) error {
			err := run(ctx, "akkoma", "/opt/akkoma/bin/pleroma_ctl", "relay", "follow", "https://"+relay+"/actor")
			return err
		}}
	s.leave = func(ctx context.Context, relay string) error {
		return run(ctx, "akkoma", "/opt/akkoma/bin/pleroma_ctl", "relay", "unfollow", "https://"+relay+"/actor")
	}
	mastodonAPI(s, c, token)
	return s
}

func gotosocial(token string, c *http.Client) *server {
	s := &server{host: "gts.test", db: "gts",
		joined:  `SELECT count(*) FROM follows f JOIN accounts a ON a.id = f.target_account_id WHERE a.uri = %[1]s`,
		has:     `SELECT count(*) FROM statuses WHERE uri = %[1]s`,
		text:    `SELECT content FROM statuses WHERE uri = %[1]s`,
		name:    `SELECT display_name FROM accounts WHERE uri = %[1]s`,
		boosted: `SELECT count(*) FROM statuses b JOIN statuses s ON s.id = b.boost_of_id WHERE s.uri = %[1]s`,
		liked:   `SELECT count(*) FROM status_faves f JOIN statuses s ON s.id = f.status_id WHERE s.uri = %[1]s`,
		pinned:  `SELECT count(*) FROM status_pins p JOIN statuses s ON s.id = p.status_id WHERE s.uri = %[1]s`,
		moved:   `SELECT count(*) FROM accounts WHERE uri = %[1]s AND moved_to_uri <> ''`}
	mastodonAPI(s, c, token)
	s.join = func(ctx context.Context, relay string) error {
		// The server subscribes, and the user lets the relay have their posts.
		body := map[string]any{"relay_actor_uri": "https://" + relay + "/actor", "public": true, "unlisted": true, "match_by_default": true}
		return errors.Join(api(ctx, c, token, http.MethodPost, "https://gts.test/api/v1/admin/relay_subscriptions", body, nil),
			api(ctx, c, token, http.MethodPost, "https://gts.test/api/v1/relay_pushes", body, nil))
	}
	s.leave = func(ctx context.Context, relay string) error {
		var errs []error
		for _, path := range []string{"admin/relay_subscriptions", "relay_pushes"} {
			var relays []map[string]any
			if err := api(ctx, c, token, http.MethodGet, "https://gts.test/api/v1/"+path, nil, &relays); err != nil {
				errs = append(errs, err)
			}
			for _, r := range relays {
				if fmt.Sprint(r["relay_actor_uri"]) == "https://"+relay+"/actor" {
					errs = append(errs, api(ctx, c, token, http.MethodDelete, fmt.Sprintf("https://gts.test/api/v1/%s/%v", path, r["id"]), nil, nil))
				}
			}
		}
		return errors.Join(errs...)
	}
	return s
}

func my(token string, c *http.Client) *server {
	s := &server{host: "my.test", db: "my",
		joined: `SELECT count(*) FROM relays r JOIN relay_states s ON s.relay_id = r.id WHERE r.url = %[1]s AND s.state = 'accepted'`,
		// What a deleted account wrote is hidden at once, and erased later.
		has: `SELECT count(*) FROM statuses s JOIN status_heads h ON h.status_id = s.id WHERE s.uri = %[1]s
			AND NOT EXISTS (SELECT 1 FROM account_lifecycle_states l WHERE l.account_id = s.author_account_id AND l.state = 'deleted')`,
		text: `SELECT b.content_html FROM statuses s JOIN status_heads h ON h.status_id = s.id
			JOIN status_revision_bodies b ON b.revision_id = h.revision_id WHERE s.uri = %[1]s LIMIT 1`,
		name: `SELECT r.display_name FROM accounts a JOIN account_profile_heads h ON h.account_id = a.id
			JOIN account_profile_revisions r ON r.id = h.revision_id WHERE a.uri = %[1]s`,
		boosted: `SELECT count(*) FROM boosts b JOIN statuses s ON s.id = b.status_id WHERE s.uri = %[1]s`,
		liked: `SELECT (SELECT count(*) FROM favourites f WHERE f.status_id = s.id) + (SELECT count(*) FROM reactions r WHERE r.status_id = s.id)
			FROM statuses s WHERE s.uri = %[1]s`,
		pinned: `SELECT count(*) FROM status_pins p JOIN statuses s ON s.id = p.status_id WHERE s.uri = %[1]s`,
		moved:  `SELECT count(*) FROM account_moves m JOIN accounts a ON a.id = m.account_id WHERE a.uri = %[1]s`}
	call := func(ctx context.Context, method, path string, body, out any) error {
		return api(ctx, c, token, method, "https://my.test/api/v1"+path, body, out)
	}
	act := func(action string) func(context.Context, post) error {
		return func(ctx context.Context, p post) error {
			return call(ctx, http.MethodPost, "/statuses/"+p.id+"/"+action, nil, nil)
		}
	}
	id := func(ctx context.Context, relay string) (string, error) {
		return sql(ctx, "my", "SELECT id FROM relays WHERE url = 'https://"+relay+"/inbox'")
	}
	s.join = func(ctx context.Context, relay string) error {
		if known, err := id(ctx, relay); err == nil && known != "" {
			return run(ctx, "my", "my", "admin", "relay", "follow", known)
		}
		return run(ctx, "my", "my", "admin", "relay", "create", "https://"+relay+"/inbox")
	}
	s.leave = func(ctx context.Context, relay string) error {
		known, err := id(ctx, relay)
		if err != nil {
			return err
		}
		return run(ctx, "my", "my", "admin", "relay", "unfollow", known)
	}
	s.post = func(ctx context.Context, text, visibility string) (post, error) {
		var o struct{ ID, URI string }
		err := call(ctx, http.MethodPost, "/statuses", map[string]any{"text": text, "visibility": visibility}, &o)
		return post{o.ID, o.URI}, err
	}
	s.edit = func(ctx context.Context, p post, text string) error {
		return call(ctx, http.MethodPut, "/statuses/"+p.id, map[string]any{"text": text}, nil)
	}
	s.remove = func(ctx context.Context, p post) error {
		return call(ctx, http.MethodDelete, "/statuses/"+p.id, nil, nil)
	}
	s.boost, s.unboost, s.like, s.pin = act("boost"), act("unboost"), act("favourite"), act("pin")
	s.unpin = func(ctx context.Context, p post) error {
		return call(ctx, http.MethodDelete, "/statuses/"+p.id+"/pin", nil, nil)
	}
	s.rename = func(ctx context.Context, name string) error {
		return call(ctx, http.MethodPatch, "/accounts/update_credentials", map[string]any{"display_name": name}, nil)
	}
	return s
}

// browser walks through the sign-in screens that have no API.
type browser struct{ c *http.Client }

func newBrowser(c *http.Client) (*browser, error) {
	jar, err := cookiejar.New(nil)
	return &browser{&http.Client{Transport: c.Transport, Timeout: c.Timeout, Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, err
}

// do sends a form, or a GET when form is nil, and returns where it redirects and the page.
func (b *browser) do(ctx context.Context, u string, form url.Values) (location *url.URL, page string, err error) {
	method, body := http.MethodGet, ""
	if form != nil {
		method, body = http.MethodPost, form.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, strings.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://"+req.URL.Host)
	}
	res, err := b.c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = res.Body.Close() }()
	p, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, "", err
	}
	if res.StatusCode >= 400 {
		return nil, "", fmt.Errorf("%s %s = %d: %.300s", method, u, res.StatusCode, p)
	}
	if l := res.Header.Get("Location"); l != "" {
		location, err = req.URL.Parse(l)
	}
	return location, string(p), err
}

// code reads the authorization code from a redirect.
func code(location *url.URL) (string, error) {
	if location == nil || location.Query().Get("code") == "" {
		return "", fmt.Errorf("no authorization code in %v", location)
	}
	return location.Query().Get("code"), nil
}

// signInGoToSocial gets a token of poster@gts.test with the scopes.
func signInGoToSocial(ctx context.Context, c *http.Client, password, scopes string) (string, error) {
	const base, oob = "https://gts.test", "urn:ietf:wg:oauth:2.0:oob"
	var app struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	if err := api(ctx, c, "", http.MethodPost, base+"/api/v1/apps", map[string]string{"client_name": "interop", "redirect_uris": oob, "scopes": scopes}, &app); err != nil {
		return "", err
	}
	b, err := newBrowser(c)
	if err != nil {
		return "", err
	}
	authorize := base + "/oauth/authorize?" + url.Values{"client_id": {app.ID}, "redirect_uri": {oob}, "response_type": {"code"}, "scope": {scopes}}.Encode()
	if _, _, err = b.do(ctx, authorize, nil); err != nil {
		return "", err
	}
	if _, _, err = b.do(ctx, base+"/auth/sign_in", url.Values{"username": {"poster@gts.test"}, "password": {password}}); err != nil {
		return "", err
	}
	if _, _, err = b.do(ctx, authorize, nil); err != nil {
		return "", err
	}
	l, _, err := b.do(ctx, authorize, url.Values{})
	if err != nil {
		return "", err
	}
	cd, err := code(l)
	if err != nil {
		return "", err
	}
	var t struct {
		Token string `json:"access_token"`
	}
	err = api(ctx, c, "", http.MethodPost, base+"/oauth/token", map[string]string{"grant_type": "authorization_code", "client_id": app.ID,
		"client_secret": app.Secret, "redirect_uri": oob, "code": cd}, &t)
	return t.Token, err
}

var csrfToken = regexp.MustCompile(`"csrfToken":"([^"]+)"`)

// signInMy gets a token of poster@my.test as its own web client does.
func signInMy(ctx context.Context, c *http.Client, password string) (string, error) {
	const base = "https://my.test"
	b, err := newBrowser(c)
	if err != nil {
		return "", err
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	authorize := base + "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {"my-web"}, "redirect_uri": {base + "/login/callback"},
		"state": {"s"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()
	signIn, _, err := b.do(ctx, authorize, nil)
	if err != nil {
		return "", err
	}
	if signIn == nil {
		return "", errors.New("my.test did not ask to sign in")
	}
	_, page, err := b.do(ctx, signIn.String(), nil)
	if err != nil {
		return "", err
	}
	m := csrfToken.FindStringSubmatch(page)
	if m == nil {
		return "", errors.New("the sign-in screen of my.test has no csrf_token")
	}
	if _, _, err = b.do(ctx, base+"/auth/sign_in", url.Values{"csrf_token": {m[1]}, "email": {"poster@my.test"}, "password": {password},
		"return_to": {signIn.Query().Get("return_to")}}); err != nil {
		return "", err
	}
	l, _, err := b.do(ctx, authorize, nil)
	if err != nil {
		return "", err
	}
	cd, err := code(l)
	if err != nil {
		return "", err
	}
	_, page, err = b.do(ctx, base+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {"my-web"}, "code": {cd},
		"redirect_uri": {base + "/login/callback"}, "code_verifier": {verifier}})
	if err != nil {
		return "", err
	}
	var t struct {
		Token string `json:"access_token"`
	}
	err = json.Unmarshal([]byte(page), &t)
	return t.Token, err
}
