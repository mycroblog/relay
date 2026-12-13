package probe

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
)

// state is what the servers remember of a relay and it must remember too: they keep its key and send their
// Follow only once.
type state struct {
	KeyID        string
	Key          string
	Participants map[string]*Participant
}

// Save writes the key and the participants to a file for Load in a later process.
func (r *Relay) Save(path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	der := x509.MarshalPKCS1PrivateKey(r.key.Private)
	raw, err := json.Marshal(state{KeyID: r.key.ID, Participants: r.participants,
		Key: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))})
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Load reads what Save wrote. A missing file is fs.ErrNotExist.
func (r *Relay) Load(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var s state
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	block, _ := pem.Decode([]byte(s.Key))
	if block == nil || s.Participants == nil {
		return errors.New(path + " is not a relay's state")
	}
	k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key, r.participants = Key{ID: s.KeyID, Private: k}, s.Participants
	return nil
}
