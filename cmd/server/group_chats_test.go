package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"my-api/internal/database"
)

type groupChatRepoStub struct {
	chatMessagesRepoStub
	create func(context.Context, int, string, []string) (database.Chat, error)
}

func (r *groupChatRepoStub) CreateGroupChat(ctx context.Context, ownerID int, title string, usernames []string) (database.Chat, error) {
	return r.create(ctx, ownerID, title, usernames)
}

func TestCreateGroupChatHandler(t *testing.T) {
	tests := []struct {
		name, body            string
		noSession             bool
		repoErr               error
		wantStatus, wantCalls int
	}{
		{name: "success uses session owner and trimmed title", body: `{"title":"  Команда  ","member_usernames":["petya","masha"],"ownerID":999,"owner_id":999}`, wantStatus: 201, wantCalls: 1},
		{name: "no session", body: `{"title":"Команда"}`, noSession: true, wantStatus: 401},
		{name: "empty body", wantStatus: 400},
		{name: "malformed JSON", body: `{"title":`, wantStatus: 400},
		{name: "null body", body: `null`, wantStatus: 400},
		{name: "missing title", body: `{}`, wantStatus: 400},
		{name: "null title", body: `{"title":null}`, wantStatus: 400},
		{name: "empty title", body: `{"title":""}`, wantStatus: 400},
		{name: "whitespace title", body: `{"title":"  \t "}`, wantStatus: 400},
		{name: "invalid participant list", body: `{"title":"Команда","member_usernames":"petya"}`, wantStatus: 400},
		{name: "second JSON object", body: `{"title":"Команда"} {}`, wantStatus: 400},
		{name: "trailing garbage", body: `{"title":"Команда"} junk`, wantStatus: 400},
		{name: "oversized request", body: `{"title":"` + strings.Repeat("x", 64*1024) + `"}`, wantStatus: 400},
		{name: "repository rejects title", body: `{"title":"Команда","member_usernames":["petya","masha"]}`, repoErr: database.ErrEmptyChatTitle, wantStatus: 400, wantCalls: 1},
		{name: "unknown participant", body: `{"title":"Команда","member_usernames":["petya","masha"]}`, repoErr: fmt.Errorf("lookup participant: %w", pgx.ErrNoRows), wantStatus: 404, wantCalls: 1},
		{name: "database failure", body: `{"title":"Команда","member_usernames":["petya","masha"]}`, repoErr: errors.New("private database details"), wantStatus: 500, wantCalls: 1},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			title := "Команда"
			repo := &groupChatRepoStub{create: func(gotCtx context.Context, ownerID int, gotTitle string, usernames []string) (database.Chat, error) {
				calls++
				if ownerID != 42 || gotTitle != title || !reflect.DeepEqual(usernames, []string{"petya", "masha"}) {
					t.Errorf("unexpected arguments: owner %d, title %q, usernames %v", ownerID, gotTitle, usernames)
				}
				if gotCtx.Done() != ctx.Done() {
					t.Error("request context was not propagated")
				}
				return database.Chat{ID: 7, Title: &title}, tc.repoErr
			}}
			mux := http.NewServeMux()
			mux.Handle("POST /chats/group", requireSession(repo, logger, CreateGroupChatHandler(repo, logger)))
			req := httptest.NewRequest(http.MethodPost, "/chats/group", strings.NewReader(tc.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			if !tc.noSession {
				req.AddCookie(&http.Cookie{Name: "session_token", Value: "test-token"})
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d; body=%q", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if calls != tc.wantCalls {
				t.Errorf("repository calls=%d, want %d", calls, tc.wantCalls)
			}
			if strings.Contains(rec.Body.String(), "private database details") {
				t.Error("database details exposed")
			}
			if rec.Code == 201 {
				if rec.Header().Get("Content-Type") != "application/json" {
					t.Error("missing JSON content type")
				}
				var chat database.Chat
				if err := json.Unmarshal(rec.Body.Bytes(), &chat); err != nil {
					t.Fatal(err)
				}
				if chat.ID != 7 || chat.Title == nil || *chat.Title != title {
					t.Errorf("unexpected response: %+v", chat)
				}
			}
		})
	}
}

func TestCreateGroupChatHandlerRejectsInvalidContext(t *testing.T) {
	for _, value := range []any{nil, 0, -1, "42"} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			called := false
			repo := &groupChatRepoStub{create: func(context.Context, int, string, []string) (database.Chat, error) {
				called = true
				return database.Chat{}, nil
			}}
			req := httptest.NewRequest(http.MethodPost, "/chats/group", strings.NewReader(`{"title":"Команда"}`))
			if value != nil {
				req = req.WithContext(context.WithValue(req.Context(), sessionUserIDKey, value))
			}
			rec := httptest.NewRecorder()
			CreateGroupChatHandler(repo, slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(rec, req)
			if rec.Code != 401 || called {
				t.Errorf("status=%d, called=%t; want 401, false", rec.Code, called)
			}
		})
	}
}
