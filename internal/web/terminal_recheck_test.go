package web_test

import (
	"context"
	"testing"
	"time"

	"github.com/nisagwn/paas/internal/store"
	"github.com/nisagwn/paas/internal/terminal"
	"github.com/nisagwn/paas/internal/wsock"
)

// An open shell ends soon after its user is suspended, demoted or removed.
func TestTerminalAccessRevoked(t *testing.T) {
	for name, revoke := range map[string]func(ctx context.Context, st *store.Store, team, user int64) error{
		"suspended": func(ctx context.Context, st *store.Store, _, user int64) error {
			return st.SuspendUser(ctx, user, "test")
		},
		"viewer now": func(ctx context.Context, st *store.Store, team, user int64) error {
			return st.SetMember(ctx, team, user, store.RoleViewer)
		},
		"removed": func(ctx context.Context, st *store.Store, team, user int64) error {
			return st.RemoveMember(ctx, team, user)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ts := setupTerminal(t, true)
			ts.srv.Terminal.Config.RecheckEvery = 20 * time.Millisecond
			ctx := context.Background()
			erin, _ := ts.st.UpsertUser(ctx, 9, "erin", "", "")
			if err := ts.st.SetMember(ctx, ts.app.TeamID, erin.ID, store.RoleMember); err != nil {
				t.Fatal(err)
			}
			u := ts.as(erin.ID)
			path := termPath(ts.ready.ID)
			csrf := u.csrf(path)
			c, _, err := ts.dial(u, path, "self")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			sendAuth(c, csrf)
			if m := readJSON(t, c); m["type"] != "ready" {
				t.Fatalf("ready: %v", m)
			}
			// Several checks pass while nothing changed.
			time.Sleep(300 * time.Millisecond)
			c.WriteMessage(wsock.BinaryMessage, []byte("id"))
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if op, data, err := c.ReadMessage(); err != nil || op != wsock.BinaryMessage || string(data) != "echo:id" {
				t.Fatalf("still a member: %d %q %v", op, data, err)
			}
			if err := revoke(ctx, ts.st, ts.app.TeamID, erin.ID); err != nil {
				t.Fatal(err)
			}
			if m := readJSON(t, c); m["type"] != "closed" || m["reason"] != terminal.ReasonRevoked {
				t.Fatalf("after: %v", m)
			}
			expectCloseCode(t, c, terminal.CodeRevoked)
		})
	}
}
