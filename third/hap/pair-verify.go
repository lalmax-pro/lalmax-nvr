// Modified for lalmax-nvr. See README.md for local changes.
package hap

import (
	"github.com/brutella/hap/chacha20poly1305"
	"github.com/brutella/hap/curve25519"
	"github.com/brutella/hap/ed25519"
	"github.com/brutella/hap/hkdf"
	"github.com/brutella/hap/tlv8"

	"net/http"
)

type pairVerifyPayload struct {
	Method        byte   `tlv8:"0,optional"`
	Identifier    string `tlv8:"1,optional"`
	PublicKey     []byte `tlv8:"3,optional"`
	EncryptedData []byte `tlv8:"5,optional"`
	State         byte   `tlv8:"6,optional"`
	Signature     []byte `tlv8:"10,optional"`
}

type pairVerifySession struct {
	OtherPublicKey []byte
	PublicKey      [32]byte
	PrivateKey     [32]byte
	SharedKey      [32]byte
	EncryptionKey  [32]byte
}

func (srv *Server) pairVerify(res http.ResponseWriter, req *http.Request) {
	var data pairVerifyPayload
	if tlv8.UnmarshalReader(req.Body, &data) != nil || data.Method != MethodPair {
		srv.audit("verify_failed", "")
		tlv8Error(res, M2, TlvErrorInvalidRequest)
		return
	}
	switch data.State {
	case M1:
		if !srv.pairVerifyM1(res, req, data) {
			srv.audit("verify_failed", "")
		}
	case M3:
		if !srv.pairVerifyM3(res, req, data) {
			srv.audit("verify_failed", "")
		}
	default:
		srv.audit("verify_failed", "")
		tlv8Error(res, M2, TlvErrorInvalidRequest)
	}
}

func (srv *Server) pairVerifyM1(res http.ResponseWriter, req *http.Request, data pairVerifyPayload) bool {
	if len(data.PublicKey) != 32 {
		tlv8Error(res, M2, TlvErrorInvalidRequest)
		return false
	}
	var otherPublicKey [32]byte
	copy(otherPublicKey[:], data.PublicKey)

	// Generate the key pair.
	publicKey, privateKey := curve25519.GenerateKeyPair()
	sharedKey := curve25519.SharedSecret(privateKey, otherPublicKey)
	encKey, err := hkdf.Sha512(sharedKey[:], []byte("Pair-Verify-Encrypt-Salt"), []byte("Pair-Verify-Encrypt-Info"))
	if err != nil {
		res.WriteHeader(http.StatusInternalServerError)
		tlv8Error(res, M2, TlvErrorUnknown)
		return false
	}

	var buf []byte
	buf = append(buf, publicKey[:]...)
	buf = append(buf, srv.uuid...)
	buf = append(buf, data.PublicKey[:]...)
	signature, err := ed25519.Signature(srv.Key.Private[:], buf)
	if err != nil {
		tlv8Error(res, M2, TlvErrorUnknown)
		return false
	}

	enData := struct {
		Identifier string `tlv8:"1"`
		Signature  []byte `tlv8:"10"`
	}{
		Identifier: srv.uuid,
		Signature:  signature,
	}

	b, err := tlv8.Marshal(enData)
	if err != nil {
		res.WriteHeader(http.StatusBadRequest)
		tlv8Error(res, M2, TlvErrorUnknown)
		return false
	}

	encBuf, mac, err := chacha20poly1305.EncryptAndSeal(encKey[:], []byte("PV-Msg02"), b, nil)
	if err != nil {
		tlv8Error(res, M2, TlvErrorUnknown)
		return false
	}
	resp := struct {
		State         byte   `tlv8:"6"`
		PublicKey     []byte `tlv8:"3"`
		EncryptedData []byte `tlv8:"5"`
	}{
		State:         M2,
		PublicKey:     publicKey[:],
		EncryptedData: append(encBuf, mac[:]...),
	}
	if err := tlv8OK(res, resp); err != nil {
		return false
	}

	// Save the keys in a session and store the session for the request.
	ses := &pairVerifySession{
		OtherPublicKey: data.PublicKey,
		PublicKey:      publicKey,
		PrivateKey:     privateKey,
		SharedKey:      sharedKey,
		EncryptionKey:  encKey,
	}
	srv.setSession(req.RemoteAddr, ses)
	return true
}

func (srv *Server) pairVerifyM3(res http.ResponseWriter, req *http.Request, data pairVerifyPayload) bool {
	// Get the session for the request.
	ses, err := srv.getPairVerifySession(req.RemoteAddr)
	if err != nil {
		res.WriteHeader(http.StatusInternalServerError)
		tlv8Error(res, M4, TlvErrorUnknown)
		return false
	}

	if len(data.EncryptedData) < 16 {
		tlv8Error(res, M4, TlvErrorAuthentication)
		return false
	}
	msg := data.EncryptedData[:len(data.EncryptedData)-16]
	var mac [16]byte
	copy(mac[:], data.EncryptedData[len(msg):]) // 16 byte (MAC)

	enc, err := chacha20poly1305.DecryptAndVerify(ses.EncryptionKey[:], []byte("PV-Msg03"), msg, mac, nil)
	if err != nil {
		tlv8Error(res, M4, TlvErrorAuthentication)
		return false
	}

	encData := pairVerifyPayload{}
	if err := tlv8.Unmarshal(enc, &encData); err != nil {
		tlv8Error(res, M4, TlvErrorUnknown)
		return false
	}

	// Serialize the final authorization check with controller removal.
	srv.pairMu.Lock()
	defer srv.pairMu.Unlock()
	pairing, err := srv.st.Pairing(encData.Identifier)
	if err != nil || encData.Identifier == "" || len(pairing.PublicKey) != 32 || len(encData.Signature) != 64 {
		tlv8Error(res, M4, TlvErrorAuthentication)
		return false
	}

	var buf []byte
	buf = append(buf, ses.OtherPublicKey[:]...)
	buf = append(buf, []byte(encData.Identifier)...)
	buf = append(buf, ses.PublicKey[:]...)

	if !ed25519.ValidateSignature(pairing.PublicKey[:], buf, encData.Signature) {
		tlv8Error(res, M4, TlvErrorUnknownPeer)
		return false
	}

	ss, err := newSession(ses.SharedKey, pairing)
	conn := srv.conns()[req.RemoteAddr]
	if err != nil || conn == nil {
		tlv8Error(res, M4, TlvErrorUnknown)
		return false
	}

	resp := struct {
		State byte `tlv8:"6"`
	}{State: M4}
	if err := tlv8OK(res, resp); err != nil {
		return false
	}
	srv.setSession(req.RemoteAddr, ss)
	conn.Upgrade(ss)
	srv.audit("verified", pairing.Name)
	return true
}
