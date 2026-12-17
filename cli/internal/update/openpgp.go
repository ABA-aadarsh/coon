package update

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"strings"
)

// This file implements verification of detached OpenPGP signatures (RFC 4880
// v4 packets) with only the standard library. The CLI ships one pinned release
// public key, so the trust anchor is the key blob itself. Supporting RSA,
// Ed25519 (legacy EdDSA algorithm 22) and NIST ECDSA covers the key types GPG
// generates for release signing. It is deliberately verification-only: no
// private-key operations, no decryption, no keyring management.

var errUnsupportedKey = errors.New("unsupported OpenPGP public key algorithm")

type pgpPublicKey struct {
	algo        byte
	fingerprint [20]byte
	keyID       [8]byte
	rsaKey      *rsa.PublicKey
	edKey       ed25519.PublicKey
	ecKey       *ecdsa.PublicKey
}

// VerifyDetachedSignature verifies that signature is a valid OpenPGP detached
// signature over data made by the pinned armored public key ring.
func VerifyDetachedSignature(data, signature []byte, armoredKeyRing string) error {
	keys, err := parsePublicKeyRing([]byte(armoredKeyRing))
	if err != nil {
		return fmt.Errorf("read release public key: %w", err)
	}
	sigRaw, err := decodePGPBlock(signature)
	if err != nil {
		return fmt.Errorf("read signature: %w", err)
	}
	sigPackets, err := readPackets(sigRaw)
	if err != nil {
		return fmt.Errorf("parse signature packets: %w", err)
	}
	var sigBody []byte
	for _, p := range sigPackets {
		if p.tag == 2 {
			sigBody = p.body
			break
		}
	}
	if sigBody == nil {
		return errors.New("signature block has no signature packet")
	}
	sig, err := parseSignaturePacket(sigBody)
	if err != nil {
		return fmt.Errorf("parse signature: %w", err)
	}
	key, err := selectVerificationKey(keys, sig)
	if err != nil {
		return err
	}
	if key.algo != sig.pubAlgo {
		return fmt.Errorf("signature algorithm %d does not match public key algorithm %d", sig.pubAlgo, key.algo)
	}
	h, cryptoHash, err := newHash(sig.hashAlgo)
	if err != nil {
		return err
	}
	h.Write(data)
	h.Write(sig.hashedPrefix)
	var trailer [6]byte
	trailer[0] = 0x04
	trailer[1] = 0xff
	binary.BigEndian.PutUint32(trailer[2:], uint32(len(sig.hashedPrefix)))
	h.Write(trailer[:])
	digest := h.Sum(nil)
	if len(digest) < 2 || digest[0] != sig.hashPrefix[0] || digest[1] != sig.hashPrefix[1] {
		return errors.New("signature hash prefix mismatch")
	}
	if err := verifyDigest(key, cryptoHash, digest, sig.sigMPIs); err != nil {
		return fmt.Errorf("signature verification failed: %w", err)
	}
	return nil
}

type pgpSignature struct {
	sigType      byte
	pubAlgo      byte
	hashAlgo     byte
	hashedPrefix []byte
	hashPrefix   [2]byte
	issuerFP     []byte
	issuerKeyID  []byte
	sigMPIs      []byte
}

