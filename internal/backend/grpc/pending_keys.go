// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"sync"
	"time"

	"github.com/siderolabs/go-api-signature/pkg/pgp"

	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
)

const (
	pendingKeysSweepInterval = time.Minute

	// pendingKeyApprovalWindow is how long a public key can be confirmed after it is registered.
	pendingKeyApprovalWindow = awaitPublicKeyConfirmationTimeout

	// pendingKeyRetention is how long we keep a pending key after it is registered.
	//
	// If we remove the key when its approval window closes, registering it again starts a new window for the same
	// login link. We keep it even if it expires earlier, because the same key can be registered with new validity dates.
	pendingKeyRetention = pgp.DefaultMaxAllowedLifetime
)

// pendingKeys holds the registered public keys until they are confirmed.
type pendingKeys struct {
	keys      map[string]*authres.PublicKey
	lastSweep time.Time
	mu        sync.Mutex
}

func (p *pendingKeys) add(key *authres.PublicKey, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if now.Sub(p.lastSweep) > pendingKeysSweepInterval {
		for id, pending := range p.keys {
			if now.Sub(pending.Metadata().Created()) > pendingKeyRetention {
				delete(p.keys, id)
			}
		}

		p.lastSweep = now
	}

	if _, ok := p.keys[key.Metadata().ID()]; !ok {
		p.keys[key.Metadata().ID()] = key
	}
}

func (p *pendingKeys) get(id string, now time.Time) (*authres.PublicKey, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	key, ok := p.keys[id]
	if !ok || expired(key, now) {
		return nil, false
	}

	return key, true
}

func (p *pendingKeys) remove(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.keys, id)
}

func expired(key *authres.PublicKey, now time.Time) bool {
	return key.TypedSpec().Value.GetExpiration().AsTime().Before(now) || now.Sub(key.Metadata().Created()) > pendingKeyApprovalWindow
}
