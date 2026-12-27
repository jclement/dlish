package updater

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// signingKey is the yt-dlp release key, copied on 2026-12-27 from
// https://github.com/yt-dlp/yt-dlp/blob/master/public.key, where yt-dlp's README sends people. The
// same key came from https://keys.openpgp.org, which lists it under the owner's confirmed e-mail
// address. Stable and nightly releases are both signed with it.
//
//go:embed signing-key.asc
var signingKey string

// signingFingerprint is checked separately, so that swapping the key file alone changes nothing.
const signingFingerprint = "ac0cbbe6848d6a873464af4e57cf65933b5a7581"

// verifier checks release signatures against one key.
type verifier struct {
	keys        openpgp.EntityList
	fingerprint string
}

func newVerifier(armoredKey, fingerprint string) (verifier, error) {
	keys, err := openpgp.ReadArmoredKeyRing(strings.NewReader(armoredKey))
	if err != nil {
		return verifier{}, fmt.Errorf("reading the yt-dlp signing key: %w", err)
	}
	if len(keys) != 1 || hex.EncodeToString(keys[0].PrimaryKey.Fingerprint) != fingerprint {
		return verifier{}, errors.New("reading the yt-dlp signing key: it is not the expected key")
	}
	return verifier{keys: keys, fingerprint: fingerprint}, nil
}

// verify reports an error unless signature is the key's own over signed.
func (v verifier) verify(signed, signature []byte) error {
	signer, err := openpgp.CheckDetachedSignature(v.keys, bytes.NewReader(signed), bytes.NewReader(signature), nil)
	if err != nil {
		return fmt.Errorf("checking the release signature: %w", err)
	}
	if hex.EncodeToString(signer.PrimaryKey.Fingerprint) != v.fingerprint {
		return errors.New("checking the release signature: signed by another key")
	}
	return nil
}

// checksumFor finds a file in the output format of sha256sum.
func checksumFor(sums []byte, name string) ([]byte, error) {
	for line := range strings.Lines(string(sums)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		sum, err := hex.DecodeString(fields[0])
		if err != nil || len(sum) != 32 {
			return nil, fmt.Errorf("the checksum of %s is malformed", name)
		}
		return sum, nil
	}
	return nil, fmt.Errorf("this release has no %s", name)
}
