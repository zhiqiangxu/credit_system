package mock

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

// Sign returns the hex-encoded HMAC-SHA256 of (timestamp + "." + body) using
// the shared secret. Mirrors Stripe-Signature v1 scheme so verification logic
// translates 1:1 to real Stripe later.
func Sign(secret []byte, ts time.Time, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(strconv.FormatInt(ts.Unix(), 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify recomputes the signature and compares in constant time on raw bytes
// (defends against timing attacks on hex comparison). Returns nil on match.
// Caller is responsible for the timestamp tolerance check.
func Verify(secret []byte, tsHeader string, body []byte, sigHex string) error {
	tsInt, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return fmt.Errorf("bad timestamp header: %w", err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(strconv.FormatInt(time.Unix(tsInt, 0).Unix(), 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := mac.Sum(nil)

	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return fmt.Errorf("bad signature encoding: %w", err)
	}
	if subtle.ConstantTimeCompare(expected, got) != 1 {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}
