package scale

import (
	"net/http"
	"testing"
)

// The app behind the activator sees the request as Traefik sent it: the
// forwarding headers, the host and the query stay, our hop is appended.
func TestActivatorForwardedHeaders(t *testing.T) {
	e := newEnv(t, false)
	got := make(chan *http.Request, 1)
	_, srv := limitedActivator(t, e, func(_ http.ResponseWriter, r *http.Request) { got <- r }, func(*Activator) {})

	for _, c := range []struct{ prior, want string }{
		{"203.0.113.7", "203.0.113.7, 127.0.0.1"},
		{"", "127.0.0.1"},
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/p?a=1;b=2&c=%zz", nil)
		req.Host = prevHost
		if c.prior != "" {
			req.Header.Set("X-Forwarded-For", c.prior)
		}
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", prevHost)
		req.Header.Set("Forwarded", "proto=https")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		r := <-got
		for name, want := range map[string]string{
			"X-Forwarded-For": c.want, "X-Forwarded-Proto": "https",
			"X-Forwarded-Host": prevHost, "Forwarded": "proto=https",
		} {
			if v := r.Header.Get(name); v != want {
				t.Errorf("%s: %q, want %q", name, v, want)
			}
		}
		if r.Host != prevHost || r.URL.RawQuery != "a=1;b=2&c=%zz" {
			t.Errorf("host %q, query %q", r.Host, r.URL.RawQuery)
		}
	}
}