func parseSignaturePacket(body []byte) (*pgpSignature, error) {
	if len(body) < 10 {
		return nil, errors.New("signature packet too short")
	}
	if body[0] != 4 {
		return nil, fmt.Errorf("unsupported signature version %d", body[0])
	}
	sig := &pgpSignature{sigType: body[1], pubAlgo: body[2], hashAlgo: body[3]}
	if sig.sigType != 0x00 {
		return nil, fmt.Errorf("unsupported signature type 0x%02x (want binary document 0x00)", sig.sigType)
	}
	pos := 4
	if pos+2 > len(body) {
		return nil, errors.New("signature missing hashed subpacket length")
	}
	hashedLen := int(binary.BigEndian.Uint16(body[pos:]))
	pos += 2
	if pos+hashedLen > len(body) {
		return nil, errors.New("hashed subpackets exceed packet length")
	}
	hashedSub := body[pos : pos+hashedLen]
	pos += hashedLen
	sig.hashedPrefix = body[:pos]
	if pos+2 > len(body) {
		return nil, errors.New("signature missing unhashed subpacket length")
	}
	unhashedLen := int(binary.BigEndian.Uint16(body[pos:]))
	pos += 2
	if pos+unhashedLen > len(body) {
		return nil, errors.New("unhashed subpackets exceed packet length")
	}
	unhashedSub := body[pos : pos+unhashedLen]
	pos += unhashedLen
	if pos+2 > len(body) {
		return nil, errors.New("signature missing hash prefix")
	}
	copy(sig.hashPrefix[:], body[pos:pos+2])
	pos += 2
	sig.sigMPIs = body[pos:]
	parseIssuerSubpackets(hashedSub, sig)
	if sig.issuerFP == nil && sig.issuerKeyID == nil {
		parseIssuerSubpackets(unhashedSub, sig)
	}
	return sig, nil
}

// parseIssuerSubpackets records the issuer fingerprint (type 33) or issuer key
// ID (type 16) if present. Only the first value found wins.
func parseIssuerSubpackets(b []byte, sig *pgpSignature) {
	for len(b) > 0 {
		length, consumed, ok := readSubpacketLength(b)
		if !ok || length == 0 || consumed+length > len(b) {
			return
		}
		packet := b[consumed : consumed+length]
		b = b[consumed+length:]
		ptype := packet[0] & 0x7f
		content := packet[1:]
		switch ptype {
		case 33:
			if sig.issuerFP == nil && len(content) == 21 && content[0] == 4 {
				sig.issuerFP = append([]byte(nil), content[1:]...)
			}
		case 16:
			if sig.issuerKeyID == nil && len(content) == 8 {
				sig.issuerKeyID = append([]byte(nil), content...)
			}
		}
	}
}

func readSubpacketLength(b []byte) (length, consumed int, ok bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	switch {
	case b[0] < 192:
		return int(b[0]), 1, true
	case len(b) >= 2 && b[0] < 255:
		return (int(b[0])-192)<<8 + int(b[1]) + 192, 2, true
	case len(b) >= 5 && b[0] == 255:
		return int(binary.BigEndian.Uint32(b[1:5])), 5, true
	default:
		return 0, 0, false
	}
}

func selectVerificationKey(keys []pgpPublicKey, sig *pgpSignature) (*pgpPublicKey, error) {
	if sig.issuerFP != nil {
		for i := range keys {
			if bytes.Equal(keys[i].fingerprint[:], sig.issuerFP) {
				return &keys[i], nil
			}
		}
	}
	if sig.issuerKeyID != nil {
		for i := range keys {
			if bytes.Equal(keys[i].keyID[:], sig.issuerKeyID) {
				return &keys[i], nil
			}
		}
	}
	if len(keys) == 1 {
		return &keys[0], nil
	}
	return nil, errors.New("signature issuer not found in pinned public key")
}

