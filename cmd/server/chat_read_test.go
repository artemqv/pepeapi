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

type chatReadRepoStub struct {
	chatMessagesRepoStub
	mark func(context.Context, int, int, int) error
}

func (r *chatReadRepoStub) MarkChatRead(ctx context.Context, chatID, userID, messageID int) error {
	return r.mark(ctx, chatID, userID, messageID)
}

func TestMarkChatRead(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		noSession  bool
		repoErr    error
		wantStatus int
		wantCalls  int
	}{
		{name: "success uses session user", body: `{"last_read_message_id":120,"user_id":999}`, wantStatus: 204, wantCalls: 1},
		{name: "no session", body: `{"last_read_message_id":120}`, noSession: true, wantStatus: 401},
		{name: "invalid chat", path: "/chats/abc/read", body: `{"last_read_message_id":120}`, wantStatus: 400},
		{name: "zero chat", path: "/chats/0/read", body: `{"last_read_message_id":120}`, wantStatus: 400},
		{name: "negative chat", path: "/chats/-7/read", body: `{"last_read_message_id":120}`, wantStatus: 400},
		{name: "empty body", wantStatus: 400},
		{name: "invalid JSON", body: `{"last_read_message_id":`, wantStatus: 400},
		{name: "null body", body: `null`, wantStatus: 400},
		{name: "missing message id", body: `{}`, wantStatus: 400},
		{name: "zero message id", body: `{"last_read_message_id":0}`, wantStatus: 400},
		{name: "negative message id", body: `{"last_read_message_id":-1}`, wantStatus: 400},
		{name: "string message id", body: `{"last_read_message_id":"120"}`, wantStatus: 400},
		{name: "fractional message id", body: `{"last_read_message_id":1.2}`, wantStatus: 400},
		{name: "overflow message id", body: `{"last_read_message_id":999999999999999999999}`, wantStatus: 400},
		{name: "multiple objects", body: `{"last_read_message_id":120} {}`, wantStatus: 400},
		{name: "trailing garbage", body: `{"last_read_message_id":120} garbage`, wantStatus: 400},
		{name: "oversized body", body: `{"last_read_message_id":120,"padding":"` + strings.Repeat("x", 4096) + `"}`, wantStatus: 400},
		{name: "non-member or invalid message", body: `{"last_read_message_id":120}`, repoErr: database.ErrChatReadNotAllowed, wantStatus: 403, wantCalls: 1},
		{name: "database failure", body: `{"last_read_message_id":120}`, repoErr: errors.New("private database details"), wantStatus: 500, wantCalls: 1},
		{name: "GET rejected", method: http.MethodGet, body: `{"last_read_message_id":120}`, wantStatus: 405},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo := &chatReadRepoStub{mark: func(gotCtx context.Context, chatID, userID, messageID int) error {
				calls++
				if chatID != 7 || userID != 42 || messageID != 120 {
					t.Errorf("MarkChatRead got (%d, %d, %d), want (7, 42, 120)", chatID, userID, messageID)
				}
				if gotCtx.Done() != ctx.Done() {
					t.Error("request cancellation context was not passed to repository")
				}
				return tc.repoErr
			}}
			mux := http.NewServeMux()
			mux.Handle("POST /chats/{chatID}/read", requireSession(repo, logger, markChatReadHandler(repo, logger)))
			method := tc.method
			if method == "" {
				method = http.MethodPost
			}
			path := tc.path
			if path == "" {
				path = "/chats/7/read"
			}
			req := httptest.NewRequest(method, path, strings.NewReader(tc.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			if !tc.noSession {
				req.AddCookie(&http.Cookie{Name: "session_token", Value: "test-token"})
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d, body %q", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if calls != tc.wantCalls {
				t.Errorf("MarkChatRead called %d times, want %d", calls, tc.wantCalls)
			}
			if rec.Code == http.StatusNoContent && rec.Body.Len() != 0 {
				t.Errorf("204 response contains body %q", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "private database details") {
				t.Error("response exposes database error")
			}
		})
	}
}
