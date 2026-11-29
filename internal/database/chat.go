package database

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

var ErrChatMembersNotEditable = errors.New("chat members cannot be edited")
var ErrChatReadNotAllowed = errors.New("cannot mark chat as read")
var ErrEmptyChatTitle = errors.New("chat title is empty")

type Chat struct {
	ID           int     `json:"id"`
	PeerUsername string  `json:"peer_username,omitempty"`
	UnreadCount  int     `json:"unread_count"`
	Title        *string `json:"title,omitempty"`
}

func (r *Repository) CreateChat(
	ctx context.Context,
	userID int,
) (Chat, error) {
	var chat Chat
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Chat{}, err
	}
	defer tx.Rollback(ctx)

	err = tx.QueryRow(
		ctx,
		`
            INSERT INTO chats DEFAULT VALUES
			RETURNING id
        `,
	).Scan(
		&chat.ID,
	)
	if err != nil {
		return Chat{}, err
	}
	_, err = tx.Exec(
		ctx,
		`
			INSERT INTO chat_members (user_id, chat_id, role)
			VALUES ($1, $2, 'owner')
			RETURNING chat_id
		`,
		userID,
		chat.ID,
	)
	if err != nil {
		return Chat{}, err

	}

	err = tx.Commit(ctx)

	if err != nil {
		return Chat{}, err
	}

	return chat, err
}

func (r *Repository) CreateGroupChat(
	ctx context.Context,
	ownerID int,
	title string,
	usernames []string,
) (Chat, error) {
	var chat Chat
	title = strings.TrimSpace(title)
	if title == "" {
		return Chat{}, ErrEmptyChatTitle
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Chat{}, err
	}
	defer tx.Rollback(ctx)

	err = tx.QueryRow(
		ctx,
		`
            INSERT INTO chats (title)
			VALUES ($1)
			RETURNING id, title
        `,
		title,
	).Scan(
		&chat.ID,
		&chat.Title,
	)

	if err != nil {
		return Chat{}, err
	}
	seen := make(map[int]struct{})
	seen[ownerID] = struct{}{}

	for _, username := range usernames {
		var memberID int

		err = tx.QueryRow(
			ctx,
			`
			SELECT id
			FROM users
			WHERE username = $1
		`,
			strings.TrimSpace(username),
		).Scan(&memberID)

		if err != nil {
			return Chat{}, err
		}
		if _, exists := seen[memberID]; exists {
			continue
		}
		_, err = tx.Exec(
			ctx,
			`
				INSERT INTO chat_members (user_id, chat_id, role)
				VALUES ($1, $2, 'member')
				
			`,
			memberID,
			chat.ID,
		)
		if err != nil {
			return Chat{}, err
		}
		seen[memberID] = struct{}{}
	}

	_, err = tx.Exec(
		ctx,
		`
			INSERT INTO chat_members (user_id, chat_id, role)
			VALUES ($1, $2, 'owner')
		`,
		ownerID,
		chat.ID,
	)

	if err != nil {
		return Chat{}, err

	}

	err = tx.Commit(ctx)

	if err != nil {
		return Chat{}, err
	}

	return chat, nil
}

func (r *Repository) AddChatMember(
	ctx context.Context,
	chatID int,
	toAddUserID int,
	actorUser int,
) error {
	result, err := r.pool.Exec(ctx, `
		INSERT INTO chat_members (user_id, chat_id)
		SELECT $1, c.id
		FROM chats AS c
		WHERE c.id = $2
		  AND NOT EXISTS (SELECT 1 FROM direct_chats AS d WHERE d.chat_id = c.id)
			AND EXISTS (
		SELECT 1
		FROM chat_members AS actor
		WHERE actor.chat_id = c.id
		AND actor.user_id = $3
		AND actor.role = 'owner'
	)
	`, toAddUserID, chatID, actorUser)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return ErrChatMembersNotEditable
	}
	return nil
}

//при перезаходе в акк отображение неправильное (соо пользователя находятся не там (косяк на фронте))
//ограничение по вводе в форму юзернейма/пароля

