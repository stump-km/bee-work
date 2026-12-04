package main

import "testing"

func TestSecureHashEqual(t *testing.T) {
	hash := hashToken("high-entropy-token")
	if !secureHashEqual(hash, hashToken("high-entropy-token")) {
		t.Fatal("equal token digests did not match")
	}
	if secureHashEqual(hash, hashToken("different-token")) {
		t.Fatal("different token digests matched")
	}
	if secureHashEqual(hash, "short") {
		t.Fatal("different-length digest matched")
	}
}
