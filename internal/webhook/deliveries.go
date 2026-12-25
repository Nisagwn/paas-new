package webhook

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// Deliveries reads signed webhook bodies. Anyone can send one and it must
// be buffered whole before its signature can be checked, so their size, the
// time they take and how many are buffered at once are bounded. The zero
// value needs only MaxBody.
type Deliveries struct {
	MaxBody int64
	// ReadTimeout bounds reading one body, SlotWait the wait for one of the
	// maxDeliveries places; zero values take the defaults.
	ReadTimeout, SlotWait time.Duration

	once  sync.Once
	slots chan struct{}
}

// Read returns the body of a delivery signed with secret, or answers the
// request and returns false.
func (d *Deliveries) Read(w http.ResponseWriter, r *http.Request, secret string) ([]byte, bool) {
	d.limitRead(w)
	signature := r.Header.Get("X-Hub-Signature-256")
	if secret == "" || !WellFormedSignature(signature) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": ErrBadSignature.Error()})
		return nil, false
	}
	if r.ContentLength > d.MaxBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload too large"})
		return nil, false
	}
	if !d.acquire(r.Context()) {
		w.Header().Set("Retry-After", "10")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "too many deliveries at once"})
		return nil, false
	}
	defer func() { <-d.slots }()
	lift := d.limitRead(w) // the wait above does not count
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, d.MaxBody))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload too large"})
		return nil, false
	case errors.Is(err, os.ErrDeadlineExceeded):
		writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": "the payload took too long"})
		return nil, false
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read payload"})
		return nil, false
	}
	lift()
	if err := VerifySignature(secret, body, signature); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return nil, false
	}
	return body, true
}

// acquire takes one of the places for buffered deliveries.
func (d *Deliveries) acquire(ctx context.Context) bool {
	d.once.Do(func() { d.slots = make(chan struct{}, maxDeliveries) })
	wait := d.SlotWait
	if wait <= 0 {
		wait = deliverySlotWait
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case d.slots <- struct{}{}:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// limitRead bounds reading the body from now on. Only a complete body lifts
// it: when a delivery is refused early, the server itself reads the rest
// before it answers, and must not wait for a slow sender either.
func (d *Deliveries) limitRead(w http.ResponseWriter) (lift func()) {
	timeout := d.ReadTimeout
	if timeout <= 0 {
		timeout = deliveryReadTimeout
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(timeout)) // unsupported by test recorders
	return func() { rc.SetReadDeadline(time.Time{}) }
}
