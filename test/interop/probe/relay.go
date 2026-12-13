package probe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	public       = "https://www.w3.org/ns/activitystreams#Public"
	activityJSON = "application/activity+json"
	maxBody      = 1 << 20
)

// Received is a request to the inbox, as it came.
type Received struct {
	At        time.Time
	Header    http.Header
	Body      []byte
	Signature *Signature
	SignedBy  string // the owner of the key, once the HTTP signature is verified
	Type      string // of the activity
	ID        string
	Actor     string
	Object    string // the URI of the object, also when it is embedded
	Status    int    // what the relay answered
	Reason    string // why it refused
}

// Host is the host that sent it.
func (r *Received) Host() string { return hostOf(r.Actor) }

// Participant is a server that joined.
type Participant struct {
	Host       string
	Actor      string
	ActorType  string
	LitePub    bool
	Inbox      string // where deliveries go
	Follow     json.RawMessage
	FollowBack string // the state of the relay's own Follow: "", "sent", "accepted", "rejected"
	FollowID   string // of the relay's own Follow
}

// Delivery is the outcome of one POST.
type Delivery struct {
	Status int
	Body   string
}

// Relay is one relay actor.
type Relay struct {
	Host   string
	Client *http.Client

	mu           sync.Mutex
	refuseCavage map[string]bool
	key          Key
	received     []*Received
	participants map[string]*Participant
	actors       map[string]*actor
	changed      chan struct{}
	capture      string // a directory to write every request body to; empty: none
	captured     int
}

// New returns a relay at host that signs with key.
func New(host string, client *http.Client, key Key) *Relay {
	return &Relay{Host: host, Client: client, key: key, refuseCavage: map[string]bool{}, participants: map[string]*Participant{},
		actors: map[string]*actor{}, changed: make(chan struct{})}
}

// Capture writes the body of every request to the inbox to a file in dir from now on, named by the order of
// arrival, the sender's host and the activity's type. The intake's tests take real activities from there.
func (r *Relay) Capture(dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.capture = dir
}

// Actor is the URI of the relay's actor.
func (r *Relay) Actor() string { return "https://" + r.Host + "/actor" }

// Inbox is the URL that Mastodon and Misskey register.
func (r *Relay) Inbox() string { return "https://" + r.Host + "/inbox" }

// SetKey publishes and signs with another key from now on.
func (r *Relay) SetKey(k Key) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key = k
}

// Key is the key in use.
func (r *Relay) Key() Key {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.key
}

// ActorDocument is the relay's actor with the key k.
func (r *Relay) ActorDocument(k Key) map[string]any {
	a := r.Actor()
	return map[string]any{
		"@context":          []string{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"},
		"id":                a,
		"type":              "Application",
		"preferredUsername": "relay",
		"name":              "interop probe",
		"inbox":             r.Inbox(),
		"outbox":            "https://" + r.Host + "/outbox",
		"followers":         "https://" + r.Host + "/followers",
		"following":         "https://" + r.Host + "/following",
		"endpoints":         map[string]string{"sharedInbox": r.Inbox()},
		"publicKey":         map[string]string{"id": k.ID, "owner": a, "publicKeyPem": k.PublicPEM()},
	}
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/inbox":
		status, reason := r.receive(req)
		http.Error(w, reason, status)
	case req.Method != http.MethodGet:
		w.WriteHeader(http.StatusMethodNotAllowed)
	case req.URL.Path == "/actor":
		writeJSON(w, activityJSON, r.ActorDocument(r.Key()))
	case req.URL.Path == "/inbox":
		w.WriteHeader(http.StatusMethodNotAllowed)
	case req.URL.Path == "/followers" || req.URL.Path == "/following" || req.URL.Path == "/outbox":
		writeJSON(w, activityJSON, map[string]any{"@context": "https://www.w3.org/ns/activitystreams",
			"id": "https://" + r.Host + req.URL.Path, "type": "OrderedCollection", "totalItems": 0})
	case req.URL.Path == "/.well-known/webfinger":
		writeJSON(w, "application/jrd+json", map[string]any{"subject": "acct:relay@" + r.Host,
			"links": []map[string]string{{"rel": "self", "type": activityJSON, "href": r.Actor()}}})
	case req.URL.Path == "/.well-known/nodeinfo":
		writeJSON(w, "application/json", map[string]any{"links": []map[string]string{{
			"rel": "http://nodeinfo.diaspora.software/ns/schema/2.1", "href": "https://" + r.Host + "/nodeinfo/2.1"}}})
	case req.URL.Path == "/nodeinfo/2.1":
		writeJSON(w, "application/json", map[string]any{"version": "2.1", "software": map[string]string{"name": "relay-interop-probe", "version": "0"},
			"protocols": []string{"activitypub"}, "services": map[string][]string{"inbound": {}, "outbound": {}}, "openRegistrations": false,
			"usage": map[string]any{"users": map[string]any{}}, "metadata": map[string]any{}})
	default:
		http.NotFound(w, req)
	}
}

