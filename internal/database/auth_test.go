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

func TestAuthSessionDualPoolIsolationProtectsRememberSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "auth-dual-pool.db"))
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

	// 1. Fill permanent remember=1 pool to exact cap (128).
	permTokens := make([]string, 0, maxSessionsPerUser)
	for i := range maxSessionsPerUser {
		tok, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, true, fmt.Sprintf("PermUA/%d", i))
		if err != nil {
			t.Fatalf("create remember=1 session %d: %v", i, err)
		}
		permTokens = append(permTokens, tok)
	}

	// 2. Creating a single remember=0 session when 128 remember=1 sessions exist must NOT self-evict!
	firstEph, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, false, "EphUA/first")
	if err != nil {
		t.Fatalf("create first remember=0 session: %v", err)
	}
	if _, valid, err := store.ValidateSession(ctx, firstEph); err != nil || !valid {
		t.Fatalf("first remember=0 session was self-evicted with 128 remember=1 sessions present: valid=%v err=%v", valid, err)
	}

	// 3. Flood 70 more remember=0 sessions (total 71 ephemeral): cap is 64, oldest 7 evicted,
	//    newest 64 valid, and ALL 128 remember=1 sessions remain 100% intact.
	ephTokens := []string{firstEph}
	for i := range 70 {
		tok, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, false, fmt.Sprintf("EphUA/%d", i))
		if err != nil {
			t.Fatalf("create remember=0 session %d: %v", i, err)
		}
		ephTokens = append(ephTokens, tok)
	}

	var permCount, ephCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id=? AND remember=1`, alice.ID).Scan(&permCount); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id=? AND remember=0`, alice.ID).Scan(&ephCount); err != nil {
		t.Fatal(err)
	}
	if permCount != maxSessionsPerUser || ephCount != maxEphemeralSessionsPerUser {
		t.Fatalf("pool counts = (remember=1: %d, remember=0: %d), want (%d, %d)",
			permCount, ephCount, maxSessionsPerUser, maxEphemeralSessionsPerUser)
	}
	for i, tok := range permTokens {
		if _, valid, err := store.ValidateSession(ctx, tok); err != nil || !valid {
			t.Fatalf("remember=1 session %d was evicted by remember=0 flood: valid=%v err=%v", i, valid, err)
		}
	}
	evictedEph := len(ephTokens) - maxEphemeralSessionsPerUser
	for i := range evictedEph {
		if _, valid, err := store.ValidateSession(ctx, ephTokens[i]); err != nil || valid {
			t.Fatalf("oldest remember=0 session %d should be evicted: valid=%v err=%v", i, valid, err)
		}
	}
	for i := evictedEph; i < len(ephTokens); i++ {
		if _, valid, err := store.ValidateSession(ctx, ephTokens[i]); err != nil || !valid {
			t.Fatalf("recent remember=0 session %d should remain valid: valid=%v err=%v", i, valid, err)
		}
	}

	// 4. Adding 2 more remember=1 sessions trims only remember=1 back to 128 without affecting remember=0.
	for i := range 2 {
		if _, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, true, fmt.Sprintf("PermExtra/%d", i)); err != nil {
			t.Fatalf("create extra remember=1 session %d: %v", i, err)
		}
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id=? AND remember=1`, alice.ID).Scan(&permCount); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id=? AND remember=0`, alice.ID).Scan(&ephCount); err != nil {
		t.Fatal(err)
	}
	if permCount != maxSessionsPerUser || ephCount != maxEphemeralSessionsPerUser {
		t.Fatalf("after extra remember=1 pool counts = (%d, %d), want (%d, %d)",
			permCount, ephCount, maxSessionsPerUser, maxEphemeralSessionsPerUser)
	}
}
