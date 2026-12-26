// Modified for lalmax-nvr. See README.md for local changes.
package hap

import (
	"github.com/brutella/hap/chacha20poly1305"
	"github.com/brutella/hap/ed25519"
	"github.com/brutella/hap/hkdf"
	"github.com/brutella/hap/tlv8"

	"net/http"
	"time"
)

const (
	M1 byte = 0x1
	M2 byte = 0x2
	M3 byte = 0x3
	M4 byte = 0x4
	M5 byte = 0x5
	M6 byte = 0x6
)

type pairSetupPayload struct {
	Method        byte   `tlv8:"0,optional"`
	Identifier    string `tlv8:"1,optional"`
	Salt          []byte `tlv8:"2,optional"`
	PublicKey     []byte `tlv8:"3,optional"`
	Proof         []byte `tlv8:"4,optional"`
	EncryptedData []byte `tlv8:"5,optional"`
	State         byte   `tlv8:"6,optional"`
	Error         byte   `tlv8:"7,optional"`
	RetryDelay    byte   `tlv8:"8,optional"`
	Certificate   []byte `tlv8:"9,optional"`
	Signature     []byte `tlv8:"10,optional"`
	Permissions   byte   `tlv8:"11,optional"`
	FragmentData  []byte `tlv8:"13,optional"`
	FragmentLast  []byte `tlv8:"14,optional"`
}

func (srv *Server) pairSetup(res http.ResponseWriter, req *http.Request) {
	w := srv.Window
	if w == nil {
		srv.audit("pairing_denied", "")
		tlv8Error(res, M2, TlvErrorUnavailable)
		return
	}

	// Never hold the window lock while waiting for a network read or write.
	w.mu.Lock()
	generation := w.generation
	w.mu.Unlock()
	var data pairSetupPayload
	err := tlv8.UnmarshalReader(req.Body, &data)
	response, code := srv.processSetup(req.RemoteAddr, generation, data, err)
	if code != 0 {
		state := byte(M2)
		if data.State == M3 || data.State == M5 {
			state = data.State + 1
		}
		tlv8Error(res, state, code)
		return
	}
	tlv8OK(res, response)
}

// The window lock serializes admission, failures and enrollment across clients.
// A previous window's partial handshake may never reserve or complete a new one.
func (srv *Server) processSetup(addr string, generation uint64, data pairSetupPayload, decodeErr error) (any, byte) {
	w := srv.Window
	w.mu.Lock()
	defer w.mu.Unlock()
	response, code := srv.setupStep(addr, generation, data, decodeErr)
	if code == TlvErrorAuthentication {
		srv.audit("pairing_failed", "")
		if w.failed(time.Now()) {
			code = TlvErrorMaxTries
			srv.audit("pairing_locked", "")
		}
	} else if code != 0 {
		srv.audit("pairing_denied", "")
	}
	return response, code
}

func (srv *Server) setupStep(addr string, generation uint64, data pairSetupPayload, decodeErr error) (any, byte) {
	w := srv.Window
	now := time.Now()
	if now.Before(w.lockedUntil) {
		return nil, TlvErrorMaxTries
	}
	if generation != w.generation || !now.Before(w.until) || srv.IsPaired() {
		return nil, TlvErrorUnavailable
	}
	for peer, session := range srv.sessions() {
		if previous, ok := session.(*pairSetupSession); ok && previous.generation == generation && peer != addr {
			return nil, TlvErrorBusy
		}
	}
	if decodeErr != nil || data.Method != MethodPair {
		return nil, TlvErrorAuthentication
	}
	if data.State == M1 {
		ss, err := newPairSetupSession(srv.uuid, srv.fmtPin())
		if err != nil {
			return nil, TlvErrorUnknown
		}
		ss.generation = generation
		ss.next = M3
		srv.setSession(addr, ss)
		return pairSetupM2Payload{Salt: ss.Salt, PublicKey: ss.PublicKey, State: M2}, 0
	}

	ss, err := srv.getPairSetupSession(addr)
	if err != nil {
		return nil, TlvErrorAuthentication
	}
	srv.mux.Lock()
	delete(srv.sess, addr)
	srv.mux.Unlock()
	if ss.generation != generation {
		return nil, TlvErrorUnavailable
	}
	if data.State != ss.next {
		return nil, TlvErrorAuthentication
	}
	if data.State == M3 {
		if len(data.PublicKey) == 0 || len(data.PublicKey) > 384 || len(data.Proof) != 64 {
			return nil, TlvErrorAuthentication
		}
		if err := ss.SetupPrivateKeyFromClientPublicKey(data.PublicKey); err != nil {
			return nil, TlvErrorAuthentication
		}
		proof, err := ss.ProofFromClientProof(data.Proof)
		if err != nil {
			return nil, TlvErrorAuthentication
		}
		if err := ss.SetupEncryptionKey([]byte("Pair-Setup-Encrypt-Salt"), []byte("Pair-Setup-Encrypt-Info")); err != nil {
			return nil, TlvErrorUnknown
		}
		ss.next = M5
		srv.setSession(addr, ss)
		return pairSetupM4Payload{Proof: proof, State: M4}, 0
	}
	return srv.finishSetup(ss, data)
}

