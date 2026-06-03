package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"

	"golang.org/x/text/unicode/norm"
)

// canonicalizeJSON parses raw JSON and re-emits it deterministically:
//   - Object keys are sorted recursively
//   - Insignificant whitespace stripped
//   - Numbers are preserved exactly as written (no float64 round-trip; integers
//     above 2^53 stay distinct and `1` does NOT equal `1.0`)
//   - Output bytes are NFC-normalized so the same string in NFC vs. NFD
//     encodings hashes identically (cross-platform retry safety)
//
// Returns identical output for any two semantically-equal JSON inputs, which
// is what the idempotency request-hash defense requires.
func canonicalizeJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("canonicalize: %w", err)
	}
	var buf bytes.Buffer
	if err := writeCanonical(&buf, v); err != nil {
		return nil, err
	}
	// NFC-normalize the whole output. Structural chars (`{}[]",:`) are ASCII
	// so they're unaffected; only Unicode string content gets normalized.
	return norm.NFC.Bytes(buf.Bytes()), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		// Preserve exactly as written; no float coercion.
		buf.WriteString(string(t))
	case string:
		b, err := json.Marshal(t)
		if err != nil {
			return err
		}
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, x := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, x); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			b, err := json.Marshal(k)
			if err != nil {
				return err
			}
			buf.Write(b)
			buf.WriteByte(':')
			if err := writeCanonical(buf, t[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		return fmt.Errorf("canonicalize: unsupported type %T", v)
	}
	return nil
}

// hashRequest computes sha256(userID || ":" || canonical(body)) — the server's
// verification that two retries of the same idempotency key carry the same
// payload.
func hashRequest(userID string, body []byte) ([]byte, error) {
	canon, err := canonicalizeJSON(body)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write([]byte(userID))
	h.Write([]byte(":"))
	h.Write(canon)
	return h.Sum(nil), nil
}
