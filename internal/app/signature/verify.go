// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"context"
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// Verified is the signer of a request whose signature holds.
type Verified struct {
	KeyID  string
	Owner  string // the actor that holds the key
	Scheme signature.Scheme
}

// VerifyRequest checks the HTTP signature of a request that arrived (ADR-0005 §1, §2). When the kept key does not
// verify it, the key is fetched again once.
func (k *Keys) VerifyRequest(ctx context.Context, r signature.Request, permit Permit) (Verified, error) {
	sig, err := signature.Parse(r, k.Now(), signature.DefaultWindow)
	if err != nil {
		return Verified{}, err
	}
	key, err := k.Key(ctx, sig.KeyID, permit)
	if err != nil {
		return Verified{}, err
	}
	err = verifyWith(ctx, key, sig.Verify)
	if errors.Is(err, signature.ErrMismatch) {
		if fresh, changed, ferr := k.Refetch(ctx, key); ferr == nil && changed {
			key, err = fresh, verifyWith(ctx, fresh, sig.Verify)
		}
	}
	if err != nil {
		return Verified{}, err
	}
	return Verified{KeyID: key.ID, Owner: key.Owner, Scheme: sig.Scheme}, nil
}

func verifyWith(ctx context.Context, k StoredKey, verify func(crypto.PublicKey) error) error {
	pub, err := k.Parse()
	if err != nil {
		return err
	}
	defer verified(ctx, "http", time.Now())
	return verify(pub)
}

// Author is what the checks of an author's signatures found (ADR-0005 §4).
type Author struct {
	LD    signature.Verdict // RsaSignature2017
	Proof signature.Verdict // FEP-8b32
}

// Signatures returns the verdicts as a record keeps them.
func (a Author) Signatures() kernel.Signatures {
	return kernel.Signatures{LD: kernel.Verdict(a.LD), Proof: kernel.Verdict(a.Proof)}
}

// Valid reports whether either signature of the author holds.
func (a Author) Valid() bool { return a.LD == signature.Valid || a.Proof == signature.Valid }

// VerifyAuthor checks the signatures that the author put in an activity: the key must be the actor's own
// (ADR-0005 §4). A key that cannot be had makes the signature unverifiable, not invalid.
func (k *Keys) VerifyAuthor(ctx context.Context, activity []byte, permit Permit) Author {
	var a struct {
		Actor json.RawMessage `json:"actor"`
	}
	_ = json.Unmarshal(activity, &a)
	actor := uri(a.Actor)
	out := Author{LD: signature.Absent, Proof: signature.Absent}
	if s := signature.LDSignatureOf(activity); s != nil {
		out.LD = k.verifyAuthor(ctx, s.Creator, actor, permit, func(pub crypto.PublicKey) (signature.Verdict, error) {
			defer verified(ctx, "ld", time.Now())
			return signature.VerifyLD(activity, pub, k.Now(), signature.DefaultLimits)
		})
	}
	if p := signature.ProofOf(activity); p != nil {
		out.Proof = k.verifyAuthor(ctx, p.VerificationMethod, actor, permit, func(pub crypto.PublicKey) (signature.Verdict, error) {
			defer verified(ctx, "proof", time.Now())
			return signature.VerifyProof(activity, pub, k.Now(), signature.DefaultLimits.Bytes)
		})
	}
	return out
}

func (k *Keys) verifyAuthor(ctx context.Context, keyID, actor string, permit Permit, check func(crypto.PublicKey) (signature.Verdict, error)) signature.Verdict {
	key, err := k.Key(ctx, keyID, permit)
	if err != nil {
		return signature.Unverifiable
	}
	if key.Owner != actor {
		return signature.Invalid
	}
	run := func(key StoredKey) signature.Verdict {
		pub, err := key.Parse()
		if err != nil {
			return signature.Unverifiable
		}
		v, _ := check(pub)
		return v
	}
	v := run(key)
	if v == signature.Invalid {
		if fresh, changed, err := k.Refetch(ctx, key); err == nil && changed && fresh.Owner == actor {
			v = run(fresh)
		}
	}
	return v
}

// uri reads a reference that is a string or an object with an id.
func uri(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.ID
	}
	return ""
}

// ErrSignerHost means that the signer is on another host than the actor (ADR-0005 §1).
var ErrSignerHost = errors.New("signed by another host")

// CheckSigner checks that the signer of a request may speak for the actor of its activity: the same actor, or
// another actor of the same host, such as the server's own (ADR-0005 §1, FR-302). Whether that other actor is
// the server's is for the caller to decide.
func CheckSigner(v Verified, actor string) error {
	if Host(v.Owner) == "" || Host(v.Owner) != Host(actor) {
		return fmt.Errorf("%w: %s for %s", ErrSignerHost, v.Owner, actor)
	}
	return nil
}
