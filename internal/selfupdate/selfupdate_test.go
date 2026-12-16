package selfupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdate(t *testing.T) {
	newBin := []byte("#!/bin/sh\necho tuimgmt v9.9.9\n")
	sum := sha256.Sum256(newBin)
	sums := hex.EncodeToString(sum[:]) + "  " + FileName() + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			w.Write([]byte(sums))
		case "/" + FileName():
			w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "tuimgmt")
	os.WriteFile(exe, []byte("old"), 0o755)
	u := &Updater{Base: srv.URL, Exe: exe}
	ctx := context.Background()
	if r, err := u.Update(ctx, true); err != nil || !r.Available || r.Updated {
		t.Fatalf("check: %+v %v", r, err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatal("check replaced the binary")
	}
	r, err := u.Update(ctx, false)
	if err != nil || !r.Updated || r.Version != "v9.9.9" {
		t.Fatalf("update: %+v %v", r, err)
	}
	if r, err := u.Update(ctx, false); err != nil || r.Updated {
		t.Fatalf("second update: %+v %v", r, err)
	}
	// a wrong checksum replaces nothing
	os.WriteFile(exe, []byte("old"), 0o755)
	sums = strings.Repeat("0", 64) + "  " + FileName() + "\n"
	if _, err := u.Update(ctx, false); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("bad sum: %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatal("replaced despite a bad sum")
	}
	if _, err := BaseURL("1.0; rm"); err == nil {
		t.Error("bad version accepted")
	}
}

func TestSignature(t *testing.T) {
	newBin := []byte("#!/bin/sh\necho tuimgmt v9.9.9\n")
	sum := sha256.Sum256(newBin)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + FileName() + "\n")
	pub, priv, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	sign := func(k ed25519.PrivateKey) string {
		return base64.StdEncoding.EncodeToString(ed25519.Sign(k, sums)) + "\n"
	}
	sig := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/SHA256SUMS":
			w.Write(sums)
		case r.URL.Path == "/SHA256SUMS.sig" && sig != "":
			w.Write([]byte(sig))
		case r.URL.Path == "/"+FileName():
			w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "tuimgmt")
	os.WriteFile(exe, []byte("old"), 0o755)
	u := &Updater{Base: srv.URL, Exe: exe, Key: base64.StdEncoding.EncodeToString(pub)}
	for _, s := range []string{"", "nonsense", sign(other)} {
		sig = s
		if _, err := u.Update(context.Background(), false); err == nil {
			t.Errorf("accepted signature %q", s)
		}
		if b, _ := os.ReadFile(exe); string(b) != "old" {
			t.Fatal("replaced without a good signature")
		}
	}
	sig = sign(priv)
	if r, err := u.Update(context.Background(), false); err != nil || !r.Updated {
		t.Fatalf("%+v %v", r, err)
	}
}
