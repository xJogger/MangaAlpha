package database

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestAuthSessionPerUserCapPrunesOldestTo128(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "auth-sessions-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "owner", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	alice, err := store.CreateUser(ctx, CreateUserInput{
		Username:     "alice",
		Password:     "AlicePass123!",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(ctx, CreateUserInput{
		Username:     "bob",
		Password:     "BobPass123!",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, aliceHash, ok, err := store.VerifyUserPasswordWithHash(ctx, "alice", "AlicePass123!")
	if err != nil || !ok {
		t.Fatalf("VerifyUserPasswordWithHash(alice) = (%v, %v)", ok, err)
	}

	// Create 3 sessions for bob to ensure pruning is strictly isolated per user_id.
	bobTokens := make([]string, 0, 3)
	for i := range 3 {
		tok, _, err := store.CreateSessionForUser(ctx, bob.ID, bob.Username, true, fmt.Sprintf("BobUA/%d", i))
		if err != nil {
			t.Fatalf("create bob session %d: %v", i, err)
		}
		bobTokens = append(bobTokens, tok)
	}

	// Create 135 sessions for alice (mixing expectedPasswordHash and direct calls).
	const totalCreated = 135
	aliceTokens := make([]string, 0, totalCreated)
	for i := range totalCreated {
		hashArg := ""
		if i%2 == 0 {
			hashArg = aliceHash
		}
		tok, _, err := store.CreateSessionForUserIfPasswordHash(ctx, alice.ID, alice.Username, hashArg, true, fmt.Sprintf("AliceUA/%d", i))
		if err != nil {
			t.Fatalf("create alice session %d: %v", i, err)
		}
		aliceTokens = append(aliceTokens, tok)
	}

	// Alice must be capped at exactly 128 sessions.
	aliceList, err := store.ListSessionsForUser(ctx, alice.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceList) != maxSessionsPerUser {
		t.Fatalf("alice sessions count = %d, want %d", len(aliceList), maxSessionsPerUser)
	}
	var rawAliceCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id=?`, alice.ID).Scan(&rawAliceCount); err != nil {
		t.Fatal(err)
	}
	if rawAliceCount != maxSessionsPerUser {
		t.Fatalf("raw DB alice auth_sessions count = %d, want %d", rawAliceCount, maxSessionsPerUser)
	}

	// Oldest 7 sessions (0..6) must have been evicted; newest 128 sessions (7..134) must remain valid.
	evictedCount := totalCreated - maxSessionsPerUser
	for i := range evictedCount {
		if _, valid, err := store.ValidateSession(ctx, aliceTokens[i]); err != nil || valid {
			t.Fatalf("expected oldest alice session %d to be evicted, valid=%v err=%v", i, valid, err)
		}
	}
	for i := evictedCount; i < totalCreated; i++ {
		if _, valid, err := store.ValidateSession(ctx, aliceTokens[i]); err != nil || !valid {
			t.Fatalf("expected recent alice session %d to remain valid, valid=%v err=%v", i, valid, err)
		}
	}

	// Bob's sessions must be completely unaffected.
	bobList, err := store.ListSessionsForUser(ctx, bob.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(bobList) != len(bobTokens) {
		t.Fatalf("bob sessions count = %d, want %d", len(bobList), len(bobTokens))
	}
	for i, tok := range bobTokens {
		if _, valid, err := store.ValidateSession(ctx, tok); err != nil || !valid {
			t.Fatalf("bob session %d was unexpectedly invalidated: valid=%v err=%v", i, valid, err)
		}
	}

	// Active older session with a newer last_seen_at survives pruning over less recently seen ones.
	promotedToken := aliceTokens[evictedCount]
	futureSeen := time.Now().UTC().Add(1 * time.Hour).Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE auth_sessions SET last_seen_at=? WHERE token_hash=?`,
		futureSeen, sha256Hex(promotedToken),
	); err != nil {
		t.Fatal(err)
	}
	extraToken, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, true, "AliceUA/extra")
	if err != nil {
		t.Fatal(err)
	}
	if _, valid, err := store.ValidateSession(ctx, promotedToken); err != nil || !valid {
		t.Fatalf("promoted active session should survive pruning: valid=%v err=%v", valid, err)
	}
	if _, valid, err := store.ValidateSession(ctx, extraToken); err != nil || !valid {
		t.Fatalf("newly created extra session should be valid: valid=%v err=%v", valid, err)
	}
	if _, valid, err := store.ValidateSession(ctx, aliceTokens[evictedCount+1]); err != nil || valid {
		t.Fatalf("next-oldest inactive session should be pruned: valid=%v err=%v", valid, err)
	}
}
