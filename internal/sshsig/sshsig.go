// Package sshsig reads and writes SSH signatures of files, as made by
// ssh-keygen -Y and by git with gpg.format=ssh.
package sshsig

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"

	"golang.org/x/crypto/ssh"
)

const magic = "SSHSIG"

type blob struct {
	Version   uint32
	PublicKey []byte
	Namespace string
	Reserved  string
	HashAlg   string
	Signature []byte
}

type signedData struct {
	Namespace string
	Reserved  string
	HashAlg   string
	Hash      []byte
}

func digest(alg string, msg []byte) ([]byte, error) {
	var h hash.Hash
	switch alg {
	case "sha256":
		h = sha256.New()
	case "sha512":
		h = sha512.New()
	default:
		return nil, fmt.Errorf("unknown hash %q", alg)
	}
	h.Write(msg)
	return h.Sum(nil), nil
}

func covered(ns, alg string, sum []byte) []byte {
	return append([]byte(magic), ssh.Marshal(signedData{ns, "", alg, sum})...)
}

// Sign makes an armored signature.
func Sign(s ssh.Signer, ns string, msg []byte) (string, error) {
	sum, _ := digest("sha512", msg)
	sig, err := s.Sign(rand.Reader, covered(ns, "sha512", sum))
	if err != nil {
		return "", err
	}
	b := append([]byte(magic), ssh.Marshal(blob{1, s.PublicKey().Marshal(), ns, "", "sha512", ssh.Marshal(sig)})...)
	enc := base64.StdEncoding.EncodeToString(b)
	var out bytes.Buffer
	out.WriteString("-----BEGIN SSH SIGNATURE-----\n")
	for len(enc) > 70 {
		out.WriteString(enc[:70] + "\n")
		enc = enc[70:]
	}
	out.WriteString(enc + "\n-----END SSH SIGNATURE-----\n")
	return out.String(), nil
}

// Verify checks an armored signature and gives the key that made it. It says
// nothing about whose key that is.
func Verify(armored, ns string, msg []byte) (ssh.PublicKey, error) {
	p, _ := pem.Decode([]byte(armored))
	if p == nil || p.Type != "SSH SIGNATURE" || !bytes.HasPrefix(p.Bytes, []byte(magic)) {
		return nil, errors.New("not an SSH signature")
	}
	var b blob
	if err := ssh.Unmarshal(p.Bytes[len(magic):], &b); err != nil {
		return nil, err
	}
	if b.Version != 1 {
		return nil, fmt.Errorf("unknown signature version %d", b.Version)
	}
	if b.Namespace != ns {
		return nil, fmt.Errorf("signature is for %q, not %q", b.Namespace, ns)
	}
	key, err := ssh.ParsePublicKey(b.PublicKey)
	if err != nil {
		return nil, err
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(b.Signature, &sig); err != nil {
		return nil, err
	}
	if key.Type() == ssh.KeyAlgoRSA && sig.Format == ssh.KeyAlgoRSA {
		return nil, errors.New("SHA-1 signatures aren't accepted")
	}
	sum, err := digest(b.HashAlg, msg)
	if err != nil {
		return nil, err
	}
	if err := key.Verify(covered(ns, b.HashAlg, sum), &sig); err != nil {
		return key, err
	}
	return key, nil
}
