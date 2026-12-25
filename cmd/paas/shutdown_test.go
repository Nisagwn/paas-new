package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

// An endless stream on one server neither holds up shutdown nor takes the
// other server's grace period.
func TestCloseServers(t *testing.T) {
	serve := func(h http.HandlerFunc) (*http.Server, string) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: h}
		go srv.Serve(ln)
		return srv, "http://" + ln.Addr().String()
	}
	started := make(chan struct{}, 2)
	stream, streamURL := serve(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
	})
	short, shortURL := serve(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, "done")
	})

	resp, err := http.Get(streamURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get(shortURL)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-started
	<-started

	begin := time.Now()
	closeServers(slog.New(slog.DiscardHandler), 500*time.Millisecond, stream, nil, short)
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("took %s", d)
	}
	if got := <-answer; got != "done" {
		t.Fatalf("request in progress: %q", got)
	}
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the stream was not closed")
	}
	if _, err := http.Get(streamURL); err == nil {
		t.Fatal("still accepting connections")
	}
}
