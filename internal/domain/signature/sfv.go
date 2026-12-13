// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The part of Structured Field Values (RFC 8941) that HTTP Message Signatures use: a dictionary whose members
// are inner lists of strings with parameters (Signature-Input) or byte sequences (Signature).

// sfItem is a bare item: a string, a token, an integer, a byte sequence or a boolean.
type sfItem struct {
	str   string // string or token
	num   int64
	bytes []byte
	kind  byte // 's' string, 't' token, 'i' integer, 'b' bytes, '?' boolean
	bool  bool
}

// sfParam is a parameter of an item or inner list, in order.
type sfParam struct {
	key string
	val sfItem
}

// sfMember is a member of a dictionary: an inner list of items, or one item.
type sfMember struct {
	key    string
	list   []sfItem
	inner  bool
	item   sfItem
	params []sfParam
	// raw is the member's value as it was serialized, from its first character to the end of its parameters.
	raw string
}

func (m sfMember) param(key string) (sfItem, bool) {
	for _, p := range m.params {
		if p.key == key {
			return p.val, true
		}
	}
	return sfItem{}, false
}

type sfParser struct {
	s string
	i int
}

var errSF = errors.New("malformed structured field")

func (p *sfParser) fail(what string) error { return fmt.Errorf("%w: %s at %d", errSF, what, p.i) }
func (p *sfParser) eof() bool              { return p.i >= len(p.s) }
func (p *sfParser) peek() byte             { return p.s[p.i] }
func (p *sfParser) skipSP() {
	for !p.eof() && p.peek() == ' ' {
		p.i++
	}
}
func (p *sfParser) skipOWS() {
	for !p.eof() && (p.peek() == ' ' || p.peek() == '\t') {
		p.i++
	}
}

// parseDictionary parses a dictionary (RFC 8941 §4.2.2).
func parseDictionary(s string) ([]sfMember, error) {
	p := &sfParser{s: strings.TrimSpace(s)}
	var out []sfMember
	for !p.eof() {
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		m := sfMember{key: key}
		start := p.i
		if !p.eof() && p.peek() == '=' {
			p.i++
			start = p.i
			if !p.eof() && p.peek() == '(' {
				m.inner = true
				if m.list, err = p.innerList(); err != nil {
					return nil, err
				}
			} else if m.item, err = p.bareItem(); err != nil {
				return nil, err
			}
		} else {
			m.item = sfItem{kind: '?', bool: true}
		}
		if m.params, err = p.params(); err != nil {
			return nil, err
		}
		m.raw = p.s[start:p.i]
		for i := range out {
			if out[i].key == key { // a later member replaces an earlier one
				out = append(out[:i], out[i+1:]...)
				break
			}
		}
		out = append(out, m)
		p.skipOWS()
		if p.eof() {
			break
		}
		if p.peek() != ',' {
			return nil, p.fail("expected a comma")
		}
		p.i++
		p.skipOWS()
		if p.eof() {
			return nil, p.fail("trailing comma")
		}
	}
	return out, nil
}

func (p *sfParser) key() (string, error) {
	start := p.i
	if p.eof() || p.peek() != '*' && (p.peek() < 'a' || p.peek() > 'z') {
		return "", p.fail("expected a key")
	}
	for !p.eof() {
		c := p.peek()
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '*' {
			p.i++
			continue
		}
		break
	}
	return p.s[start:p.i], nil
}

func (p *sfParser) innerList() ([]sfItem, error) {
	p.i++ // (
	var items []sfItem
	for {
		p.skipSP()
		if p.eof() {
			return nil, p.fail("unterminated inner list")
		}
		if p.peek() == ')' {
			p.i++
			return items, nil
		}
		it, err := p.bareItem()
		if err != nil {
			return nil, err
		}
		// Parameters of the items: HTTP signatures use them (such as ;sf or ;key) only for fields that the
		// relay does not cover, so they are read and dropped, and the components that have any are refused.
		params, err := p.params()
		if err != nil {
			return nil, err
		}
		if len(params) > 0 {
			return nil, p.fail("a component with parameters")
		}
		items = append(items, it)
		if !p.eof() && p.peek() != ' ' && p.peek() != ')' {
			return nil, p.fail("expected a space or )")
		}
	}
}

func (p *sfParser) params() ([]sfParam, error) {
	var out []sfParam
	for !p.eof() && p.peek() == ';' {
		p.i++
		p.skipSP()
		k, err := p.key()
		if err != nil {
			return nil, err
		}
		v := sfItem{kind: '?', bool: true}
		if !p.eof() && p.peek() == '=' {
			p.i++
			if v, err = p.bareItem(); err != nil {
				return nil, err
			}
		}
		out = append(out, sfParam{k, v})
	}
	return out, nil
}

func (p *sfParser) bareItem() (sfItem, error) {
	if p.eof() {
		return sfItem{}, p.fail("expected an item")
	}
	switch c := p.peek(); {
	case c == '"':
		p.i++
		var b strings.Builder
		for {
			if p.eof() {
				return sfItem{}, p.fail("unterminated string")
			}
			c := p.peek()
			p.i++
			switch {
			case c == '\\':
				if p.eof() || (p.peek() != '"' && p.peek() != '\\') {
					return sfItem{}, p.fail("bad escape")
				}
				b.WriteByte(p.peek())
				p.i++
			case c == '"':
				return sfItem{kind: 's', str: b.String()}, nil
			case c < 0x20 || c > 0x7e:
				return sfItem{}, p.fail("a character outside a string")
			default:
				b.WriteByte(c)
			}
		}
	case c == ':':
		p.i++
		end := strings.IndexByte(p.s[p.i:], ':')
		if end < 0 {
			return sfItem{}, p.fail("unterminated byte sequence")
		}
		raw := p.s[p.i : p.i+end]
		p.i += end + 1
		b, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return sfItem{}, p.fail("bad base64")
		}
		return sfItem{kind: 'b', bytes: b}, nil
	case c == '?':
		p.i++
		if p.eof() || (p.peek() != '0' && p.peek() != '1') {
			return sfItem{}, p.fail("bad boolean")
		}
		v := p.peek() == '1'
		p.i++
		return sfItem{kind: '?', bool: v}, nil
	case c == '-' || c >= '0' && c <= '9':
		start := p.i
		p.i++
		for !p.eof() && p.peek() >= '0' && p.peek() <= '9' {
			p.i++
		}
		if !p.eof() && p.peek() == '.' {
			return sfItem{}, p.fail("decimals are not used")
		}
		n, err := strconv.ParseInt(p.s[start:p.i], 10, 64)
		if err != nil || p.i-start > 16 {
			return sfItem{}, p.fail("bad integer")
		}
		return sfItem{kind: 'i', num: n}, nil
	case c == '*' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		start := p.i
		for !p.eof() && isTokenChar(p.peek()) {
			p.i++
		}
		return sfItem{kind: 't', str: p.s[start:p.i]}, nil
	}
	return sfItem{}, p.fail("unknown item")
}

func isTokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~:/", c) >= 0
}
