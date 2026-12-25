package scale

import (
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// Anybody can send requests to a sleeping deployment, and the activator
// runs inside the control plane: what it holds for them is bounded for all
// deployments together, not only per request.
const (
	// DefaultMaxBuffered bounds the bytes of all held request bodies.
	DefaultMaxBuffered = 64 << 20
	// DefaultMaxWaiting bounds the requests waiting for a wake.
	DefaultMaxWaiting = 1000
	// DefaultBodyTimeout bounds reading one request body.
	DefaultBodyTimeout = time.Minute

	// Bodies are read in chunks of growing size, each paid from the budget
	// before it is allocated: a request costs what it sent, not what its
	// Content-Length promises.
	minChunk = 4 << 10
	maxChunk = 256 << 10
)

var (
	errBusy     = errors.New("too many requests are waiting")
	errTooLarge = errors.New("request body too large")
	errBodyGone = errors.New("activator: request body already released")
)

// limits counts what the activator holds.
type limits struct {
	mu       sync.Mutex
	waiting  int
	buffered int64
	logged   time.Time // last "busy" log line
}

// wait takes a place among the waiting requests; leave gives it back.
func (l *limits) wait(maximum int) (leave func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting >= maximum {
		return nil, false
	}
	l.waiting++
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.waiting--
	}), true
}

func (l *limits) take(n, maximum int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buffered+n > maximum {
		return false
	}
	l.buffered += n
	return true
}

func (l *limits) give(n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buffered -= n
}

// shouldLog limits the "busy" log line, or a flood would fill the log.
func (l *limits) shouldLog() (waiting int, buffered int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.logged) < 10*time.Second {
		return 0, 0, false
	}
	l.logged = time.Now()
	return l.waiting, l.buffered, true
}

func (a *Activator) maxWaiting() int {
	if a.MaxWaiting > 0 {
		return a.MaxWaiting
	}
	return DefaultMaxWaiting
}

func (a *Activator) maxBuffered() int64 {
	if a.MaxBuffered > 0 {
		return a.MaxBuffered
	}
	return DefaultMaxBuffered
}

func (a *Activator) bodyTimeout() time.Duration {
	if a.BodyTimeout > 0 {
		return a.BodyTimeout
	}
	return DefaultBodyTimeout
}

// busy answers a request beyond the limits.
func (a *Activator) busy(w http.ResponseWriter) {
	if waiting, buffered, ok := a.limits.shouldLog(); ok {
		a.Log.Warn("activator: limit reached, refusing requests", "waiting", waiting, "buffered_bytes", buffered)
	}
	w.Header().Set("Retry-After", "5")
	http.Error(w, "too many requests are waiting for deployments to wake up, try again shortly", http.StatusServiceUnavailable)
}

// limitRead bounds reading the request's body from now on. Only a complete
// body lifts it: when a request is refused early, the server itself reads
// the rest before it answers, and must not wait for a slow client either.
func (a *Activator) limitRead(w http.ResponseWriter) (lift func()) {
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(a.bodyTimeout())) // unsupported by test recorders
	return func() { rc.SetReadDeadline(time.Time{}) }
}

// readBody holds r's body in memory: the request may be sent more than
// once. The caller must drop the returned body.
func (a *Activator) readBody(w http.ResponseWriter, r *http.Request) (*heldBody, error) {
	b := &heldBody{refs: 1, give: a.limits.give}
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return b, nil
	}
	if r.ContentLength > MaxBody {
		b.drop()
		return nil, errTooLarge
	}
	lift := a.limitRead(w)

	for next := int64(minChunk); ; next = min(next*2, maxChunk) {
		size := min(next, MaxBody+1-b.size)
		if r.ContentLength > 0 {
			size = min(size, r.ContentLength-b.size)
		}
		if size == 0 {
			lift()
			return b, nil // Content-Length bytes read
		}
		if !a.limits.take(size, a.maxBuffered()) {
			b.drop()
			return nil, errBusy
		}
		b.held += size
		chunk := make([]byte, size)
		n, err := fill(r.Body, chunk)
		if n > 0 {
			b.chunks = append(b.chunks, chunk[:n])
			b.size += int64(n)
		}
		switch {
		case b.size > MaxBody:
			b.drop()
			return nil, errTooLarge
		case err == io.EOF:
			lift()
			return b, nil
		case err != nil:
			b.drop()
			return nil, err
		}
	}
}

// fill reads until p is full. Unlike io.ReadFull it returns the reader's
// own error, which tells a complete body from a cut-off one.
func fill(r io.Reader, p []byte) (n int, err error) {
	for n < len(p) && err == nil {
		var m int
		m, err = r.Read(p[n:])
		n += m
	}
	return n, err
}

// bodyError answers a request whose body could not be held.
func (a *Activator) bodyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBusy):
		a.busy(w)
	case errors.Is(err, errTooLarge):
		http.Error(w, "request body too large while the deployment wakes up", http.StatusRequestEntityTooLarge)
	case errors.Is(err, os.ErrDeadlineExceeded):
		http.Error(w, "the request body took too long", http.StatusRequestTimeout)
	default:
		http.Error(w, "read body", http.StatusBadRequest)
	}
}

// heldBody is a request body in memory. The activator holds one reference
// for retries (drop), every open reader another; the bytes return to the
// budget with the last one. A response that streams for hours therefore
// does not keep the request's body.
type heldBody struct {
	mu      sync.Mutex
	chunks  [][]byte
	size    int64 // length of the body
	held    int64 // bytes taken from the budget
	refs    int
	dropped bool
	give    func(int64)
}

func (b *heldBody) unref() { // with b.mu held
	if b.refs--; b.refs == 0 {
		b.chunks = nil
		b.give(b.held)
	}
}

// drop ends the activator's own reference: no more retries.
func (b *heldBody) drop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.dropped {
		b.dropped = true
		b.unref()
	}
}

// sending reports whether a reader has not reached the end yet.
func (b *heldBody) sending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refs > 0 && b.dropped || b.refs > 1
}

// open returns a new reader over the whole body.
func (b *heldBody) open() (io.ReadCloser, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dropped {
		return nil, errBodyGone
	}
	b.refs++
	return &heldReader{body: b, chunks: b.chunks}, nil
}

type heldReader struct {
	mu     sync.Mutex
	body   *heldBody // nil once closed
	chunks [][]byte  // what is left
	off    int       // in chunks[0]
}

func (r *heldReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.chunks) == 0 {
		r.release()
		return 0, io.EOF
	}
	n := copy(p, r.chunks[0][r.off:])
	if r.off += n; r.off == len(r.chunks[0]) {
		r.chunks, r.off = r.chunks[1:], 0
	}
	return n, nil
}

func (r *heldReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.release()
	return nil
}

func (r *heldReader) release() {
	if r.body == nil {
		return
	}
	r.body.mu.Lock()
	r.body.unref()
	r.body.mu.Unlock()
	r.body, r.chunks = nil, nil
}
