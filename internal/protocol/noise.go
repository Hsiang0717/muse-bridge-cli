package protocol

// Noise_XX_25519_AESGCM_SHA256, implemented from the Noise Protocol
// Framework spec (revision 34). Only what the gateway handshake needs:
// XX with empty payloads, then transport encryption. Both roles are
// implemented so the handshake can be unit-tested over a loopback.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"golang.org/x/crypto/curve25519"
)

const noiseProtocolName = "Noise_XX_25519_AESGCM_SHA256"

// --- cipher state ---

type cipherState struct {
	aead  cipher.AEAD
	nonce uint64
}

func newCipherState(key []byte) *cipherState {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // key is always 32 bytes here
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return &cipherState{aead: aead}
}

func (c *cipherState) nonceBytes() []byte {
	// Noise AESGCM encodes the 64-bit nonce big-endian after 32 zero
	// bits (ChaChaPoly is the little-endian one). Little-endian here
	// still decrypts nonce 0, so handshake msg2 passed, but msg3
	// (nonce 1) failed authentication at the gateway, which closed
	// the connection: the first unary call read EOF.
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], c.nonce)
	return n
}

func (c *cipherState) encrypt(ad, plaintext []byte) []byte {
	out := c.aead.Seal(nil, c.nonceBytes(), plaintext, ad)
	c.nonce++
	return out
}

func (c *cipherState) decrypt(ad, ciphertext []byte) ([]byte, error) {
	out, err := c.aead.Open(nil, c.nonceBytes(), ciphertext, ad)
	if err != nil {
		return nil, err
	}
	c.nonce++
	return out, nil
}

// --- symmetric state ---

type symmetricState struct {
	ck     []byte
	h      []byte
	cipher *cipherState // nil until first MixKey
}

func hkdf2(salt, ikm []byte) (out1, out2 []byte) {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	temp := mac.Sum(nil)
	mac = hmac.New(sha256.New, temp)
	mac.Write([]byte{0x01})
	out1 = mac.Sum(nil)
	mac = hmac.New(sha256.New, temp)
	mac.Write(out1)
	mac.Write([]byte{0x02})
	out2 = mac.Sum(nil)
	return out1, out2
}

func newSymmetricState() *symmetricState {
	name := []byte(noiseProtocolName)
	h := make([]byte, 32)
	if len(name) <= 32 {
		copy(h, name)
	} else {
		sum := sha256.Sum256(name)
		copy(h, sum[:])
	}
	s := &symmetricState{ck: append([]byte(nil), h...), h: h}
	s.mixHash(nil) // empty prologue
	return s
}

func (s *symmetricState) mixHash(data []byte) {
	h := sha256.New()
	h.Write(s.h)
	h.Write(data)
	s.h = h.Sum(nil)
}

func (s *symmetricState) mixKey(ikm []byte) {
	ck, tempK := hkdf2(s.ck, ikm)
	s.ck = ck
	s.cipher = newCipherState(tempK)
}

func (s *symmetricState) encryptAndHash(plaintext []byte) []byte {
	var out []byte
	if s.cipher != nil {
		out = s.cipher.encrypt(s.h, plaintext)
	} else {
		out = append([]byte(nil), plaintext...)
	}
	s.mixHash(out)
	return out
}

func (s *symmetricState) decryptAndHash(ciphertext []byte) ([]byte, error) {
	var out []byte
	var err error
	if s.cipher != nil {
		out, err = s.cipher.decrypt(s.h, ciphertext)
		if err != nil {
			return nil, err
		}
	} else {
		out = append([]byte(nil), ciphertext...)
	}
	s.mixHash(ciphertext)
	return out, nil
}

func (s *symmetricState) split() (send, recv *cipherState) {
	k1, k2 := hkdf2(s.ck, nil)
	return newCipherState(k1), newCipherState(k2)
}

// --- keypair ---

type keypair struct {
	priv []byte
	pub  []byte
}

func generateKeypair() (keypair, error) {
	priv := make([]byte, 32)
	if _, err := rand.Read(priv); err != nil {
		return keypair{}, err
	}
	pub, err := curve25519.X25519(priv, curve25519.Basepoint)
	if err != nil {
		return keypair{}, err
	}
	return keypair{priv: priv, pub: pub}, nil
}

func dh(priv, pub []byte) ([]byte, error) {
	return curve25519.X25519(priv, pub)
}

// --- XX handshake ---

type noiseHandshake struct {
	initiator bool
	sym       *symmetricState
	s         keypair // local static
	e         keypair // local ephemeral
	rs        []byte  // remote static
	re        []byte  // remote ephemeral
	step      int
	send      *cipherState
	recv      *cipherState
	done      bool
}

func newNoiseHandshake(initiator bool) (*noiseHandshake, error) {
	s, err := generateKeypair()
	if err != nil {
		return nil, err
	}
	return &noiseHandshake{
		initiator: initiator,
		sym:       newSymmetricState(),
		s:         s,
	}, nil
}

