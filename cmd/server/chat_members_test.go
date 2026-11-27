package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"my-api/internal/database"
)

type chatMemberRepoStub struct {
	chatMessagesRepoStub
	add func(context.Context, int, int, int) error
}

func (r *chatMemberRepoStub) AddChatMember(ctx context.Context, chatID, targetID, actorID int) error {
	return r.add(ctx, chatID, targetID, actorID)
}

func TestAddChatMember(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		body       string
		noSession  bool
		repoErr    error
		wantStatus int
		wantCalls  int
	}{
		{name: "owner adds using session identity", body: `{"user_id":99,"actorUserID":999,"actor_user_id":999}`, wantStatus: 201, wantCalls: 1},
		{name: "no session", body: `{"user_id":99}`, noSession: true, wantStatus: 401},
		{name: "ordinary member forbidden", body: `{"user_id":99}`, repoErr: database.ErrChatMembersNotEditable, wantStatus: 403, wantCalls: 1},
		{name: "database failure", body: `{"user_id":99}`, repoErr: errors.New("private database details"), wantStatus: 500, wantCalls: 1},
		{name: "invalid chat", path: "/chats/abc/members", body: `{"user_id":99}`, wantStatus: 400},
		{name: "zero chat", path: "/chats/0/members", body: `{"user_id":99}`, wantStatus: 400},
		{name: "negative chat", path: "/chats/-1/members", body: `{"user_id":99}`, wantStatus: 400},
		{name: "invalid JSON", body: `{"user_id":`, wantStatus: 400},
		{name: "empty body", wantStatus: 400},
		{name: "missing target", body: `{}`, wantStatus: 400},
		{name: "zero target", body: `{"user_id":0}`, wantStatus: 400},
		{name: "negative target", body: `{"user_id":-1}`, wantStatus: 400},
		{name: "string target", body: `{"user_id":"99"}`, wantStatus: 400},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo := &chatMemberRepoStub{add: func(gotCtx context.Context, chatID, targetID, actorID int) error {
				calls++
				if chatID != 7 || targetID != 99 || actorID != 42 {
					t.Errorf("AddChatMember got (%d,%d,%d), want (7,99,42)", chatID, targetID, actorID)
				}
				if gotCtx.Done() != ctx.Done() {
					t.Error("repository did not receive request cancellation")
				}
				return tc.repoErr
			}}
			mux := http.NewServeMux()
			mux.Handle("POST /chats/{chatID}/members", requireSession(repo, logger, addChatMemberHandler(repo, logger)))
			path := tc.path
			if path == "" {
				path = "/chats/7/members"
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			if !tc.noSession {
				req.AddCookie(&http.Cookie{Name: "session_token", Value: "test-token"})
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Errorf("status=%d, want %d; body %q", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if calls != tc.wantCalls {
				t.Errorf("AddChatMember calls=%d, want %d", calls, tc.wantCalls)
			}
			if strings.Contains(rec.Body.String(), "private database details") {
				t.Error("database details exposed")
			}
		})
	}
}

func TestAddChatMemberRejectsInvalidSessionContext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"missing", nil}, {"zero", 0}, {"negative", -1}, {"wrong type", "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			repo := &chatMemberRepoStub{add: func(context.Context, int, int, int) error { called = true; return nil }}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			req := httptest.NewRequest(http.MethodPost, "/chats/7/members", strings.NewReader(`{"user_id":99}`))
			req.SetPathValue("chatID", "7")
			if tc.value != nil {
				req = req.WithContext(context.WithValue(req.Context(), sessionUserIDKey, tc.value))
			}
			rec := httptest.NewRecorder()
			addChatMemberHandler(repo, logger).ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized || called {
				t.Errorf("status=%d, repository called=%t; want 401, false", rec.Code, called)
			}
		})
	}
}
