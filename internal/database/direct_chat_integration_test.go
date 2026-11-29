package database

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGetOrCreateDirectChatConcurrent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool := newIntegrationPool(t)

	var firstUser, secondUser int
	err := pool.QueryRow(ctx, "INSERT INTO users (username) VALUES ('first') RETURNING id").Scan(&firstUser)
	if err != nil {
		t.Fatalf("create first user: %v", err)
	}
	err = pool.QueryRow(ctx, "INSERT INTO users (username) VALUES ('second') RETURNING id").Scan(&secondUser)
	if err != nil {
		t.Fatalf("create second user: %v", err)
	}

	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock transaction: %v", err)
	}
	defer gate.Rollback(ctx)
	// Hold both requests at INSERT INTO chats, after each has missed the initial SELECT.
	if _, err := gate.Exec(ctx, "LOCK TABLE chats IN SHARE MODE"); err != nil {
		t.Fatalf("lock chats: %v", err)
	}

	type result struct {
		chat Chat
		err  error
	}
	results := make(chan result, 2)
	repo := NewRepository(pool)
	for _, pair := range [][2]int{{firstUser, secondUser}, {secondUser, firstUser}} {
		go func() {
			chat, err := repo.GetOrCreateDirectChat(ctx, pair[0], pair[1])
			results <- result{chat, err}
		}()
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		err := pool.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_locks
			WHERE locktype = 'relation'
			  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
			  AND relation = 'chats'::regclass
			  AND mode = 'RowExclusiveLock'
			  AND NOT granted
		`).Scan(&waiting)
		if err != nil {
			t.Fatalf("observe concurrent inserts: %v", err)
		}
		if waiting == 2 {
			break
		}
		select {
		case res := <-results:
			t.Fatalf("request finished before both inserts reached the lock: chat %d, error %v", res.chat.ID, res.err)
		case <-ctx.Done():
			t.Fatalf("both inserts did not reach the lock: %v", ctx.Err())
		case <-ticker.C:
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("release chats lock: %v", err)
	}

	var chatID int
	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			if res.err != nil {
				t.Fatalf("open direct chat: %v", res.err)
			}
			if res.chat.ID <= 0 || (i == 1 && res.chat.ID != chatID) {
				t.Fatalf("expected both requests to return the same positive chat ID, got %d and %d", chatID, res.chat.ID)
			}
			chatID = res.chat.ID
		case <-ctx.Done():
			t.Fatalf("wait for chat requests: %v", ctx.Err())
		}
	}

	var chats, pairs, members int
	err = pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM chats),
		       (SELECT count(*) FROM direct_chats WHERE chat_id = $1 AND user_low_id = $2 AND user_high_id = $3),
		       (SELECT count(*) FROM chat_members WHERE chat_id = $1 AND user_id IN ($2, $3))
	`, chatID, firstUser, secondUser).Scan(&chats, &pairs, &members)
	if err != nil {
		t.Fatalf("read committed chat data: %v", err)
	}
	if chats != 1 || pairs != 1 || members != 2 {
		t.Errorf("found %d chats, %d matching pairs and %d participants, want 1, 1 and 2", chats, pairs, members)
	}

	var thirdUser int
	if err := pool.QueryRow(ctx, "INSERT INTO users (username) VALUES ('third') RETURNING id").Scan(&thirdUser); err != nil {
		t.Fatalf("create third user: %v", err)
	}
	if err := repo.AddChatMember(ctx, chatID, thirdUser, firstUser); !errors.Is(err, ErrChatMembersNotEditable) {
		t.Fatalf("add third user to direct chat: got %v, want ErrChatMembersNotEditable", err)
	}
	isMember, err := repo.IsChatMember(ctx, chatID, thirdUser)
	if err != nil || isMember {
		t.Fatalf("third user membership: got %t, %v, want false, nil", isMember, err)
	}
	groupChat, err := repo.CreateChat(ctx, firstUser)
	if err != nil {
		t.Fatalf("create regular chat: %v", err)
	}

	for _, tc := range []struct {
		userID       int
		peerUsername string
	}{
		{firstUser, "second"},
		{secondUser, "first"},
	} {
		listed, err := repo.GetChatsByUserID(ctx, tc.userID)
		if err != nil {
			t.Fatalf("list chats for user %d: %v", tc.userID, err)
		}
		foundDirect := false
		for _, chat := range listed {
			if chat.ID == chatID {
				foundDirect = true
				if chat.PeerUsername != tc.peerUsername {
					t.Errorf("peer username for user %d = %q, want %q", tc.userID, chat.PeerUsername, tc.peerUsername)
				}
			} else if chat.PeerUsername != "" {
				t.Errorf("group chat %d has peer username %q", chat.ID, chat.PeerUsername)
			}
		}
		if !foundDirect {
			t.Errorf("direct chat missing for user %d", tc.userID)
		}
	}

	var role string
	if err := pool.QueryRow(ctx, `
		SELECT role FROM chat_members WHERE chat_id = $1 AND user_id = $2
	`, groupChat.ID, firstUser).Scan(&role); err != nil {
		t.Fatalf("read regular chat creator's role: %v", err)
	}
	if role != "owner" {
		t.Fatalf("regular chat creator's role = %q, want owner", role)
	}
	if err := repo.AddChatMember(ctx, groupChat.ID, thirdUser, firstUser); err != nil {
		t.Fatalf("add user to regular chat: %v", err)
	}
	isMember, err = repo.IsChatMember(ctx, groupChat.ID, thirdUser)
	if err != nil || !isMember {
		t.Fatalf("regular chat membership: got %t, %v, want true, nil", isMember, err)
	}

	t.Run("group membership permissions", func(t *testing.T) {
		// Owning a different group must not grant access to this one.
		if _, err := repo.CreateChat(ctx, secondUser); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name    string
			actorID int
		}{
			{"ordinary member", thirdUser},
			{"owner of another group", secondUser},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := repo.AddChatMember(ctx, groupChat.ID, secondUser, tc.actorID)
				if !errors.Is(err, ErrChatMembersNotEditable) {
					t.Fatalf("got %v, want ErrChatMembersNotEditable", err)
				}
				member, err := repo.IsChatMember(ctx, groupChat.ID, secondUser)
				if err != nil || member {
					t.Fatalf("rejected addition changed membership: %t, %v", member, err)
				}
			})
		}
		if err := repo.AddChatMember(ctx, groupChat.ID, secondUser, firstUser); err != nil {
			t.Fatal(err)
		}
		var addedRole string
		if err := pool.QueryRow(ctx, `SELECT role FROM chat_members WHERE chat_id=$1 AND user_id=$2`, groupChat.ID, secondUser).Scan(&addedRole); err != nil {
			t.Fatal(err)
		}
		if addedRole != "member" {
			t.Fatalf("new participant role=%q, want member", addedRole)
		}
		if err := repo.AddChatMember(ctx, groupChat.ID, secondUser, firstUser); err == nil {
			t.Fatal("duplicate addition must fail")
		}
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM chat_members WHERE chat_id=$1 AND user_id=$2`, groupChat.ID, secondUser).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("duplicate membership count=%d, want 1", count)
		}
	})

	t.Run("mark messages read", func(t *testing.T) {
		older, err := repo.CreateMessage(ctx, chatID, secondUser, "older")
		if err != nil {
			t.Fatal(err)
		}
		newer, err := repo.CreateMessage(ctx, chatID, secondUser, "newer")
		if err != nil {
			t.Fatal(err)
		}
		foreign, err := repo.CreateMessage(ctx, groupChat.ID, firstUser, "other chat")
		if err != nil {
			t.Fatal(err)
		}
		checkRead := func(userID, want int) {
			t.Helper()
			var got int
			if err := pool.QueryRow(ctx, `SELECT last_read_message_id FROM chat_members WHERE chat_id=$1 AND user_id=$2`, chatID, userID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("user %d read boundary = %d, want %d", userID, got, want)
			}
		}

		checkUnread := func(userID, want int) {
			t.Helper()
			listed, err := repo.GetChatsByUserID(ctx, userID)
			if err != nil {
				t.Fatal(err)
			}
			for _, chat := range listed {
				if chat.ID == chatID {
					if chat.UnreadCount != want {
						t.Fatalf("user %d unread = %d, want %d", userID, chat.UnreadCount, want)
					}
					return
				}
			}
			t.Fatalf("chat %d missing", chatID)
		}
		checkUnread(firstUser, 2)
		checkUnread(secondUser, 0)
		if err := repo.MarkChatRead(ctx, chatID, firstUser, older.ID); err != nil {
			t.Fatal(err)
		}
		checkUnread(firstUser, 1)

		for _, id := range []int{older.ID, newer.ID, newer.ID, older.ID} {
			if err := repo.MarkChatRead(ctx, chatID, firstUser, id); err != nil {
				t.Fatalf("mark read through %d: %v", id, err)
			}
		}
		checkRead(firstUser, newer.ID)
		checkRead(secondUser, 0)
		checkUnread(firstUser, 0)
		for _, tc := range []struct {
			name                      string
			chatID, userID, messageID int
		}{
			{"non-member", chatID, thirdUser, newer.ID},
			{"other chat message", chatID, firstUser, foreign.ID},
			{"missing message", chatID, firstUser, foreign.ID + 1000},
			{"missing chat", groupChat.ID + 1000, firstUser, newer.ID},
			{"zero message", chatID, firstUser, 0},
			{"negative message", chatID, firstUser, -1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := repo.MarkChatRead(ctx, tc.chatID, tc.userID, tc.messageID); !errors.Is(err, ErrChatReadNotAllowed) {
					t.Fatalf("got %v, want ErrChatReadNotAllowed", err)
				}
				checkRead(firstUser, newer.ID)
			})
		}
		// Both requests start together and update the same participant's row.
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, id := range []int{older.ID, newer.ID} {
			go func() {
				<-start
				results <- repo.MarkChatRead(ctx, chatID, secondUser, id)
			}()
		}
		close(start)
		for range 2 {
			select {
			case err := <-results:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		checkRead(secondUser, newer.ID)
		checkRead(firstUser, newer.ID)
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if err := repo.MarkChatRead(canceledCtx, chatID, firstUser, newer.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled context: got %v, want context.Canceled", err)
		}
	})

}
