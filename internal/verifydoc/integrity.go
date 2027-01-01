// Package verifydoc holds the two documents pgbot exchanges with an external
// verification runner: the request it exports and the result it reads back.
// pgbot never provisions a database, applies a change or runs a workload; the
// runner does that on isolated copies, and this package only checks and shows
// what it reports. Neither document may hold a credential or connection detail.
package verifydoc

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxBytes bounds either document.
const MaxBytes = 4 << 20

// Both documents carry their integrity fields in a "provenance" object:
//
//	digest    = hex SHA-256 of the compact JSON document with digest set to ""
//	            and signature removed
//	signature = hex HMAC-SHA-256 of the 32 raw digest bytes (optional)
//
// "Compact" keeps the file's own key order and number spelling. Strings are
// spelled as encoding/json does by default ("<", ">" and "&" escaped), so a
// document that jq or Python wrote again still verifies, and a field this build
// does not know is covered by the digest like any other.
const integrityKey = "provenance"

type member struct {
	key string // as spelled in the file, quotes included
	raw json.RawMessage
}

func members(raw []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var out []member
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, errors.New("not valid JSON")
		}
		name := t.(string) // object keys are always strings
		// encoding/json matches keys without regard to case and lets the last one
		// win, so a second spelling could show a reader another value.
		if low := strings.ToLower(name); seen[low] {
			return nil, fmt.Errorf("field %.64q appears twice", name)
		} else {
			seen[low] = true
		}
		start := bytes.TrimRight(raw[:dec.InputOffset()], " \t\r\n")
		m := member{key: string(start[keyStart(start):])}
		if err := dec.Decode(&m.raw); err != nil {
			return nil, errors.New("not valid JSON")
		}
		out = append(out, m)
	}
	if _, err := dec.Token(); err != nil {
		return nil, errors.New("not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON document")
	}
	return out, nil
}

// keyStart finds the opening quote of the key that ends at the end of b.
func keyStart(b []byte) int {
	for i := len(b) - 2; i >= 0; i-- {
		if b[i] != '"' {
			continue
		}
		slashes := 0
		for j := i - 1; j >= 0 && b[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			return i
		}
	}
	return 0
}

func join(ms []member) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(m.key)
		b.WriteByte(':')
		b.Write(m.raw)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// respell rewrites every string of a compact JSON document the way
// encoding/json writes it. Everything else is copied.
func respell(compact []byte) ([]byte, error) {
	out := make([]byte, 0, len(compact))
	for i := 0; i < len(compact); i++ {
		if compact[i] != '"' {
			out = append(out, compact[i])
			continue
		}
		end := i + 1
		for compact[end] != '"' { // valid JSON, so the string is closed
			if compact[end] == '\\' {
				end++
			}
			end++
		}
		var v string
		if err := json.Unmarshal(compact[i:end+1], &v); err != nil {
			return nil, errors.New("not valid JSON")
		}
		q, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out, i = append(out, q...), end
	}
	return out, nil
}

// Digest computes the document digest described above.
func Digest(raw []byte) ([32]byte, error) { return digest(raw, respell) }

// digest hashes the document with its strings as spell returns them.
func digest(raw []byte, spell func([]byte) ([]byte, error)) ([32]byte, error) {
	var zero [32]byte
	if len(raw) > MaxBytes {
		return zero, fmt.Errorf("document is %d bytes, limit %d", len(raw), MaxBytes)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return zero, errors.New("not valid JSON")
	}
	doc, err := spell(compact.Bytes())
	if err != nil {
		return zero, err
	}
	top, err := members(doc)
	if err != nil {
		return zero, err
	}
	found := false
	for i := range top {
		if top[i].key != `"`+integrityKey+`"` {
			continue
		}
		found = true
		prov, err := members(top[i].raw)
		if err != nil {
			return zero, err
		}
		kept := prov[:0]
		hasDigest := false
		for _, m := range prov {
			switch m.key {
			case `"digest"`:
				m.raw, hasDigest = json.RawMessage(`""`), true
			case `"signature"`:
				continue
			}
			kept = append(kept, m)
		}
		if !hasDigest {
			return zero, errors.New("provenance has no digest")
		}
		top[i].raw = join(kept)
	}
	if !found {
		return zero, errors.New("document has no provenance")
	}
	return sha256.Sum256(join(top)), nil
}

// Sign returns the hex HMAC of a digest.
func Sign(digest [32]byte, key []byte) string {
	h := hmac.New(sha256.New, key)
	h.Write(digest[:])
	return hex.EncodeToString(h.Sum(nil))
}

// Signature check outcomes.
const (
	SignatureNone      = "unsigned"
	SignatureUnchecked = "signed, not checked (no key given)"
	SignatureValid     = "valid"
)

// checkIntegrity compares the digest and, with a key, the signature. The digest
// alone proves the file is undamaged, not who wrote it.
func checkIntegrity(raw []byte, stated, signature string, key []byte) (string, error) {
	want, err := Digest(raw)
	if err != nil {
		return "", err
	}
	if stated == "" {
		return "", errors.New("the document has no digest, so an edit could not be noticed")
	}
	matches := func() bool {
		return hmac.Equal([]byte(strings.ToLower(stated)), []byte(hex.EncodeToString(want[:])))
	}
	if !matches() {
		// A writer that copied a string through with an unusual escape hashed it
		// as it stands in the file.
		if want, err = digest(raw, func(b []byte) ([]byte, error) { return b, nil }); err != nil {
			return "", err
		}
	}
	if !matches() {
		return "", errors.New("the digest does not match the content: the document was edited or cut")
	}
	switch {
	case len(key) == 0 && signature == "":
		return SignatureNone, nil
	case len(key) == 0:
		return SignatureUnchecked, nil
	case signature == "":
		return "", errors.New("a key was given but the document is not signed")
	case !hmac.Equal([]byte(strings.ToLower(signature)), []byte(Sign(want, key))):
		return "", errors.New("the signature does not match this key")
	}
	return SignatureValid, nil
}
