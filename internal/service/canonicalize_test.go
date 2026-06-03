package service

import (
	"bytes"
	"testing"
)

func TestCanonicalize_KeyOrderingNormalized(t *testing.T) {
	a := []byte(`{"b":2,"a":1}`)
	b := []byte(`{"a":1,"b":2}`)
	ca, err := canonicalizeJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := canonicalizeJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ca, cb) {
		t.Fatalf("expected identical canonical forms\n  a=%s\n  b=%s", ca, cb)
	}
}

func TestCanonicalize_WhitespaceNormalized(t *testing.T) {
	a := []byte(`{"k":"v"}`)
	b := []byte("\n{\n\t\"k\"   :   \"v\"\n}\n")
	ca, _ := canonicalizeJSON(a)
	cb, _ := canonicalizeJSON(b)
	if !bytes.Equal(ca, cb) {
		t.Fatalf("expected identical canonical forms\n  a=%s\n  b=%s", ca, cb)
	}
}

func TestCanonicalize_NestedObjects(t *testing.T) {
	a := []byte(`{"outer":{"z":3,"a":1},"top":"x"}`)
	b := []byte(`{"top":"x","outer":{"a":1,"z":3}}`)
	ca, _ := canonicalizeJSON(a)
	cb, _ := canonicalizeJSON(b)
	if !bytes.Equal(ca, cb) {
		t.Fatalf("nested objects should be sorted recursively\n  a=%s\n  b=%s", ca, cb)
	}
}

func TestCanonicalize_DifferentValues_Differ(t *testing.T) {
	a := []byte(`{"k":1}`)
	b := []byte(`{"k":2}`)
	ca, _ := canonicalizeJSON(a)
	cb, _ := canonicalizeJSON(b)
	if bytes.Equal(ca, cb) {
		t.Fatal("different values must produce different canonical forms")
	}
}

func TestHashRequest_SameContent_SameHash(t *testing.T) {
	user := "u-1"
	a := []byte(`{"credit_package_id":"pkg-1"}`)
	b := []byte(` { "credit_package_id" : "pkg-1" } `)
	ha, err := hashRequest(user, a)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hashRequest(user, b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ha, hb) {
		t.Fatalf("semantically equal bodies must hash identically")
	}
}

func TestHashRequest_DifferentUsers_DifferentHash(t *testing.T) {
	body := []byte(`{"x":1}`)
	h1, _ := hashRequest("u1", body)
	h2, _ := hashRequest("u2", body)
	if bytes.Equal(h1, h2) {
		t.Fatal("user_id must be part of the hash")
	}
}

func TestHashRequest_DifferentBody_DifferentHash(t *testing.T) {
	user := "u-1"
	h1, _ := hashRequest(user, []byte(`{"x":1}`))
	h2, _ := hashRequest(user, []byte(`{"x":2}`))
	if bytes.Equal(h1, h2) {
		t.Fatal("different bodies must hash differently")
	}
}

// L6: NFC vs NFD-encoded strings must hash identically.
func TestCanonicalize_UnicodeNormalization(t *testing.T) {
	// "café" — NFC composed form (single codepoint é = U+00E9).
	nfc := []byte("{\"service\":\"café\"}")
	// "café" — NFD decomposed form (e + combining acute = U+0065 U+0301).
	nfd := []byte("{\"service\":\"café\"}")
	a, err := canonicalizeJSON(nfc)
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalizeJSON(nfd)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("NFC vs NFD should canonicalize to the same bytes\n  nfc=%q\n  nfd=%q", a, b)
	}
}

// L7: large integers above float64 precision must not collide.
func TestCanonicalize_LargeIntegers_DistinctHashes(t *testing.T) {
	a, err := canonicalizeJSON([]byte(`{"id":9007199254740993}`)) // 2^53 + 1
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalizeJSON([]byte(`{"id":9007199254740992}`)) // 2^53
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a, b) {
		t.Fatal("numbers above 2^53 must canonicalize to distinct bytes (use json.Number)")
	}
}

// L7: integer vs float-string forms canonicalize differently (strict).
func TestCanonicalize_IntegerVsFloatLiteral_Differ(t *testing.T) {
	a, _ := canonicalizeJSON([]byte(`{"k":1}`))
	b, _ := canonicalizeJSON([]byte(`{"k":1.0}`))
	if bytes.Equal(a, b) {
		t.Fatal("`1` and `1.0` are different literals with json.Number; they should not collide")
	}
}
