package unit

import (
	"strconv"
	"testing"
	"time"

	"github.com/credit-system/mvp/internal/gateway/mock"
)

func TestSign_Verify_RoundTrip(t *testing.T) {
	secret := []byte("s3cr3t")
	ts := time.Now()
	body := []byte(`{"event_id":"evt_1","event_type":"payment_succeeded"}`)

	sig := mock.Sign(secret, ts, body)
	if err := mock.Verify(secret, strconv.FormatInt(ts.Unix(), 10), body, sig); err != nil {
		t.Fatalf("verify should succeed: %v", err)
	}
}

func TestVerify_TamperedBody_Fails(t *testing.T) {
	secret := []byte("s3cr3t")
	ts := time.Now()
	body := []byte(`{"event_id":"evt_1"}`)

	sig := mock.Sign(secret, ts, body)
	tampered := []byte(`{"event_id":"evt_2"}`)
	if err := mock.Verify(secret, strconv.FormatInt(ts.Unix(), 10), tampered, sig); err == nil {
		t.Fatal("verify should fail on tampered body")
	}
}

func TestVerify_TamperedSignature_Fails(t *testing.T) {
	secret := []byte("s3cr3t")
	ts := time.Now()
	body := []byte(`{"event_id":"evt_1"}`)

	sig := mock.Sign(secret, ts, body)
	tamperedSig := "00" + sig[2:]
	if err := mock.Verify(secret, strconv.FormatInt(ts.Unix(), 10), body, tamperedSig); err == nil {
		t.Fatal("verify should fail on tampered signature")
	}
}

func TestVerify_WrongSecret_Fails(t *testing.T) {
	ts := time.Now()
	body := []byte(`{}`)
	sig := mock.Sign([]byte("one"), ts, body)
	if err := mock.Verify([]byte("other"), strconv.FormatInt(ts.Unix(), 10), body, sig); err == nil {
		t.Fatal("verify should fail on wrong secret")
	}
}

func TestVerify_BadTimestampHeader(t *testing.T) {
	if err := mock.Verify([]byte("s"), "not-a-number", []byte("{}"), "deadbeef"); err == nil {
		t.Fatal("verify should fail on unparseable timestamp")
	}
}
