package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"tuimgmt/internal/sys"
)

func TestInstalledReadsFilesWithoutCertbot(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(20 * 24 * time.Hour).UTC().Truncate(time.Second)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: exp, DNSNames: []string{"a.ch", "www.a.ch"}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	f := sys.NewRealFiles(t.TempDir(), "")
	for p, b := range map[string][]byte{
		liveDir + "/README":          []byte("certbot's"),
		liveDir + "/a.ch/cert.pem":   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		liveDir + "/bad.ch/cert.pem": []byte("broken"),
	} {
		if _, err := f.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &sys.FakeRunner{}
	cs := NewManager(r, f, "").Installed()
	if len(cs) != 1 || cs[0].Name != "a.ch" || !cs[0].Expiry.Equal(exp) || len(cs[0].Domains) != 2 {
		t.Errorf("certs %+v", cs)
	}
	if len(r.Calls()) != 0 {
		t.Errorf("ran %v", r.Calls())
	}
}
