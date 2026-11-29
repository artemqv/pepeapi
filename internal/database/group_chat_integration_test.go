package database

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCreateGroupChat(t *testing.T) {
	pool := newIntegrationPool(t)
	repo := NewRepository(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	users := make(map[string]int)
	for _, name := range []string{"owner", "second", "third"} {
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO users (username) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		users[name] = id
	}
	tests := []struct {
		name, title  string
		usernames    []string
		invalidOwner bool
		wantErr      error
		wantMembers  int
	}{
		{name: "named group with two members", title: "  Команда  ", usernames: []string{"second", "third"}, wantMembers: 3},
		{name: "owner-only group", title: "Личная рабочая группа", wantMembers: 1},
		{name: "duplicates and creator are skipped", title: "Повторы", usernames: []string{"owner", "second", " second ", "owner", "third", "third"}, wantMembers: 3},
		{name: "empty title", wantErr: ErrEmptyChatTitle},
		{name: "whitespace title", title: " \t\n ", wantErr: ErrEmptyChatTitle},
		{name: "unknown user rolls back partial inserts", title: "Не создавать", usernames: []string{"second", "missing"}, wantErr: pgx.ErrNoRows},
		{name: "missing owner rolls back partial inserts", title: "Без владельца", usernames: []string{"second"}, invalidOwner: true},
	}
	countRows := func(t *testing.T) (int, int) {
		t.Helper()
		var chats, members int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM chats), (SELECT count(*) FROM chat_members)`).Scan(&chats, &members); err != nil {
			t.Fatal(err)
		}
		return chats, members
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			beforeChats, beforeMembers := countRows(t)
			ownerID := users["owner"]
			if tc.invalidOwner {
				ownerID = 999999
			}
			chat, err := repo.CreateGroupChat(ctx, ownerID, tc.title, tc.usernames)
			if tc.wantErr != nil || tc.invalidOwner {
				if err == nil {
					t.Fatal("expected error")
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %v, want %v", err, tc.wantErr)
				}
				if chat.ID != 0 || chat.Title != nil {
					t.Errorf("error returned chat %+v", chat)
				}
				afterChats, afterMembers := countRows(t)
				if afterChats != beforeChats || afterMembers != beforeMembers {
					t.Fatalf("failed operation left rows: chats %d->%d, members %d->%d", beforeChats, afterChats, beforeMembers, afterMembers)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if chat.ID <= 0 || chat.Title == nil {
				t.Fatalf("incomplete returned chat: %+v", chat)
			}
			wantTitle := tc.title
			if tc.name == "named group with two members" {
				wantTitle = "Команда"
			}
			if *chat.Title != wantTitle {
				t.Errorf("title=%q, want %q", *chat.Title, wantTitle)
			}
			afterChats, afterMembers := countRows(t)
			if afterChats != beforeChats+1 || afterMembers != beforeMembers+tc.wantMembers {
				t.Fatalf("unexpected created row counts: %d chats, %d members", afterChats-beforeChats, afterMembers-beforeMembers)
			}
			rows, err := pool.Query(ctx, `SELECT user_id, role FROM chat_members WHERE chat_id=$1`, chat.ID)
			if err != nil {
				t.Fatal(err)
			}
			roles := make(map[int]string)
			for rows.Next() {
				var id int
				var role string
				if err := rows.Scan(&id, &role); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				roles[id] = role
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				t.Fatal(err)
			}
			if roles[ownerID] != "owner" {
				t.Fatalf("creator role=%q", roles[ownerID])
			}
			for id, role := range roles {
				if id != ownerID && role != "member" {
					t.Errorf("participant %d role=%q", id, role)
				}
				listed, err := repo.GetChatsByUserID(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, item := range listed {
					if item.ID == chat.ID {
						found = true
						if item.Title == nil || *item.Title != wantTitle {
							t.Errorf("listed title=%v, want %q", item.Title, wantTitle)
						}
					}
				}
				if !found {
					t.Errorf("participant %d cannot see created group", id)
				}
			}
		})
	}
	t.Run("direct chat has nullable title", func(t *testing.T) {
		direct, err := repo.GetOrCreateDirectChat(ctx, users["owner"], users["second"])
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []int{users["owner"], users["second"]} {
			listed, err := repo.GetChatsByUserID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, chat := range listed {
				if chat.ID != direct.ID {
					continue
				}
				found = true
				if chat.Title != nil {
					t.Errorf("direct title must be nil, got %q", *chat.Title)
				}
				encoded, err := json.Marshal(chat)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &fields); err != nil {
					t.Fatal(err)
				}
				if _, ok := fields["title"]; ok {
					t.Errorf("nil title must be omitted: %s", encoded)
				}
			}
			if !found {
				t.Error("direct chat missing from list")
			}
		}
	})
}