type pairSetupM2Payload struct {
	Salt      []byte `tlv8:"2"`
	PublicKey []byte `tlv8:"3"`
	State     byte   `tlv8:"6"`
}

type pairSetupM4Payload struct {
	Proof []byte `tlv8:"4"`
	State byte   `tlv8:"6"`
}

type pairSetupM6EncryptedPayload struct {
	Identifier []byte `tlv8:"1"`
	PublicKey  []byte `tlv8:"3"`
	Signature  []byte `tlv8:"10"`
}

type pairSetupM6Payload struct {
	EncryptedData []byte `tlv8:"5"`
	State         byte   `tlv8:"6"`
}

func (srv *Server) finishSetup(ses *pairSetupSession, data pairSetupPayload) (any, byte) {
	if len(data.EncryptedData) < 16 {
		return nil, TlvErrorAuthentication
	}
	msg := data.EncryptedData[:len(data.EncryptedData)-16]
	var mac [16]byte
	copy(mac[:], data.EncryptedData[len(msg):]) // 16 byte (MAC)

	decrypted, err := chacha20poly1305.DecryptAndVerify(ses.EncryptionKey[:], []byte("PS-Msg05"), msg, mac, nil)
	if err != nil {
		return nil, TlvErrorAuthentication
	}

	encData := struct {
		Identifier string `tlv8:"1"`
		PublicKey  []byte `tlv8:"3"`
		Signature  []byte `tlv8:"10"`
	}{}
	if err := tlv8.Unmarshal(decrypted, &encData); err != nil || encData.Identifier == "" || len(encData.PublicKey) != 32 || len(encData.Signature) != 64 {
		return nil, TlvErrorAuthentication
	}

	hash, err := hkdf.Sha512(ses.PrivateKey, []byte("Pair-Setup-Controller-Sign-Salt"), []byte("Pair-Setup-Controller-Sign-Info"))
	if err != nil {
		return nil, TlvErrorUnknown
	}
	var buf []byte
	buf = append(buf, hash[:]...)
	buf = append(buf, encData.Identifier[:]...)
	buf = append(buf, encData.PublicKey[:]...)

	if !ed25519.ValidateSignature(encData.PublicKey[:], buf, encData.Signature) {
		return nil, TlvErrorAuthentication
	}

	hash, err = hkdf.Sha512(ses.PrivateKey, []byte("Pair-Setup-Accessory-Sign-Salt"), []byte("Pair-Setup-Accessory-Sign-Info"))
	if err != nil {
		return nil, TlvErrorUnknown
	}

	buf = make([]byte, 0)
	buf = append(buf, hash[:]...)
	buf = append(buf, ses.Identifier[:]...)
	buf = append(buf, srv.Key.Public[:]...)

	signature, err := ed25519.Signature(srv.Key.Private[:], buf)
	if err != nil {
		return nil, TlvErrorUnknown
	}

	privateData := pairSetupM6EncryptedPayload{
		Identifier: ses.Identifier,
		PublicKey:  srv.Key.Public[:],
		Signature:  signature,
	}
	b, err := tlv8.Marshal(privateData)
	if err != nil {
		return nil, TlvErrorUnknown
	}

	encrypted, mac, err := chacha20poly1305.EncryptAndSeal(ses.EncryptionKey[:], []byte("PS-Msg06"), b, nil)
	if err != nil {
		return nil, TlvErrorUnknown
	}
	resp := pairSetupM6Payload{
		State:         M6,
		EncryptedData: append(encrypted, mac[:]...),
	}

	w := srv.Window
	if !time.Now().Before(w.until) {
		return nil, TlvErrorUnavailable
	}
	p := Pairing{Name: encData.Identifier, PublicKey: encData.PublicKey, Permission: PermissionAdmin}
	if err := srv.savePairing(p); err != nil {
		return nil, TlvErrorUnknown
	}
	w.until = time.Time{}
	w.failures = nil
	srv.audit("paired", p.Name)
	return resp, 0
}
