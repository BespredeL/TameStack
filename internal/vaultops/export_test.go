package vaultops

import (
	"bytes"
	"testing"
)

func TestSealAndOpenPayload(t *testing.T) {
	original := []byte(`{"servers":[{"host":"192.0.2.10"}]}`)
	sealed, err := SealPayload(original, "strong-passphrase")
	if err != nil {
		t.Fatalf("SealPayload: %v", err)
	}

	got, err := OpenPayload(sealed, "strong-passphrase")
	if err != nil {
		t.Fatalf("OpenPayload: %v", err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("mismatch: got %s, want %s", got, original)
	}

	if _, err := OpenPayload(sealed, "wrong-passphrase"); err == nil {
		t.Fatalf("expected error on wrong password")
	}
}
