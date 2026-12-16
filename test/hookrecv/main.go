// Command hookrecv is a webhook receiver for test/itest-alerts.sh: it
// listens on 127.0.0.1:18080 and appends what it gets to /root/hooks.log.
// While /root/hook-fail exists it answers 500.
package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
)

func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat("/root/hook-fail"); err == nil {
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f, err := os.OpenFile("/root/hooks.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		fmt.Fprintf(f, "%s %s %s title=%q\n%s\n---\n", r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get("Title"), b)
		f.Close()
	})
	if err := http.ListenAndServe("127.0.0.1:18080", nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
