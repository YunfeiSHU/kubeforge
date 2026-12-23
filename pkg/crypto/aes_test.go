package crypto

import "testing"

func TestEncryptDecryptRoundTrip(t *testing.T) {
	c := NewCipher("super-secret-passphrase-for-tests")
	original := "apiVersion: v1\nkind: Config\ncurrent-context: kind-dev\n"

	enc, err := c.Encrypt(original)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	if enc == original {
		t.Fatalf("expected ciphertext to differ from plaintext")
	}

	dec, err := c.Decrypt(enc)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if dec != original {
		t.Fatalf("round-trip mismatch: got %q, want %q", dec, original)
	}
}
