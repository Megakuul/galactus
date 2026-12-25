package clusteragent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"testing"
	"time"
)

func testCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))
}

// Only who has the certificate of the cluster with its key is let in.
func TestPeerTLS(t *testing.T) {
	cert := testCert(t)
	conf, err := peerTLS(cert)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "in") })}
	go func() { _ = srv.Serve(tls.NewListener(slowListener{l}, conf)) }()
	defer srv.Close()
	ask := func(conf *tls.Config) error {
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: conf}}
		req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://"+l.Addr().String(), nil)
		res, err := c.Do(req)
		if err == nil {
			_, err = io.ReadAll(res.Body)
			res.Body.Close()
		}
		return err
	}
	if err := ask(conf); err != nil {
		t.Errorf("a member: %v", err)
	}
	if err := ask(&tls.Config{InsecureSkipVerify: true}); err == nil {
		t.Error("in without a certificate")
	}
	other, _ := peerTLS(testCert(t))
	if err := ask(other); err == nil {
		t.Error("in with another certificate")
	}
	other.VerifyConnection = nil
	if err := ask(other); err == nil {
		t.Error("in with another certificate, whatever the server has")
	}
	if _, err := peerTLS("nonsense"); err == nil {
		t.Error("nonsense")
	}
}
