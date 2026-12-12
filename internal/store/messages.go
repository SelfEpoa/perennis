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
	Mood json.RawMessage `json:"mood,omitempty"`
	// Attachments 是用户这条消息附带的文件**元数据**。
	// 只存名字 / 类型 / 大小 / 服务端路径，绝不存文件内容——
	// 内容由模型自己按自身支持的模态去调多模态工具读。
	Attachments []Attachment `json:"attachments,omitempty"`
	CreatedAt   int64        `json:"created_at"`
	Seq         int64        `json:"seq"`
	TokensIn    int          `json:"tokens_in"`
	TokensOut   int          `json:"tokens_out"`
	Proactive   bool         `json:"proactive"`
	// Recalled 是本轮注入的长期记忆 id（仅用于前端展示，不持久化）。
	Recalled []string `json:"recalled,omitempty"`
	// Shares 是贾维斯主动分享给用户的资源（图片 / 网页 / 文件 / 音频 / 视频）。
	// 和 Attachments 正好相反：那是用户给它的，这是它给用户的。
	Shares []Share `json:"shares,omitempty"`
}

// Share 是贾维斯主动分享给用户的资源。
//
// URL 是浏览器可直接访问的地址：外链就是原 URL，本地文件是 /api/uploads/<file>。
// 与 Attachment 一样，只有描述、不存文件内容。
type Share struct {
	// Kind：image / audio / video / link / file
	Kind  string `json:"kind"`
	Title string `json:"title"`
	// Note 是它自己写的一句“为什么想到给你”。
	Note string `json:"note,omitempty"`
	URL  string `json:"url"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	// Site 是外链的站点名，用于卡片角标。
	Site string `json:"site,omitempty"`
	// Preview 是**由模型自己判断**的预览格式（可留空）。
	//
	// 为什么让模型来说：浏览器只看扩展名与 MIME，而真实世界里这两样经常骗人——
	// 导出的报表叫 .xls 实际是 HTML 表格、CSV 用 .txt 存、日志后缀是 .log
	// 但内容是 JSON、`.csv` 里其实用分号或制表符分隔。只有真正读过内容的一方
	// 才知道该用哪种渲染方式。留空时前端仍按扩展名/MIME 兜底，行为不变。
	//
	// 取值见 PreviewFormats；不认识的取值会被丢弃（前端会再兜底一次）。
	Preview string `json:"preview,omitempty"`
}

// Attachment 是用户消息附带文件的元数据。
//
// 只描述、不承载内容：前端选中/粘贴文件后只把这份元数据发给 /api/chat，
// 模型再按自身声明的模态决定要不要调 see_image / hear_audio / watch_video
// 去真正读取 Path 指向的文件。这样：
//   - 模型不支持某模态时，文件就只是一行说明，不会把请求打挂；
//   - 上下文体量可控，不会因为用户选了 10 个文件就爆 token。
type Attachment struct {
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	// Kind 是粗分类（image/audio/video/file），给模型一个先验。
	Kind string `json:"kind"`
	// Path 是服务端本地路径（上传落盘后才有）；没有则为空。
	Path string `json:"path,omitempty"`
	// URL 是浏览器可直取的地址（/api/uploads/<file>），预览与下载都用它。
	// 前端不应知道服务端文件系统路径，Path 只给模型看。
	URL string `json:"url,omitempty"`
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
	attachments := ""
	if len(m.Attachments) > 0 {
		if b, err := json.Marshal(m.Attachments); err == nil {
			attachments = string(b)
		}
	}
	shares := ""
	if len(m.Shares) > 0 {
		if b, err := json.Marshal(m.Shares); err == nil {
			shares = string(b)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages(
			id, session_id, role, content, thought, mood_json, tools_json, attachments_json,
			shares_json, created_at, seq, tokens_in, tokens_out, proactive)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.SessionID, m.Role, m.Content, m.Thought, mood, tools, attachments, shares,
		m.CreatedAt, m.Seq, m.TokensIn, m.TokensOut, boolInt(m.Proactive)); err != nil {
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
		id, session_id, role, content, thought, mood_json, tools_json, attachments_json, shares_json,
		created_at, seq, tokens_in, tokens_out, proactive
		FROM messages WHERE session_id = ? ORDER BY seq DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		m := &Message{}
		var mood, tools, attachments, shares string
		var proactive int
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Role, &m.Content, &m.Thought, &mood, &tools, &attachments, &shares,
			&m.CreatedAt, &m.Seq, &m.TokensIn, &m.TokensOut, &proactive); err != nil {
			return nil, err
		}
		if mood != "" {
			m.Mood = json.RawMessage(mood)
		}
		if tools != "" {
			m.Tools = json.RawMessage(tools)
		}
		if attachments != "" {
			_ = json.Unmarshal([]byte(attachments), &m.Attachments)
		}
		if shares != "" {
			_ = json.Unmarshal([]byte(shares), &m.Shares)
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
