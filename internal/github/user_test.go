package github

import (
	"context"
	"testing"
)

func TestAuthenticatedUser_MemoizedAcrossCalls(t *testing.T) {
	srv := newFakeServer(t)
	srv.SetHandler(fakeUserHandler(ghUser{ID: 7, Login: "octocat"}))
	c := newTestClient(t, srv)

	first, err := c.authenticatedUser(context.Background())
	if err != nil {
		t.Fatalf("authenticatedUser() unexpected error: %v", err)
	}
	second, err := c.authenticatedUser(context.Background())
	if err != nil {
		t.Fatalf("authenticatedUser() unexpected error: %v", err)
	}

	if first != second {
		t.Fatalf("authenticatedUser() = %+v then %+v, want identical", first, second)
	}
	if first.ID != 7 || first.Login != "octocat" {
		t.Fatalf("authenticatedUser() = %+v, want {ID:7 Login:octocat}", first)
	}
	if got := srv.RequestCount(); got != 1 {
		t.Fatalf("fake server received %d requests, want 1", got)
	}
}