func writeJSON(w http.ResponseWriter, contentType string, v any) {
	w.Header().Set("Content-Type", contentType)
	_ = json.NewEncoder(w).Encode(v) // the test sees the failure as the peer's
}

func (r *Relay) receive(req *http.Request) (int, string) {
	body, err := io.ReadAll(io.LimitReader(req.Body, maxBody))
	if err != nil {
		return http.StatusBadRequest, err.Error()
	}
	rec := &Received{At: time.Now(), Header: req.Header.Clone(), Body: body}
	rec.Status, rec.Reason = r.accept(req, rec)
	r.mu.Lock()
	r.received = append(r.received, rec)
	if r.capture != "" {
		r.captured++
		var a struct{ Type string }
		_ = json.Unmarshal(body, &a)
		name := fmt.Sprintf("%04d-%s-%s.json", r.captured, rec.Host(), a.Type)
		_ = os.WriteFile(filepath.Join(r.capture, filepath.Base(name)), body, 0o600) // best effort: a test aid
	}
	close(r.changed)
	r.changed = make(chan struct{})
	r.mu.Unlock()
	return rec.Status, rec.Reason
}

func (r *Relay) accept(req *http.Request, rec *Received) (int, string) {
	var a struct {
		ID     string          `json:"id"`
		Type   string          `json:"type"`
		Actor  json.RawMessage `json:"actor"`
		Object json.RawMessage `json:"object"`
	}
	if err := json.Unmarshal(rec.Body, &a); err != nil {
		return http.StatusBadRequest, "not an activity: " + err.Error()
	}
	rec.ID, rec.Type, rec.Actor, rec.Object = a.ID, a.Type, URI(a.Actor), URI(a.Object)
	sig, err := ParseSignature(req, r.Host, rec.Body)
	if err != nil {
		return http.StatusUnauthorized, err.Error()
	}
	rec.Signature = sig
	r.mu.Lock()
	refused := r.refuseCavage[rec.Host()]
	r.mu.Unlock()
	if sig.Scheme == Cavage && refused {
		return http.StatusUnauthorized, "draft-cavage is refused by the test"
	}
	owner, err := r.verify(req.Context(), sig.KeyID, sig.Verify)
	if err != nil {
		return http.StatusUnauthorized, err.Error()
	}
	rec.SignedBy = owner
	if hostOf(owner) != rec.Host() {
		return http.StatusUnauthorized, "signed by another host: " + owner
	}
	switch a.Type {
	case "Follow":
		if err := r.join(req.Context(), rec); err != nil {
			return http.StatusBadRequest, err.Error()
		}
	case "Accept", "Reject":
		r.mu.Lock()
		if p := r.participants[rec.Host()]; p != nil && p.FollowID != "" && rec.Object == p.FollowID {
			p.FollowBack = map[string]string{"Accept": "accepted", "Reject": "rejected"}[a.Type]
		}
		r.mu.Unlock()
	}
	return http.StatusAccepted, ""
}

