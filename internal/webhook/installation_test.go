package webhook_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nisagwn/paas/internal/store"
	"github.com/nisagwn/paas/internal/testdb"
	"github.com/nisagwn/paas/internal/webhook"
)

const secret = "s3cret"

type harness struct {
	t      *testing.T
	st     *store.Store
	h      http.Handler
	passed []string // events handed to Next
}

func newHarness(t *testing.T) *harness {
	hs := &harness{t: t, st: testdb.Open(t)}
	hs.h = &webhook.Installations{Secret: secret, Store: hs.st,
		Next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hs.passed = append(hs.passed, r.Header.Get("X-GitHub-Event"))
			w.WriteHeader(http.StatusTeapot)
		})}
	return hs
}

func (hs *harness) deliver(event, body string) *httptest.ResponseRecorder {
	return hs.deliverSigned(event, body, webhook.Sign(secret, []byte(body)))
}

func (hs *harness) deliverSigned(event, body, sig string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", sig)
	rec := httptest.NewRecorder()
	hs.h.ServeHTTP(rec, req)
	return rec
}

func (hs *harness) expect(rec *httptest.ResponseRecorder, code int) {
	hs.t.Helper()
	if rec.Code != code {
		hs.t.Fatalf("status %d, want %d: %s", rec.Code, code, rec.Body)
	}
}

func (hs *harness) installationFor(repo string) (int64, error) {
	return hs.st.InstallationForRepo(context.Background(), repo)
}

const installation = `"installation": {"id": 42, "account": {"login": "acme", "type": "Organization"}, "suspended_at": null}`

func TestInstallationEvents(t *testing.T) {
	hs := newHarness(t)
	ctx := context.Background()

	// created: the installation and the repositories granted at install time.
	hs.expect(hs.deliver("installation", `{"action": "created", `+installation+`,
		"repositories": [{"id": 1, "full_name": "acme/web", "private": false},
		                 {"id": 2, "full_name": "acme/api", "private": true}]}`), http.StatusOK)
	in, err := hs.st.GetInstallation(ctx, 42)
	if err != nil || in.AccountLogin != "acme" || in.AccountType != "Organization" || in.Suspended {
		t.Fatalf("installation = %+v, %v", in, err)
	}
	if id, err := hs.installationFor("acme/api"); err != nil || id != 42 {
		t.Fatalf("acme/api: %d, %v", id, err)
	}

	// A team claims it (setup URL); no event may drop the claim.
	team, err := hs.st.CreateTeam(ctx, "web", "Web", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := hs.st.ClaimInstallation(ctx, 42, team.ID); err != nil {
		t.Fatal(err)
	}

	// installation_repositories: added / removed.
	hs.expect(hs.deliver("installation_repositories", `{"action": "added", `+installation+`,
		"repository_selection": "selected",
		"repositories_added": [{"id": 3, "full_name": "acme/docs", "private": false}],
		"repositories_removed": []}`), http.StatusOK)
	hs.expect(hs.deliver("installation_repositories", `{"action": "removed", `+installation+`,
		"repository_selection": "selected", "repositories_added": [],
		"repositories_removed": [{"id": 1, "full_name": "acme/web"}]}`), http.StatusOK)
	repos, err := hs.st.ImportableRepos(ctx, []int64{team.ID})
	if err != nil || len(repos) != 2 || repos[0].FullName != "acme/api" || repos[1].FullName != "acme/docs" {
		t.Fatalf("repos = %+v, %v", repos, err)
	}

	// suspend / unsuspend: a suspended installation grants nothing.
	suspended := strings.Replace(installation, `"suspended_at": null`, `"suspended_at": "2026-10-04T10:00:00Z"`, 1)
	hs.expect(hs.deliver("installation", `{"action": "suspend", `+suspended+`}`), http.StatusOK)
	if _, err := hs.installationFor("acme/api"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("suspended: %v, want ErrNotFound", err)
	}
	hs.expect(hs.deliver("installation", `{"action": "unsuspend", `+installation+`}`), http.StatusOK)
	if id, err := hs.installationFor("acme/api"); err != nil || id != 42 {
		t.Fatalf("unsuspended: %d, %v", id, err)
	}

	// new_permissions_accepted refreshes the account; the claim stays.
	renamed := strings.Replace(installation, `"login": "acme"`, `"login": "acme-inc"`, 1)
	hs.expect(hs.deliver("installation", `{"action": "new_permissions_accepted", `+renamed+`}`), http.StatusOK)
	if in, _ := hs.st.GetInstallation(ctx, 42); in.AccountLogin != "acme-inc" || in.TeamID == nil || *in.TeamID != team.ID {
		t.Fatalf("after new_permissions_accepted: %+v", in)
	}

	// deleted: installation and repositories are gone.
	hs.expect(hs.deliver("installation", `{"action": "deleted", `+installation+`}`), http.StatusOK)
	if _, err := hs.st.GetInstallation(ctx, 42); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}
	if _, err := hs.installationFor("acme/api"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("repo of a deleted installation: %v", err)
	}
	if len(hs.passed) != 0 {
		t.Fatalf("installation events reached the API: %v", hs.passed)
	}
}