func (r *Repository) MarkChatRead(
	ctx context.Context,
	chatID int,
	userID int,
	lastReadMessageID int,
) error {
	result, err := r.pool.Exec(ctx, `
  UPDATE chat_members AS cm
  SET last_read_message_id = GREATEST(cm.last_read_message_id, $3)
  WHERE cm.chat_id = $1 AND cm.user_id = $2
    AND EXISTS (
      SELECT 1
      FROM messages AS m
      WHERE m.id = $3 AND m.chat_id = cm.chat_id
    )
 `, chatID, userID, lastReadMessageID)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return ErrChatReadNotAllowed
	}
	return nil
}

func (r *Repository) GetChatsByUserID(
	ctx context.Context,
	userID int,
) ([]Chat, error) {
	chats := make([]Chat, 0)

	rows, err := r.pool.Query(
		ctx,
		`
			SELECT m.chat_id, COALESCE(peer.username, ''), (
                SELECT COUNT(*)
                FROM messages AS msg
                WHERE msg.chat_id = m.chat_id
                  AND msg.id > m.last_read_message_id
                  AND msg.user_id <> $1
            ), c.title

			FROM chat_members AS m
			JOIN chats AS c ON c.id = m.chat_id
			LEFT JOIN direct_chats AS d ON d.chat_id = m.chat_id
			LEFT JOIN users AS peer ON peer.id = CASE
				WHEN d.user_low_id = $1 THEN d.user_high_id
				WHEN d.user_high_id = $1 THEN d.user_low_id
			END
			WHERE m.user_id = $1
			ORDER BY m.chat_id ASC
		`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var chat Chat

		if err := rows.Scan(
			&chat.ID,
			&chat.PeerUsername,
			&chat.UnreadCount,
			&chat.Title,
		); err != nil {
			return nil, err
		}

		chats = append(chats, chat)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return chats, nil
}
func (r *Repository) IsChatMember(
	ctx context.Context,
	chatID, userID int,
) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(
		ctx,
		`
			SELECT EXISTS (
				SELECT 1
				FROM chat_members
				WHERE chat_id = $1 AND user_id = $2
			)
		`,
		chatID,
		userID,
	).Scan(&exists)

	if err != nil {
		return false, err
	}
	return exists, nil
}

func (r *Repository) GetOrCreateDirectChat(
	ctx context.Context,
	userID, peerID int,
) (Chat, error) {
	var chat Chat
	if userID == peerID {
		return Chat{}, errors.New("userID and peerID are the same, cannot create a direct chat with oneself")
	}

	lowID, highID := userID, peerID
	if userID > peerID {
		lowID, highID = peerID, userID
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Chat{}, err
	}

	defer tx.Rollback(ctx)
	err = tx.QueryRow(
		ctx,
		`
			SELECT chat_id
			FROM direct_chats
			WHERE user_low_id = $1 AND user_high_id = $2
		`,
		lowID,
		highID,
	).Scan(&chat.ID)

	if err == nil {
		return chat, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Chat{}, err
	}
	err = tx.QueryRow(
		ctx,
		`
			INSERT INTO chats DEFAULT VALUES
			RETURNING id
		`,
	).Scan(&chat.ID)
	if err != nil {
		return Chat{}, err
	}
	err = tx.QueryRow(
		ctx,
		`
			INSERT INTO direct_chats (user_low_id, user_high_id, chat_id)
			VALUES ($1, $2, $3)
			ON CONFLICT (user_low_id, user_high_id) DO NOTHING
			RETURNING chat_id
		`,
		lowID,
		highID,
		chat.ID,
	).Scan(&chat.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if err := tx.Rollback(ctx); err != nil {
				return Chat{}, err
			}
			if err := r.pool.QueryRow(
				ctx,
				`
					SELECT chat_id
					FROM direct_chats
					WHERE user_low_id = $1 AND user_high_id = $2
				`,
				lowID,
				highID,
			).Scan(&chat.ID); err != nil {
				return Chat{}, err
			}
			return chat, nil
		}
		return Chat{}, err
	}

	_, err = tx.Exec(
		ctx,
		`INSERT INTO chat_members (user_id, chat_id)
		VALUES ($1, $3), ($2, $3)
		`,
		lowID,
		highID,
		chat.ID,
	)
	if err != nil {
		return Chat{}, err
	}
	err = tx.Commit(ctx)
	if err != nil {
		return Chat{}, err
	}

	return chat, nil
}