// join records the sender of a Follow and answers it, after the response to the Follow is sent.
func (r *Relay) join(ctx context.Context, rec *Received) error {
	a, err := r.fetchActor(ctx, rec.Actor, false)
	if err != nil {
		return err
	}
	p := &Participant{Host: rec.Host(), Actor: rec.Actor, ActorType: a.Type, LitePub: rec.Object == r.Actor(), Inbox: a.Inbox, Follow: rec.Body}
	if !p.LitePub && rec.Object != public {
		return fmt.Errorf("the Follow is of %q", rec.Object)
	}
	// The relay actor of an Akkoma installed since 3.20 has a null inbox, and only the shared one.
	if a.Endpoints.SharedInbox != "" && (!p.LitePub || p.Inbox == "") {
		p.Inbox = a.Endpoints.SharedInbox
	}
	r.mu.Lock()
	r.participants[p.Host] = p
	r.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		accept := map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": r.newID("accepts"), "type": "Accept",
			"actor": r.Actor(), "to": []string{p.Actor}, "object": p.Follow}
		// A server may store its Follow only after our 202.
		time.Sleep(500 * time.Millisecond)
		err := ok(r.Deliver(ctx, p.Inbox, accept))
		if err == nil && p.LitePub {
			err = r.FollowBack(ctx, p.Host)
		}
		if err != nil {
			log.Printf("probe: %s: answering the Follow of %s: %v", r.Host, p.Host, err)
		}
	}()
	return nil
}

func ok(d Delivery, err error) error {
	if err == nil && d.Status/100 != 2 {
		return fmt.Errorf("answered %d: %.300s", d.Status, d.Body)
	}
	return err
}

// FollowBack follows the actor of a server that joined.
func (r *Relay) FollowBack(ctx context.Context, host string) error {
	r.mu.Lock()
	p := r.participants[host]
	if p == nil {
		r.mu.Unlock()
		return fmt.Errorf("%s has not joined", host)
	}
	p.FollowBack, p.FollowID = "sent", r.newID("follows")
	r.mu.Unlock()
	return ok(r.Deliver(ctx, p.Inbox, r.follow(p)))
}

func (r *Relay) follow(p *Participant) map[string]any {
	return map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": p.FollowID,
		"type": "Follow", "actor": r.Actor(), "to": []string{p.Actor}, "object": p.Actor}
}

// UndoFollowBack takes FollowBack back.
func (r *Relay) UndoFollowBack(ctx context.Context, host string) error {
	r.mu.Lock()
	p := r.participants[host]
	if p == nil {
		r.mu.Unlock()
		return fmt.Errorf("%s has not joined", host)
	}
	p.FollowBack = ""
	r.mu.Unlock()
	return ok(r.Deliver(ctx, p.Inbox, map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": r.newID("undos"),
		"type": "Undo", "actor": r.Actor(), "to": []string{p.Actor}, "object": r.follow(p)}))
}

// Forget drops what the relay knows of the participant at host.
func (r *Relay) Forget(host string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.participants, host)
}

// Participant returns a copy of the participant at host, or nil.
func (r *Relay) Participant(host string) *Participant {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.participants[host]; p != nil {
		c := *p
		return &c
	}
	return nil
}

// RefuseCavage answers 401 to the draft-cavage requests of host from now on, or stops doing so.
func (r *Relay) RefuseCavage(host string, refuse bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuseCavage[host] = refuse
}

// Announce is the relay's Announce of uri.
func (r *Relay) Announce(uri string) map[string]any {
	return map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": r.newID("announces"), "type": "Announce",
		"actor": r.Actor(), "published": time.Now().UTC().Format(time.RFC3339),
		"to": []string{"https://" + r.Host + "/followers"}, "cc": []string{}, "object": uri}
}

// ActorUpdate is the relay's Update of its own actor with the key k.
func (r *Relay) ActorUpdate(k Key) map[string]any {
	doc := r.ActorDocument(k)
	return map[string]any{"@context": doc["@context"], "id": r.newID("updates"), "type": "Update", "actor": r.Actor(),
		"to": []string{public}, "object": doc}
}

func (r *Relay) newID(kind string) string {
	return "https://" + r.Host + "/" + kind + "/" + rand.Text()
}

// Deliver posts an activity to an inbox with the relay's key and draft-cavage. A []byte body is sent as it is.
func (r *Relay) Deliver(ctx context.Context, inbox string, activity any) (Delivery, error) {
	return r.DeliverSigned(ctx, inbox, activity, r.Key(), Cavage)
}