func verifyDigest(key *pgpPublicKey, hashID crypto.Hash, digest, mpiData []byte) error {
	r := bytes.NewReader(mpiData)
	switch key.algo {
	case 1, 3: // RSA general / sign-only
		raw, _, err := readMPI(r)
		if err != nil {
			return fmt.Errorf("read RSA signature: %w", err)
		}
		size := key.rsaKey.Size()
		if len(raw) > size {
			return errors.New("RSA signature too large")
		}
		sig := make([]byte, size)
		copy(sig[size-len(raw):], raw)
		return rsa.VerifyPKCS1v15(key.rsaKey, hashID, digest, sig)
	case 22: // EdDSA (Ed25519 legacy)
		if key.edKey == nil {
			return errUnsupportedKey
		}
		rr, _, err := readMPI(r)
		if err != nil {
			return fmt.Errorf("read EdDSA r: %w", err)
		}
		ss, _, err := readMPI(r)
		if err != nil {
			return fmt.Errorf("read EdDSA s: %w", err)
		}
		if len(rr) > ed25519.SignatureSize/2 || len(ss) > ed25519.SignatureSize/2 {
			return errors.New("EdDSA signature component too large")
		}
		sig := make([]byte, ed25519.SignatureSize)
		copy(sig[32-len(rr):32], rr)
		copy(sig[64-len(ss):], ss)
		if !ed25519.Verify(key.edKey, digest, sig) {
			return errors.New("ed25519 verification failed")
		}
		return nil
	case 19: // ECDSA
		if key.ecKey == nil {
			return errUnsupportedKey
		}
		rr, _, err := readMPI(r)
		if err != nil {
			return fmt.Errorf("read ECDSA r: %w", err)
		}
		ss, _, err := readMPI(r)
		if err != nil {
			return fmt.Errorf("read ECDSA s: %w", err)
		}
		if !ecdsa.Verify(key.ecKey, digest, new(big.Int).SetBytes(rr), new(big.Int).SetBytes(ss)) {
			return errors.New("ecdsa verification failed")
		}
		return nil
	default:
		return errUnsupportedKey
	}
}

func newHash(algo byte) (hash.Hash, crypto.Hash, error) {
	switch algo {
	case 2:
		return sha1.New(), crypto.SHA1, nil
	case 8:
		return sha256.New(), crypto.SHA256, nil
	case 9:
		return sha512.New384(), crypto.SHA384, nil
	case 10:
		return sha512.New(), crypto.SHA512, nil
	case 11:
		return sha256.New224(), crypto.SHA224, nil
	default:
		return nil, 0, fmt.Errorf("unsupported OpenPGP hash algorithm %d", algo)
	}
}

func parsePublicKeyRing(data []byte) ([]pgpPublicKey, error) {
	raw, err := decodePGPBlock(data)
	if err != nil {
		return nil, err
	}
	packets, err := readPackets(raw)
	if err != nil {
		return nil, err
	}
	var keys []pgpPublicKey
	for _, p := range packets {
		if p.tag != 6 && p.tag != 14 {
			continue
		}
		key, err := parsePublicKeyPacket(p.body)
		if errors.Is(err, errUnsupportedKey) {
			continue
		}
		if err != nil {
			return nil, err
		}
		keys = append(keys, *key)
	}
	if len(keys) == 0 {
		return nil, errors.New("no supported public key packets found")
	}
	return keys, nil
}

func parsePublicKeyPacket(body []byte) (*pgpPublicKey, error) {
	if len(body) < 6 {
		return nil, errors.New("public key packet too short")
	}
	if body[0] != 4 {
		return nil, fmt.Errorf("unsupported public key version %d", body[0])
	}
	key := &pgpPublicKey{algo: body[5]}
	fpInput := make([]byte, 3+len(body))
	fpInput[0] = 0x99
	binary.BigEndian.PutUint16(fpInput[1:3], uint16(len(body)))
	copy(fpInput[3:], body)
	sum := sha1.Sum(fpInput)
	copy(key.fingerprint[:], sum[:])
	copy(key.keyID[:], sum[12:20])

	r := bytes.NewReader(body[6:])
	switch key.algo {
	case 1, 3:
		nRaw, n, err := readMPI(r)
		if err != nil {
			return nil, fmt.Errorf("parse RSA modulus: %w", err)
		}
		eRaw, _, err := readMPI(r)
		if err != nil {
			return nil, fmt.Errorf("parse RSA exponent: %w", err)
		}
		_ = nRaw
		e := new(big.Int).SetBytes(eRaw)
		if !e.IsInt64() || e.Int64() <= 0 || e.Int64() > int64(^uint(0)>>1) {
			return nil, errors.New("invalid RSA exponent")
		}
		if n.Sign() <= 0 {
			return nil, errors.New("invalid RSA modulus")
		}
		key.rsaKey = &rsa.PublicKey{N: n, E: int(e.Int64())}
	case 19:
		oid, err := readOID(r)
		if err != nil {
			return nil, err
		}
		curve, err := curveForOID(oid)
		if err != nil {
			return nil, err
		}
		point, err := readMPIBytes(r)
		if err != nil {
			return nil, fmt.Errorf("parse ECDSA point: %w", err)
		}
		x, y := elliptic.Unmarshal(curve, point)
		if x == nil {
			return nil, errors.New("invalid ECDSA public point")
		}
		key.ecKey = &ecdsa.PublicKey{Curve: curve, X: x, Y: y}
	case 22:
		oid, err := readOID(r)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(oid, ed25519OID) {
			return nil, errUnsupportedKey
		}
		point, err := readMPIBytes(r)
		if err != nil {
			return nil, fmt.Errorf("parse Ed25519 point: %w", err)
		}
		if len(point) != ed25519.PublicKeySize+1 || point[0] != 0x40 {
			return nil, errors.New("invalid Ed25519 public point")
		}
		key.edKey = ed25519.PublicKey(append([]byte(nil), point[1:]...))
	default:
		return nil, errUnsupportedKey
	}
	return key, nil
}