// ephemeral returns the preset ephemeral keypair if one was injected
// (deterministic test vectors), otherwise generates a fresh one.
func (n *noiseHandshake) ephemeral() (keypair, error) {
	if len(n.e.priv) == 32 {
		return n.e, nil
	}
	return generateKeypair()
}

func keypairFromPriv(priv []byte) (keypair, error) {
	pub, err := curve25519.X25519(priv, curve25519.Basepoint)
	if err != nil {
		return keypair{}, err
	}
	return keypair{priv: append([]byte(nil), priv...), pub: pub}, nil
}

// writeMessage produces the next handshake message (empty payload).
// Initiator writes messages 1 and 3, responder writes message 2.
func (n *noiseHandshake) writeMessage() ([]byte, error) {
	switch {
	case n.initiator && n.step == 0:
		// -> e
		e, err := n.ephemeral()
		if err != nil {
			return nil, err
		}
		n.e = e
		n.sym.mixHash(e.pub)
		msg := append([]byte(nil), e.pub...)
		msg = append(msg, n.sym.encryptAndHash(nil)...)
		n.step = 1
		return msg, nil
	case !n.initiator && n.step == 1:
		// <- e, ee, s, es
		e, err := n.ephemeral()
		if err != nil {
			return nil, err
		}
		n.e = e
		n.sym.mixHash(e.pub)
		msg := append([]byte(nil), e.pub...)
		ee, err := dh(e.priv, n.re)
		if err != nil {
			return nil, err
		}
		n.sym.mixKey(ee)
		msg = append(msg, n.sym.encryptAndHash(n.s.pub)...)
		es, err := dh(n.s.priv, n.re)
		if err != nil {
			return nil, err
		}
		n.sym.mixKey(es)
		msg = append(msg, n.sym.encryptAndHash(nil)...)
		n.step = 2
		return msg, nil
	case n.initiator && n.step == 2:
		// -> s, se
		msg := n.sym.encryptAndHash(n.s.pub)
		se, err := dh(n.s.priv, n.re)
		if err != nil {
			return nil, err
		}
		n.sym.mixKey(se)
		msg = append(msg, n.sym.encryptAndHash(nil)...)
		n.finish()
		return msg, nil
	}
	return nil, errors.New("noise: writeMessage out of order")
}

// readMessage consumes the next handshake message (empty payload expected).
func (n *noiseHandshake) readMessage(msg []byte) error {
	switch {
	case !n.initiator && n.step == 0:
		// -> e
		if len(msg) < 32 {
			return errors.New("noise: msg1 too short")
		}
		n.re = append([]byte(nil), msg[:32]...)
		n.sym.mixHash(n.re)
		if _, err := n.sym.decryptAndHash(msg[32:]); err != nil {
			return err
		}
		n.step = 1
		return nil
	case n.initiator && n.step == 1:
		// <- e, ee, s, es
		if len(msg) < 32+48+16 {
			return errors.New("noise: msg2 too short")
		}
		n.re = append([]byte(nil), msg[:32]...)
		n.sym.mixHash(n.re)
		rest := msg[32:]
		ee, err := dh(n.e.priv, n.re)
		if err != nil {
			return err
		}
		n.sym.mixKey(ee)
		rs, err := n.sym.decryptAndHash(rest[:48])
		if err != nil {
			return err
		}
		n.rs = rs
		es, err := dh(n.e.priv, n.rs)
		if err != nil {
			return err
		}
		n.sym.mixKey(es)
		if _, err := n.sym.decryptAndHash(rest[48:]); err != nil {
			return err
		}
		n.step = 2
		return nil
	case !n.initiator && n.step == 2:
		// -> s, se
		if len(msg) < 48+16 {
			return errors.New("noise: msg3 too short")
		}
		rs, err := n.sym.decryptAndHash(msg[:48])
		if err != nil {
			return err
		}
		n.rs = rs
		se, err := dh(n.e.priv, n.rs)
		if err != nil {
			return err
		}
		n.sym.mixKey(se)
		if _, err := n.sym.decryptAndHash(msg[48:]); err != nil {
			return err
		}
		n.finish()
		return nil
	}
	return errors.New("noise: readMessage out of order")
}

func (n *noiseHandshake) finish() {
	k1, k2 := hkdf2(n.sym.ck, nil)
	if n.initiator {
		n.send, n.recv = newCipherState(k1), newCipherState(k2)
	} else {
		n.send, n.recv = newCipherState(k2), newCipherState(k1)
	}
	n.done = true
}

// transport encrypt/decrypt after the handshake. AD is empty in transport.
func (n *noiseHandshake) encrypt(plaintext []byte) []byte {
	return n.send.encrypt(nil, plaintext)
}

func (n *noiseHandshake) decrypt(ciphertext []byte) ([]byte, error) {
	return n.recv.decrypt(nil, ciphertext)
}