// DeliverSigned is Deliver with the key and the signature scheme given.
func (r *Relay) DeliverSigned(ctx context.Context, inbox string, activity any, k Key, s Scheme) (Delivery, error) {
	body, ok := activity.([]byte)
	if !ok {
		var err error
		if body, err = json.Marshal(activity); err != nil {
			return Delivery{}, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, inbox, bytes.NewReader(body))
	if err != nil {
		return Delivery{}, err
	}
	req.Header.Set("Content-Type", activityJSON)
	req.Header.Set("User-Agent", "relay-interop-probe")
	if err := Sign(req, body, k, s); err != nil {
		return Delivery{}, err
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return Delivery{}, err
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
	return Delivery{Status: res.StatusCode, Body: string(b)}, nil
}

// WaitReceived returns the first request, refused ones included, that match accepts, waiting for it until ctx ends.
func (r *Relay) WaitReceived(ctx context.Context, match func(*Received) bool) (*Received, error) {
	for next := 0; ; {
		r.mu.Lock()
		seen, changed := r.received, r.changed
		r.mu.Unlock()
		for ; next < len(seen); next++ {
			if match(seen[next]) {
				return seen[next], nil
			}
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// actor is the part of an actor, or of a key document, that the relay reads.
type actor struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Inbox     string `json:"inbox"`
	Owner     string `json:"owner"`
	PEM       string `json:"publicKeyPem"`
	Endpoints struct {
		SharedInbox string `json:"sharedInbox"`
	} `json:"endpoints"`
	PublicKey struct {
		ID    string `json:"id"`
		Owner string `json:"owner"`
		PEM   string `json:"publicKeyPem"`
	} `json:"publicKey"`
}

// verify checks a signature with the key keyID, fetching it again once when the known one fails, and returns
// the key's owner. A key that cannot be fetched again stays known: a deleted account's Delete needs it.
func (r *Relay) verify(ctx context.Context, keyID string, check func(pem string) error) (string, error) {
	a, err := r.fetchActor(ctx, keyID, false)
	if err != nil {
		return "", err
	}
	if err = check(a.PublicKey.PEM); err != nil {
		if a, err = r.fetchActor(ctx, keyID, true); err != nil {
			return "", err
		}
		err = check(a.PublicKey.PEM)
	}
	return a.PublicKey.Owner, err
}

// VerifyLD checks the linked data signature of an activity and returns the owner of the key.
func (r *Relay) VerifyLD(ctx context.Context, body []byte) (string, error) {
	s := ParseLDSignature(body)
	if s == nil {
		return "", errors.New("no linked data signature")
	}
	return r.verify(ctx, s.Creator, func(pem string) error { return VerifyLDSignature(body, pem) })
}

// Fetch gets an ActivityPub document with a GET that the relay signs. It returns the status of any response.
func (r *Relay) Fetch(ctx context.Context, uri string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", activityJSON)
	req.Header.Set("User-Agent", "relay-interop-probe")
	if err := Sign(req, nil, r.Key(), Cavage); err != nil {
		return 0, nil, err
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	return res.StatusCode, b, err
}

func (r *Relay) fetchActor(ctx context.Context, id string, fresh bool) (*actor, error) {
	u, _, _ := strings.Cut(id, "#")
	r.mu.Lock()
	known := r.actors[u]
	r.mu.Unlock()
	if known != nil && !fresh {
		return known, nil
	}
	status, b, err := r.Fetch(ctx, u)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET %s = %d", u, status)
	}
	a := &actor{}
	if err := json.Unmarshal(b, a); err != nil {
		return nil, fmt.Errorf("GET %s: %w", u, err)
	}
	if a.PublicKey.PEM == "" { // a document of the key alone, GoToSocial's
		a.PublicKey.ID, a.PublicKey.Owner, a.PublicKey.PEM = a.ID, a.Owner, a.PEM
	}
	r.mu.Lock()
	r.actors[u] = a
	r.mu.Unlock()
	return a, nil
}

// URI reads a property that is a URI or an embedded object.
func URI(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &o) // neither: no URI
	return o.ID
}

func hostOf(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	return u.Host
}
