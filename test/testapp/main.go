// Command testapp stands in for a Rust app in the integration tests: it
// listens on 127.0.0.1:$PORT and answers with its version and $GREETING.
// Built with -X main.broken=yes, it exits at once (to test the rollback).
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
)

var (
	version = "dev"
	broken  = ""
)

func main() {
	if broken != "" {
		log.Fatal("broken build")
	}
	http.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "testapp %s greeting=%s host=%s proto=%s\n", version, os.Getenv("GREETING"), r.Host, r.Header.Get("X-Forwarded-Proto"))
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), nil))
}