// Deliveries can be missed or reordered; events that carry the installation
// recreate it.
func TestInstallationEventsRepairMissedCreate(t *testing.T) {
	hs := newHarness(t)
	hs.expect(hs.deliver("installation_repositories", `{"action": "added", `+installation+`,
		"repositories_added": [{"id": 3, "full_name": "acme/docs"}]}`), http.StatusOK)
	if id, err := hs.installationFor("acme/docs"); err != nil || id != 42 {
		t.Fatalf("added before created: %d, %v", id, err)
	}
	other := `"installation": {"id": 7, "account": {"login": "nisa", "type": "User"}, "suspended_at": "2026-10-04T10:00:00Z"}`
	hs.expect(hs.deliver("installation", `{"action": "suspend", `+other+`}`), http.StatusOK)
	if in, err := hs.st.GetInstallation(context.Background(), 7); err != nil || !in.Suspended || in.AccountType != "User" {
		t.Fatalf("suspend of an unknown installation: %+v, %v", in, err)
	}
}

func TestInstallationEventsRejectedOrIgnored(t *testing.T) {
	hs := newHarness(t)
	body := `{"action": "created", ` + installation + `, "repositories": []}`

	hs.expect(hs.deliverSigned("installation", body, webhook.Sign("wrong", []byte(body))), http.StatusUnauthorized)
	hs.expect(hs.deliverSigned("installation", body, ""), http.StatusUnauthorized)
	if _, err := hs.st.GetInstallation(context.Background(), 42); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unsigned delivery applied: %v", err)
	}

	hs.expect(hs.deliver("installation", `{"action": "created"}`), http.StatusBadRequest)
	hs.expect(hs.deliver("installation", `not json`), http.StatusBadRequest)
	hs.expect(hs.deliver("installation", `{"action": "renamed", `+installation+`}`), http.StatusAccepted)
	enterprise := strings.Replace(installation, `"Organization"`, `"Enterprise"`, 1)
	hs.expect(hs.deliver("installation", `{"action": "created", `+enterprise+`}`), http.StatusAccepted)

	// Everything else goes to the API untouched.
	hs.expect(hs.deliver("push", `{}`), http.StatusTeapot)
	hs.expect(hs.deliver("ping", `{}`), http.StatusTeapot)
	hs.expect(hs.deliver("pull_request", `{}`), http.StatusTeapot)
	req := httptest.NewRequest(http.MethodGet, "/webhooks/github", nil)
	req.Header.Set("X-GitHub-Event", "installation")
	rec := httptest.NewRecorder()
	hs.h.ServeHTTP(rec, req)
	hs.expect(rec, http.StatusTeapot)
	if strings.Join(hs.passed, ",") != "push,ping,pull_request,installation" {
		t.Fatalf("passed through: %v", hs.passed)
	}
}

// countingBody fails the test's expectation when a refused body is read.
type countingBody struct{ reads int }

func (b *countingBody) Read([]byte) (int, error) { b.reads++; return 0, errors.New("read") }

func TestInstallationSignatureCheckedBeforeBody(t *testing.T) {
	h := &webhook.Installations{Secret: secret}
	good := webhook.Sign(secret, []byte("x"))
	for _, sig := range []string{"", "sha256=", "sha256=abc", "sha1=" + good[7:], good + "00", good[:len(good)-1] + "g"} {
		body := &countingBody{}
		req := httptest.NewRequest(http.MethodPost, "/webhooks/github", body)
		req.Header.Set("X-GitHub-Event", "installation")
		req.Header.Set("X-Hub-Signature-256", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || body.reads != 0 {
			t.Errorf("signature %q: %d after %d reads", sig, rec.Code, body.reads)
		}
	}
}

// Senders with a made-up signature hold at most four places, and only
// until the read deadline.
func TestInstallationSlowDeliveriesBounded(t *testing.T) {
	h := &webhook.Installations{Secret: secret, ReadTimeout: 600 * time.Millisecond, SlotWait: 50 * time.Millisecond}
	srv := httptest.NewServer(h)
	defer srv.Close()
	sig := webhook.Sign("wrong", nil)
	var conns []net.Conn
	for range 4 {
		c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "POST /webhooks/github HTTP/1.1\r\nHost: x\r\nX-GitHub-Event: installation\r\n"+
			"X-Hub-Signature-256: %s\r\nContent-Length: 1000\r\n\r\n{", sig)
		conns = append(conns, c)
	}
	time.Sleep(150 * time.Millisecond)
	post := func() *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader("{}"))
		req.Header.Set("X-GitHub-Event", "installation")
		req.Header.Set("X-Hub-Signature-256", sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := post(); resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("fifth delivery: %d", resp.StatusCode)
	}
	for _, c := range conns {
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil || resp.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("slow delivery: %v %v", resp, err)
		}
	}
	if resp := post(); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after the slow ones: %d", resp.StatusCode)
	}
}
