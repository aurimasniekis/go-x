package endpoint

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// MaxRecord is the largest hc-tcp1 endpoint record.
const MaxRecord = 128

const (
	recordPrefix = "hc-tcp1 "
	magic        = "HCT1"
	serverTag    = "herdr-local-tcp/1 server\x00"
	clientTag    = "herdr-local-tcp/1 client\x00"
	serverOK     = 'O'
)

// Record is a parsed hc-tcp1 endpoint record: the loopback port and the
// shared secret.
type Record struct {
	Port   uint16
	Secret [32]byte
}

// ParseRecord parses "hc-tcp1 <port> <64 hex>\n" (the newline optional).
// It returns ErrRecord for anything else, a zero port, or more than
// MaxRecord bytes.
func ParseRecord(b []byte) (Record, error) {
	if len(b) > MaxRecord {
		return Record{}, fmt.Errorf("%w: %d bytes", ErrRecord, len(b))
	}
	line, _ := strings.CutSuffix(string(b), "\n")
	rest, ok := strings.CutPrefix(line, recordPrefix)
	if !ok {
		return Record{}, fmt.Errorf("%w: unrecognized", ErrRecord)
	}
	portText, secretText, ok := strings.Cut(rest, " ")
	if !ok {
		return Record{}, fmt.Errorf("%w: malformed", ErrRecord)
	}
	port, err := strconv.ParseUint(strings.TrimPrefix(portText, "+"), 10, 16)
	if err != nil || port == 0 {
		return Record{}, fmt.Errorf("%w: invalid port", ErrRecord)
	}
	var r Record
	if len(secretText) != 64 {
		return Record{}, fmt.Errorf("%w: invalid secret", ErrRecord)
	}
	if _, err := hex.Decode(r.Secret[:], []byte(secretText)); err != nil {
		return Record{}, fmt.Errorf("%w: invalid secret", ErrRecord)
	}
	r.Port = uint16(port)
	return r, nil
}

func mac(secret []byte, tag string, nc, ns []byte) []byte {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(tag))
	h.Write(nc)
	h.Write(ns)
	return h.Sum(nil)
}

// Handshake runs the client side of the hc-tcp1 mutual HMAC-SHA256
// handshake over rw: HCT1 and a client nonce, the server's nonce and
// proof, the client's proof, and the server's 'O'. nonce supplies the 16
// random bytes. It returns ErrHandshake when the server's proof is wrong
// or it refuses, and I/O errors as they are. Bounding it in time is the
// caller's job.
func Handshake(rw io.ReadWriter, secret [32]byte, nonce io.Reader) error {
	nc := make([]byte, 16)
	if _, err := io.ReadFull(nonce, nc); err != nil {
		return fmt.Errorf("endpoint: nonce: %w", err)
	}
	if _, err := rw.Write(append([]byte(magic), nc...)); err != nil {
		return fmt.Errorf("endpoint: handshake: %w", err)
	}
	reply := make([]byte, 48)
	if _, err := io.ReadFull(rw, reply); err != nil {
		return fmt.Errorf("endpoint: handshake: %w", err)
	}
	ns, proof := reply[:16], reply[16:]
	if !hmac.Equal(proof, mac(secret[:], serverTag, nc, ns)) {
		return fmt.Errorf("%w: the server's proof is wrong", ErrHandshake)
	}
	if _, err := rw.Write(mac(secret[:], clientTag, nc, ns)); err != nil {
		return fmt.Errorf("endpoint: handshake: %w", err)
	}
	ok := make([]byte, 1)
	if _, err := io.ReadFull(rw, ok); err != nil {
		return fmt.Errorf("endpoint: handshake: %w", err)
	}
	if ok[0] != serverOK {
		return fmt.Errorf("%w: the server refused", ErrHandshake)
	}
	return nil
}

// ServeHandshake runs the server side, for tests: it answers one client
// with nonce ns and reports whether the client proved the secret.
func ServeHandshake(rw io.ReadWriter, secret [32]byte, ns []byte) error {
	hello := make([]byte, 20)
	if _, err := io.ReadFull(rw, hello); err != nil {
		return fmt.Errorf("endpoint: serve: %w", err)
	}
	if !bytes.Equal(hello[:4], []byte(magic)) {
		return fmt.Errorf("%w: bad magic", ErrHandshake)
	}
	nc := hello[4:]
	if _, err := rw.Write(append(append([]byte(nil), ns...), mac(secret[:], serverTag, nc, ns)...)); err != nil {
		return fmt.Errorf("endpoint: serve: %w", err)
	}
	proof := make([]byte, 32)
	if _, err := io.ReadFull(rw, proof); err != nil {
		return fmt.Errorf("endpoint: serve: %w", err)
	}
	if !hmac.Equal(proof, mac(secret[:], clientTag, nc, ns)) {
		_, _ = rw.Write([]byte{'X'})
		return fmt.Errorf("%w: the client's proof is wrong", ErrHandshake)
	}
	if _, err := rw.Write([]byte{serverOK}); err != nil {
		return fmt.Errorf("endpoint: serve: %w", err)
	}
	return nil
}
