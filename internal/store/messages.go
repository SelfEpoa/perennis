package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
)

type Session struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
	MessageCount int    `json:"message_count"`
	Summary      string `json:"summary"`
}

type Message struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	Thought   string `json:"thought"`
	// Tools 是本轮的工具调用轨迹（JSON 数组），持久化后刷新页面也能看到
	// 「调了哪个工具、参数是什么、返回了什么」。
	Tools json.RawMessage `json:"tools,omitempty"`
	// Mood 保存生成该条消息时的内在状态快照，便于回看"当时的心情"。
	Mood      json.RawMessage `json:"mood,omitempty"`
	CreatedAt int64           `json:"created_at"`
	Seq       int64           `json:"seq"`
	TokensIn  int             `json:"tokens_in"`
	TokensOut int             `json:"tokens_out"`
	Proactive bool            `json:"proactive"`
	// Recalled 是本轮注入的长期记忆 id（仅用于前端展示，不持久化）。
	Recalled []string `json:"recalled,omitempty"`
}

func (d *DB) CreateSession(ctx context.Context, title string) (*Session, error) {
	now := Now()
	s := &Session{
		ID:        uuid.NewString(),
		Title:     title,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if s.Title == "" {
		s.Title = "新的对话"
	}
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO sessions(id, title, created_at, updated_at) VALUES(?,?,?,?)`,
		s.ID, s.Title, s.CreatedAt, s.UpdatedAt)
	return s, err
}

func (d *DB) ListSessions(ctx context.Context, limit int) ([]*Session, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.QueryContext(ctx,
		`SELECT id, title, created_at, updated_at, message_count, summary
		 FROM sessions ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		s := &Session{}
		if err := rows.Scan(&s.ID, &s.Title, &s.CreatedAt, &s.UpdatedAt, &s.MessageCount, &s.Summary); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) GetSession(ctx context.Context, id string) (*Session, error) {
	s := &Session{}
	err := d.sql.QueryRowContext(ctx,
		`SELECT id, title, created_at, updated_at, message_count, summary FROM sessions WHERE id = ?`, id).
		Scan(&s.ID, &s.Title, &s.CreatedAt, &s.UpdatedAt, &s.MessageCount, &s.Summary)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return s, err
}

func (d *DB) RenameSession(ctx context.Context, id, title string) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?`,
		title, Now(), id)
	return err
}

func (d *DB) DeleteSession(ctx context.Context, id string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return err
}

// AppendMessage 写入一条消息并分配会话内递增序号。
func (d *DB) AppendMessage(ctx context.Context, m *Message) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	if m.Seq == 0 {
		var maxSeq sql.NullInt64
		if err := tx.QueryRowContext(ctx,
			`SELECT MAX(seq) FROM messages WHERE session_id = ?`, m.SessionID).Scan(&maxSeq); err != nil {
			return err
		}
		m.Seq = maxSeq.Int64 + 1
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = Now()
	}
	mood := ""
	if len(m.Mood) > 0 {
		mood = string(m.Mood)
	}
	tools := ""
	if len(m.Tools) > 0 {
		tools = string(m.Tools)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages(
			id, session_id, role, content, thought, mood_json, tools_json, created_at, seq, tokens_in, tokens_out, proactive)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.SessionID, m.Role, m.Content, m.Thought, mood, tools, m.CreatedAt, m.Seq,
		m.TokensIn, m.TokensOut, boolInt(m.Proactive)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET updated_at = ?, message_count = message_count + 1 WHERE id = ?`,
		m.CreatedAt, m.SessionID); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) Messages(ctx context.Context, sessionID string, limit int) ([]*Message, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := d.sql.QueryContext(ctx, `SELECT
		id, session_id, role, content, thought, mood_json, tools_json, created_at, seq, tokens_in, tokens_out, proactive
		FROM messages WHERE session_id = ? ORDER BY seq DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		m := &Message{}
		var mood, tools string
		var proactive int
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Role, &m.Content, &m.Thought, &mood, &tools,
			&m.CreatedAt, &m.Seq, &m.TokensIn, &m.TokensOut, &proactive); err != nil {
			return nil, err
		}
		if mood != "" {
			m.Mood = json.RawMessage(mood)
		}
		if tools != "" {
			m.Tools = json.RawMessage(tools)
		}
		m.Proactive = proactive != 0
		out = append(out, m)
	}
	// 升序返回
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// LastMessages 取最近 n 条消息（升序）。
func (d *DB) LastMessages(ctx context.Context, sessionID string, n int) ([]*Message, error) {
	return d.Messages(ctx, sessionID, n)
}

func (d *DB) SetSessionSummary(ctx context.Context, id, summary string) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET summary = ? WHERE id = ?`, summary, id)
	return err
}

// TrimTitle 从首条用户消息生成标题。
func TrimTitle(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	rs := []rune(s)
	if len(rs) > 24 {
		return string(rs[:24]) + "…"
	}
	if len(rs) == 0 {
		return "新的对话"
	}
	return s
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// LatestSession 返回最近更新的会话，若不存在则创建。
func (d *DB) LatestSession(ctx context.Context) (*Session, error) {
	list, err := d.ListSessions(ctx, 1)
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		return list[0], nil
	}
	return d.CreateSession(ctx, "初次见面")
}
