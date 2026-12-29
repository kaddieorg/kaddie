package gitpush

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Signer signs commits with an OpenPGP key.
type Signer struct{ key *openpgp.Entity }

// NewSigner takes one ASCII-armored private key without a passphrase. It
// refuses a key whose signatures of one commit differ, such as an ECDSA key: a
// repeated push has to make the same commit.
func NewSigner(armored string) (*Signer, error) {
	keys, err := openpgp.ReadArmoredKeyRing(strings.NewReader(armored))
	if err != nil {
		return nil, fmt.Errorf("read the signing key: %w", err)
	}
	if len(keys) != 1 || keys[0].PrivateKey == nil || keys[0].PrivateKey.Encrypted {
		return nil, errors.New("the signing key must be one private key without a passphrase")
	}
	s := &Signer{keys[0]}
	var first, second object.Commit
	if err := errors.Join(s.sign(&first), s.sign(&second)); err != nil {
		return nil, fmt.Errorf("try the signing key: %w", err)
	}
	if first.PGPSignature != second.PGPSignature {
		return nil, errors.New("the signing key's signatures differ each time: use an Ed25519 or RSA key")
	}
	return s, nil
}

// sign dates the signature like the commit, or like the key when that is newer.
func (s *Signer) sign(c *object.Commit) error {
	at := c.Committer.When
	created := []time.Time{s.key.PrimaryKey.CreationTime}
	for _, sub := range s.key.Subkeys {
		created = append(created, sub.PublicKey.CreationTime)
	}
	for _, t := range created {
		if t.After(at) {
			at = t
		}
	}
	unsigned := &plumbing.MemoryObject{}
	if err := c.EncodeWithoutSignature(unsigned); err != nil {
		return err
	}
	r, err := unsigned.Reader()
	if err != nil {
		return err
	}
	random := false
	var signature strings.Builder
	if err := openpgp.ArmoredDetachSign(&signature, s.key, r, &packet.Config{
		Time: func() time.Time { return at }, NonDeterministicSignaturesViaNotation: &random,
	}); err != nil {
		return err
	}
	c.PGPSignature = signature.String() + "\n"
	return nil
}