var (
	ed25519OID = []byte{0x2b, 0x06, 0x01, 0x04, 0x01, 0xda, 0x47, 0x0f, 0x01}
	p256OID    = []byte{0x2a, 0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07}
	p384OID    = []byte{0x2b, 0x81, 0x04, 0x00, 0x22}
	p521OID    = []byte{0x2b, 0x81, 0x04, 0x00, 0x23}
)

func curveForOID(oid []byte) (elliptic.Curve, error) {
	switch {
	case bytes.Equal(oid, p256OID):
		return elliptic.P256(), nil
	case bytes.Equal(oid, p384OID):
		return elliptic.P384(), nil
	case bytes.Equal(oid, p521OID):
		return elliptic.P521(), nil
	default:
		return nil, errUnsupportedKey
	}
}

func readOID(r *bytes.Reader) ([]byte, error) {
	n, err := r.ReadByte()
	if err != nil {
		return nil, fmt.Errorf("read curve OID length: %w", err)
	}
	if n == 0 || n == 0xff || int(n) > r.Len() {
		return nil, errors.New("invalid curve OID length")
	}
	oid := make([]byte, int(n))
	if _, err := io.ReadFull(r, oid); err != nil {
		return nil, fmt.Errorf("read curve OID: %w", err)
	}
	return oid, nil
}

// readMPI returns the minimal big-endian bytes of an MPI (without leading
// zero bytes) and its big.Int value.
func readMPI(r *bytes.Reader) ([]byte, *big.Int, error) {
	raw, err := readMPIBytes(r)
	if err != nil {
		return nil, nil, err
	}
	trimmed := bytes.TrimLeft(raw, "\x00")
	value := new(big.Int).SetBytes(trimmed)
	return trimmed, value, nil
}

