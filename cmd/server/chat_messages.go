package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"my-api/internal/database"

	"github.com/jackc/pgx/v5"
)

var (
	ErrEmptyMessage  = errors.New("message text is empty")
	ErrNotChatMember = errors.New("user is not a chat member")
)

type messageCreator interface {
	CreateMessage(
		context.Context,
		int,
		int,
		string,
	) (database.Message, error)
	IsChatMember(
		context.Context,
		int,
		int,
	) (bool, error)
}
type GroupChatCreator interface {
	CreateGroupChat(
		context.Context,
		int,
		string,
		[]string,
	) (database.Chat, error)
}
type messageGetter interface {
	GetMessagesByChatID(
		context.Context,
		int,
	) ([]database.Message, error)
	IsChatMember(
		context.Context,
		int,
		int,
	) (bool, error)
}

type createMessageRequest struct {
	Text string `json:"text"`
}
type createGroupChatRequest struct {
	Title     string   `json:"title"`
	Usernames []string `json:"member_usernames"`
}

func CreateGroupChatHandler(repo GroupChatCreator, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ownerID, ok := r.Context().Value(sessionUserIDKey).(int)
		if !ok || ownerID <= 0 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req createGroupChatRequest
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "expected one JSON object", http.StatusBadRequest)
			return
		}
		req.Title = strings.TrimSpace(req.Title)
		if req.Title == "" {
			http.Error(w, "chat title is required", http.StatusBadRequest)
			return
		}
		chat, err := repo.CreateGroupChat(r.Context(), ownerID, req.Title, req.Usernames)
		if err != nil {
			switch {
			case errors.Is(err, database.ErrEmptyChatTitle):
				http.Error(w, "chat title is required", http.StatusBadRequest)
			case errors.Is(err, pgx.ErrNoRows):
				http.Error(w, "participant not found", http.StatusNotFound)
			default:
				logger.Error("create group chat failed", "error", err)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(chat); err != nil {
			logger.Error("encode group chat failed", "error", err)
		}
	}
}

func getMessagesHandler(repo messageGetter, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chatID, err := strconv.Atoi(r.PathValue("chatID"))
		userID, ok := r.Context().Value(sessionUserIDKey).(int)

		if !ok || userID <= 0 {
			logger.Warn("invalid user id")
			http.Error(w, "invalid user id", http.StatusUnauthorized)
			return
		}
		if err != nil || chatID <= 0 {
			logger.Warn("invalid chat id", "error", err)
			http.Error(w, "invalid chat id", http.StatusBadRequest)
			return
		}
		isMember, err := repo.IsChatMember(
			r.Context(),
			chatID,
			userID,
		)
		if err != nil {
			logger.Warn("internal server error", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if !isMember {
			logger.Warn("user is not a member of the chat")
			http.Error(w, "user is not a member of the chat", http.StatusForbidden)
			return
		}
		messages, err := repo.GetMessagesByChatID(
			r.Context(),
			chatID,
		)
		if err != nil {
			logger.Error("get messages error", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(messages); err != nil {
			logger.Error("json error", "error", err)
			return
		}

	}
}
func messageCheckup(ctx context.Context, repo messageCreator, chatID, userID int, text string) (database.Message, error) {
	if strings.TrimSpace(text) == "" {
		return database.Message{}, ErrEmptyMessage
	}
	isMember, err := repo.IsChatMember(ctx, chatID, userID)
	if err != nil {
		return database.Message{}, err
	}
	if !isMember {
		return database.Message{}, ErrNotChatMember
	}
	message, err := repo.CreateMessage(ctx, chatID, userID, text)
	if err != nil {
		return database.Message{}, err
	}
	return message, nil
}

func createMessageHandler(repo messageCreator, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chatID, err := strconv.Atoi(r.PathValue("chatID"))

		if err != nil || chatID <= 0 {
			http.Error(w, "invalid chat id", http.StatusBadRequest)
			return
		}
		userID, ok := r.Context().Value(sessionUserIDKey).(int)
		if !ok || userID <= 0 {
			logger.Warn("invalid user id")
			http.Error(w, "invalid user id", http.StatusUnauthorized)
			return
		}

		var req createMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			logger.Error("Json init failed", "error", err)
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}

		message, err := messageCheckup(
			r.Context(),
			repo,
			chatID,
			userID,
			req.Text,
		)
		if err != nil {
			switch {
			case errors.Is(err, ErrEmptyMessage):
				http.Error(w, "empty message", http.StatusBadRequest)
			case errors.Is(err, ErrNotChatMember):
				http.Error(w, "forbidden", http.StatusForbidden)
			default:
				logger.Error("create message error", "error", err)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)

		if err := json.NewEncoder(w).Encode(message); err != nil {
			logger.Error("json error", "error", err)
			return
		}
	}
}
