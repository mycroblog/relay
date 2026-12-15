// SPDX-License-Identifier: AGPL-3.0-only

package limits

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	port "github.com/mycroblog/relay/internal/app/limits"
)

// Valkey shares limits through Valkey, by its clock. What it holds may vanish: the limits are loose for a while then.
type Valkey struct {
	Client valkey.Client
	Prefix string
}

var (
	_ port.Limiter = Valkey{}
	_ port.Slots   = Valkey{}
)

const (
	valkeyTimeout = 500 * time.Millisecond
	slotPollMin   = 20 * time.Millisecond
	slotPollMax   = 250 * time.Millisecond
)

// allowScript is a token bucket: KEYS[1] holds the tokens and when they were counted; ARGV is the burst and the
// microseconds per token.
var allowScript = valkey.NewLuaScript(`
local t = redis.call('TIME')
local now = t[1] * 1000000 + t[2]
local burst, every = tonumber(ARGV[1]), tonumber(ARGV[2])
local b = redis.call('HMGET', KEYS[1], 'tokens', 'at')
local tokens, at = tonumber(b[1]) or burst, tonumber(b[2]) or now
if every > 0 then tokens = math.min(burst, tokens + math.max(now - at, 0) / every) end
local ok = 0
if tokens >= 1 then tokens = tokens - 1; ok = 1 end
redis.call('HSET', KEYS[1], 'tokens', string.format('%.6f', tokens), 'at', string.format('%d', now))
redis.call('PEXPIRE', KEYS[1], math.ceil(burst * every / 1000) + 1000)
return ok`)

// acquireScript takes a slot: KEYS[1] holds the holders by when their holds end; ARGV is the number of slots, the
// hold in microseconds and the holder.
var acquireScript = valkey.NewLuaScript(`
local t = redis.call('TIME')
local now = t[1] * 1000000 + t[2]
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[1]) then return 0 end
redis.call('ZADD', KEYS[1], string.format('%d', now + tonumber(ARGV[2])), ARGV[3])
redis.call('PEXPIRE', KEYS[1], math.ceil(tonumber(ARGV[2]) / 1000) + 1000)
return 1`)

// Allow implements port.Limiter.
func (v Valkey) Allow(ctx context.Context, key string, r port.Rate) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, valkeyTimeout)
	defer cancel()
	n, err := allowScript.Exec(ctx, v.Client, []string{v.Prefix + ".rate." + key},
		[]string{strconv.Itoa(r.Burst), strconv.FormatInt(r.Every.Microseconds(), 10)}).AsInt64()
	return n == 1, err
}

// Acquire implements port.Slots.
func (v Valkey) Acquire(ctx context.Context, key string, n int, hold time.Duration) (func(), error) {
	k, holder := v.Prefix+".slots."+key, rand.Text()
	args := []string{strconv.Itoa(max(n, 1)), strconv.FormatInt(hold.Microseconds(), 10), holder}
	release := func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), valkeyTimeout)
		defer cancel()
		// When it fails, the slot frees itself after the hold.
		_ = v.Client.Do(rctx, v.Client.B().Zrem().Key(k).Member(holder).Build()).Error()
	}
	for wait := slotPollMin; ; wait = min(2*wait, slotPollMax) {
		actx, cancel := context.WithTimeout(ctx, valkeyTimeout)
		got, err := acquireScript.Exec(actx, v.Client, []string{k}, args).AsInt64()
		cancel()
		switch {
		case err != nil:
			release() // it may have been taken all the same
			return nil, errors.Join(err, ctx.Err())
		case got == 1:
			return sync.OnceFunc(release), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}
