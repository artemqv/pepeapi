package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"my-api/internal/database"
)

type chatReadMarker interface {
	MarkChatRead(context.Context, int, int, int) error
}

func markChatReadHandler(repo chatReadMarker, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := r.Context().Value(sessionUserIDKey).(int)
		if !ok || userID <= 0 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		chatID, err := strconv.Atoi(r.PathValue("chatID"))
		if err != nil || chatID <= 0 {
			http.Error(w, "invalid chat id", http.StatusBadRequest)
			return
		}
		var req struct {
			LastReadMessageID int `json:"last_read_message_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "expected one JSON object", http.StatusBadRequest)
			return
		}
		if req.LastReadMessageID <= 0 {
			http.Error(w, "invalid last read message id", http.StatusBadRequest)
			return
		}
		err = repo.MarkChatRead(r.Context(), chatID, userID, req.LastReadMessageID)
		if errors.Is(err, database.ErrChatReadNotAllowed) {
			http.Error(w, "cannot mark chat as read", http.StatusForbidden)
			return
		}
		if err != nil {
			logger.Error("mark chat read failed", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
