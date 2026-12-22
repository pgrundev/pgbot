package conn

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Through the socket, TLS is still about the host in the connection string: that
// host does not even resolve here, and a certificate for another one is refused.
func TestDialSocketKeepsTLSVerification(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "x"}, DNSNames: []string{"db.example.invalid"}, IsCA: true,
		BasicConstraintsValid: true, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, sock := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "s")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	startup := make(chan string, 8)
	go func() { // PostgreSQL up to the encrypted startup message
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if _, err := io.ReadFull(c, make([]byte, 8)); err != nil {
					return
				}
				c.Write([]byte("S"))
				s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
				b := make([]byte, 512)
				n, _ := s.Read(b)
				startup <- string(b[:n])
			}()
		}
	}()
	SetDialSocket(sock)
	defer SetDialSocket("")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dsn := func(host string) string {
		return "postgres://mon:x@" + host + "/app?sslmode=verify-full&sslrootcert=" + ca
	}
	if _, err := Connect(ctx, dsn("db.example.invalid")); err == nil {
		t.Fatal("the fake server hangs up")
	}
	if got := <-startup; !strings.Contains(got, "mon") {
		t.Fatalf("no startup message inside TLS: %q", got)
	}
	if _, err := Connect(ctx, dsn("other.example.invalid")); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a certificate for another host was accepted: %v", err)
	}
	ln.Close()
	if _, err := Connect(ctx, dsn("db.example.invalid")); err == nil || !strings.Contains(err.Error(), "unix") {
		t.Fatalf("without the forwarder there must be no connection: %v", err)
	}
}
