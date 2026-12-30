package qr

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

// Pins output that was compared module by module with another encoder (python-qrcode) and read by real decoders.
// Do both again before changing the hash.
func TestQRCode(t *testing.T) {
	g, err := Encode("otpauth://totp/serverchen:admin?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=serverchen")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(g.SVGPath())))[:16]; got != "5f030e6e50e8926c" {
		t.Errorf("hash = %s", got)
	}
	// The longest user name must fit.
	if _, err := Encode("otpauth://totp/serverchen:" + strings.Repeat("a", 32) + "?secret=" + strings.Repeat("A", 32) + "&issuer=serverchen"); err != nil {
		t.Error(err)
	}
	if _, err := Encode(strings.Repeat("a", maxText+1)); err == nil {
		t.Error("too long a text was accepted")
	}
}