func readMPIBytes(r *bytes.Reader) ([]byte, error) {
	if r.Len() < 2 {
		return nil, errors.New("truncated MPI length")
	}
	var bits uint16
	if err := binary.Read(r, binary.BigEndian, &bits); err != nil {
		return nil, err
	}
	nbytes := (int(bits) + 7) / 8
	if nbytes > r.Len() {
		return nil, errors.New("truncated MPI body")
	}
	buf := make([]byte, nbytes)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

type pgpPacket struct {
	tag  int
	body []byte
}

func readPackets(data []byte) ([]pgpPacket, error) {
	r := bytes.NewReader(data)
	var packets []pgpPacket
	for r.Len() > 0 {
		hdr, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if hdr&0x80 == 0 {
			return nil, errors.New("invalid OpenPGP packet header")
		}
		var tag int
		var length int
		if hdr&0x40 != 0 {
			// New-format packet header.
			tag = int(hdr & 0x3f)
			l0, err := r.ReadByte()
			if err != nil {
				return nil, errors.New("truncated OpenPGP packet length")
			}
			switch {
			case l0 < 192:
				length = int(l0)
			case l0 < 224:
				l1, err := r.ReadByte()
				if err != nil {
					return nil, errors.New("truncated OpenPGP packet length")
				}
				length = (int(l0)-192)<<8 + int(l1) + 192
			case l0 == 255:
				if r.Len() < 4 {
					return nil, errors.New("truncated OpenPGP packet length")
				}
				var n uint32
				if err := binary.Read(r, binary.BigEndian, &n); err != nil {
					return nil, err
				}
				length = int(n)
			default:
				return nil, errors.New("partial-body OpenPGP packets are unsupported")
			}
		} else {
			// Old-format packet header.
			tag = int((hdr >> 2) & 0x0f)
			switch hdr & 0x03 {
			case 0:
				b, err := r.ReadByte()
				if err != nil {
					return nil, errors.New("truncated OpenPGP packet length")
				}
				length = int(b)
			case 1:
				var n uint16
				if err := binary.Read(r, binary.BigEndian, &n); err != nil {
					return nil, errors.New("truncated OpenPGP packet length")
				}
				length = int(n)
			case 2:
				var n uint32
				if err := binary.Read(r, binary.BigEndian, &n); err != nil {
					return nil, errors.New("truncated OpenPGP packet length")
				}
				length = int(n)
			case 3:
				length = r.Len()
			}
		}
		if length < 0 || length > r.Len() {
			return nil, errors.New("OpenPGP packet length exceeds input")
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, errors.New("truncated OpenPGP packet body")
		}
		packets = append(packets, pgpPacket{tag: tag, body: body})
	}
	return packets, nil
}

// decodePGPBlock accepts either binary OpenPGP packets or one ASCII-armored
// block (public key, signature, etc.).
func decodePGPBlock(data []byte) ([]byte, error) {
	normalized := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	if bytes.Contains(normalized, []byte("-----BEGIN PGP ")) {
		return dearmor(normalized)
	}
	if len(data) == 0 || data[0]&0x80 == 0 {
		return nil, errors.New("input is not OpenPGP data")
	}
	return data, nil
}

func dearmor(data []byte) ([]byte, error) {
	lines := strings.Split(string(data), "\n")
	begin := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "-----BEGIN PGP ") {
			begin = i
			break
		}
	}
	if begin < 0 {
		return nil, errors.New("missing PGP armor header")
	}
	var b64 strings.Builder
	crcSeen := false
	crcExpected := ""
	foundEnd := false
	headersDone := false
	for _, raw := range lines[begin+1:] {
		line := strings.TrimSpace(raw)
		if !headersDone {
			if line == "" {
				headersDone = true
			}
			continue
		}
		if strings.HasPrefix(line, "-----END PGP ") {
			foundEnd = true
			break
		}
		if strings.HasPrefix(line, "=") {
			crcSeen = true
			crcExpected = line[1:]
			continue
		}
		if line == "" {
			continue
		}
		b64.WriteString(line)
	}
	if !foundEnd {
		return nil, errors.New("missing PGP armor footer")
	}
	raw, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil {
		return nil, fmt.Errorf("decode PGP armor: %w", err)
	}
	if crcSeen {
		crc, err := base64.StdEncoding.DecodeString(crcExpected)
		if err != nil || len(crc) != 3 {
			return nil, errors.New("invalid PGP armor checksum")
		}
		got := crc24(raw)
		want := int(crc[0])<<16 | int(crc[1])<<8 | int(crc[2])
		if got != want {
			return nil, errors.New("PGP armor checksum mismatch")
		}
	}
	return raw, nil
}

func crc24(data []byte) int {
	const (
		init = 0xb704ce
		poly = 0x1864cfb
	)
	crc := init
	for _, b := range data {
		crc ^= int(b) << 16
		for i := 0; i < 8; i++ {
			crc <<= 1
			if crc&0x1000000 != 0 {
				crc ^= poly
			}
		}
	}
	return crc & 0xffffff
}
