package main

import (
	"crypto/tls"
	"os"
	"testing"
)

func TestTemporaryPair(t *testing.T) {
	for _, host := range []string{"store.example.org", "127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			cert, key, err := temporaryPair(host)
			if err != nil {
				t.Fatal(err)
			}
			pair, err := tls.X509KeyPair(cert, key)
			if err != nil {
				t.Fatal(err)
			}
			if err := pair.Leaf.VerifyHostname(host); err != nil {
				t.Fatal(err)
			}
			if err := pair.Leaf.VerifyHostname("other.example.org"); err == nil {
				t.Fatal("certificate covers an unrelated host")
			}
		})
	}
}

func TestInvalidMountsNeverFallBackToTemporaryTLS(t *testing.T) {
	for _, files := range [][]string{{"server.crt"}, {"server.key"}, {"server.crt", "server.key"}} {
		dir := t.TempDir()
		for _, file := range files {
			if err := os.WriteFile(dir+"/"+file, []byte("invalid"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := setupTLS("https://localhost:8443", dir, dir+"/out"); err == nil {
			t.Fatalf("accepted invalid files %v", files)
		}
		if _, err := os.Stat(dir + "/out"); !os.IsNotExist(err) {
			t.Fatal("invalid TLS material was staged")
		}
	}
}
