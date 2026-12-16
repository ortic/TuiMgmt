// Command relsign signs releases. It isn't part of tuimgmt itself.
//
//	go run ./cmd/relsign keygen <file>   makes a key pair: the private key goes
//	                                     into the file, the public key is printed
//	go run ./cmd/relsign sign <file>     writes <file>.sig with the private key
//	                                     in $TUIMGMT_SIGN_KEY
//
// sign fails when the key doesn't belong to internal/selfupdate/release.pub.
// Without a key there it does nothing: releases aren't signed yet.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"tuimgmt/internal/selfupdate"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "relsign:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: relsign keygen <private key file> | sign <file>")
	}
	switch args[0] {
	case "keygen":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(args[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed())); err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
		fmt.Fprintf(os.Stderr, `The line above goes into internal/selfupdate/release.pub.
The private key is in %s: make it the repository secret TUIMGMT_SIGN_KEY
(gh secret set TUIMGMT_SIGN_KEY < %s), keep a copy offline and delete the file.
`, args[1], args[1])
		return nil
	case "sign":
		key := selfupdate.ReleaseKey()
		if key == "" {
			fmt.Fprintln(os.Stderr, "relsign: no key in release.pub, the release isn't signed")
			return nil
		}
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("TUIMGMT_SIGN_KEY")))
		if err != nil || len(seed) != ed25519.SeedSize {
			return errors.New("TUIMGMT_SIGN_KEY isn't set to a private key of keygen")
		}
		data, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.NewKeyFromSeed(seed), data))
		if err := selfupdate.Verify(key, data, sig); err != nil {
			return fmt.Errorf("TUIMGMT_SIGN_KEY doesn't belong to release.pub: %w", err)
		}
		return os.WriteFile(args[1]+".sig", []byte(sig+"\n"), 0o644)
	}
	return fmt.Errorf("unknown command %s", args[0])
}
