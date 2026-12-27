package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

type internalMediaGrant struct{ publish, playback, source string }

// ReserveInternalStream grants ephemeral credentials without replacing operator
// configuration. Callers must use an unguessable output identity and reserve it
// before accepting a publisher. Configuration reload does not erase this grant.
func (a *MediaAuthorizer) ReserveInternalStream(id, publish, playback string) error {
	return a.reserveInternalStream(id, publish, playback, "")
}

func (a *MediaAuthorizer) ReserveDerivedStream(id, publish, playback, source string) error {
	if source == "" || id == source {
		return fmt.Errorf("invalid derived source")
	}
	return a.reserveInternalStream(id, publish, playback, source)
}

func (a *MediaAuthorizer) reserveInternalStream(id, publish, playback, source string) error {
	if a == nil || id == "" || publish == "" || playback == "" {
		return fmt.Errorf("invalid internal stream grant")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if grant, ok := a.internal[id]; ok && (grant.publish != "" || grant.playback != "") {
		return fmt.Errorf("internal stream already reserved")
	}
	for _, protocols := range a.tokens {
		for _, streams := range protocols {
			if _, exists := streams[id]; exists {
				return fmt.Errorf("stream has configured credentials")
			}
		}
	}
	if a.internal == nil {
		a.internal = map[string]internalMediaGrant{}
	}
	a.internal[id] = internalMediaGrant{publish: publish, playback: playback, source: source}
	return nil
}

// DerivedRTSPToken exchanges a valid original-stream credential for a
// protocol-specific token. A source credential change invalidates the token.
func (a *MediaAuthorizer) DerivedRTSPToken(id, source, presented string) (string, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	grant, ok := a.internal[id]
	token, allowed := a.originalPlaybackTokenLocked("rtsp", source)
	if !ok || grant.source != source || grant.playback == "" || !allowed ||
		(token != "" && !ConstantTimeEqual(presented, token)) {
		return "", fmt.Errorf("derived playback is not authorized")
	}
	return derivedRTSPToken(grant.playback, token), nil
}

func (a *MediaAuthorizer) originalPlaybackTokenLocked(protocol, source string) (string, bool) {
	if _, internal := a.internal[source]; internal {
		return "", false
	}
	tokens := a.tokens["playback"]
	if token := tokens[protocol][source]; token != "" {
		return token, true
	}
	if token := tokens["media"][source]; token != "" {
		return token, true
	}
	for _, streams := range tokens {
		if len(streams) != 0 {
			return "", false
		}
	}
	return "", true
}

func derivedRTSPToken(key, sourceToken string) string {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte("nvr/derived/rtsp/v1\x00" + sourceToken))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// RevokeInternalStream keeps a deny-only tombstone until process exit. Deleting
// it would let direct playback fall back to an open global playback policy.
func (a *MediaAuthorizer) RevokeInternalStream(id string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.internal[id]; ok {
		a.internal[id] = internalMediaGrant{}
	}
}

// RestoreInternalStream restores a deny-only historical identity at bootstrap.
// Old credentials cannot become valid merely because the NVR restarted.
func (a *MediaAuthorizer) RestoreInternalStream(id string) {
	if a == nil || id == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.internal == nil {
		a.internal = map[string]internalMediaGrant{}
	}
	if _, exists := a.internal[id]; !exists {
		a.internal[id] = internalMediaGrant{}
	}
}

func (a *MediaAuthorizer) InternalPlaybackRequired(id string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	_, ok := a.internal[id]
	return ok
}

// ActiveInternalPublisher excludes derived streams and revoked or restored identities.
func (a *MediaAuthorizer) ActiveInternalPublisher(id string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	grant := a.internal[id]
	return grant.source == "" && grant.publish != "" && grant.playback != ""
}
