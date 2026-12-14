package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"time"
)

// Stage the server pair in private tmpfs so restrictive host permissions work
// without granting the web server root privileges or modifying the originals.
func setupTLS(storeURL, input, output string) error {
	cert, certErr := os.ReadFile(input + "/server.crt")
	key, keyErr := os.ReadFile(input + "/server.key")
	if errors.Is(certErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist) {
		u, err := url.Parse(storeURL)
		if err != nil || u.Hostname() == "" {
			return errors.New("invalid STORE_URL")
		}
		cert, key, err = temporaryPair(u.Hostname())
		if err != nil {
			return err
		}
		slog.Warn("No TLS files mounted, using a temporary self-signed certificate")
	} else if certErr != nil || keyErr != nil {
		return errors.New("mount both server.crt and server.key as readable files")
	}
	if _, err := tls.X509KeyPair(cert, key); err != nil {
		return errors.New("invalid or mismatched server.crt and server.key")
	}
	if err := os.Mkdir(output, 0700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{"server.crt": cert, "server.key": key} {
		path := output + "/" + name
		if err := os.WriteFile(path, data, 0600); err != nil {
			return err
		}
		if err := os.Chown(path, nginxUID, nginxUID); err != nil {
			return err
		}
	}
	return nil
}

func temporaryPair(host string) ([]byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	cert := &x509.Certificate{
		NotBefore:   now.Add(-time.Minute),
		NotAfter:    now.AddDate(1, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		cert.IPAddresses = []net.IP{ip}
	} else {
		cert.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	raw, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}), nil
}
