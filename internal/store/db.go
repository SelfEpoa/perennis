package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type DB struct {
	sql *sql.DB
}

func Open(dataDir string) (*DB, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "jarvis.db")
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)", path)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1) // sqlite 写入串行化，避免 busy
	sqlDB.SetConnMaxLifetime(0)
	db := &DB{sql: sqlDB}
	if err := db.migrate(); err != nil {
		sqlDB.Close()
		return nil, err
	}
	// 一次性历史数据修复（幂等，靠 kv 标记只看一次）。
	// 失败不应阻止启动：旧数据难看总比服务起不来强。
	if _, err := db.RepairThoughtFragments(context.Background()); err != nil {
		log.Printf("修复历史推理文本失败（不影响使用）: %v", err)
	}
	return db, nil
}

func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) SQL() *sql.DB { return d.sql }

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	id          TEXT PRIMARY KEY,
	title       TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	message_count INTEGER NOT NULL DEFAULT 0,
	summary     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS messages (
	id          TEXT PRIMARY KEY,
	session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	role        TEXT NOT NULL,
	content     TEXT NOT NULL DEFAULT '',
	thought     TEXT NOT NULL DEFAULT '',
	mood_json   TEXT NOT NULL DEFAULT '',
	tools_json  TEXT NOT NULL DEFAULT '',
	attachments_json TEXT NOT NULL DEFAULT '',
	shares_json TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL,
	seq         INTEGER NOT NULL,
	tokens_in   INTEGER NOT NULL DEFAULT 0,
	tokens_out  INTEGER NOT NULL DEFAULT 0,
	proactive   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, seq);

CREATE TABLE IF NOT EXISTS memories (
	id           TEXT PRIMARY KEY,
	kind         TEXT NOT NULL,
	content      TEXT NOT NULL,
	summary      TEXT NOT NULL DEFAULT '',
	importance   REAL NOT NULL DEFAULT 0.5,
	emotional    REAL NOT NULL DEFAULT 0,
	access_count INTEGER NOT NULL DEFAULT 0,
	pinned       INTEGER NOT NULL DEFAULT 0,
	archived     INTEGER NOT NULL DEFAULT 0,
	source       TEXT NOT NULL DEFAULT '',
	session_id   TEXT NOT NULL DEFAULT '',
	subject      TEXT NOT NULL DEFAULT 'user',
	entities     TEXT NOT NULL DEFAULT '',
	embedding    BLOB,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	last_access  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memories_kind ON memories(kind, archived);
CREATE INDEX IF NOT EXISTS idx_memories_recent ON memories(updated_at DESC);

CREATE TABLE IF NOT EXISTS memory_links (
	a TEXT NOT NULL,
	b TEXT NOT NULL,
	weight REAL NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (a, b)
);

CREATE TABLE IF NOT EXISTS entities (
	name       TEXT PRIMARY KEY,
	kind       TEXT NOT NULL DEFAULT 'thing',
	mentions   INTEGER NOT NULL DEFAULT 1,
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS edges (
	id         TEXT PRIMARY KEY,
	src        TEXT NOT NULL,
	rel        TEXT NOT NULL,
	dst        TEXT NOT NULL,
	weight     REAL NOT NULL DEFAULT 1,
	source_id  TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	UNIQUE(src, rel, dst)
);
CREATE INDEX IF NOT EXISTS idx_edges_src ON edges(src);
CREATE INDEX IF NOT EXISTS idx_edges_dst ON edges(dst);

CREATE TABLE IF NOT EXISTS mind_state (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	openness      REAL NOT NULL,
	conscientiousness REAL NOT NULL,
	extraversion  REAL NOT NULL,
	agreeableness REAL NOT NULL,
	neuroticism   REAL NOT NULL,
	valence       REAL NOT NULL,
	arousal       REAL NOT NULL,
	dominance     REAL NOT NULL,
	trust         REAL NOT NULL,
	intimacy      REAL NOT NULL,
	respect       REAL NOT NULL,
	familiarity   REAL NOT NULL,
	turns         INTEGER NOT NULL DEFAULT 0,
	updated_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS mind_snapshots (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at INTEGER NOT NULL,
	day        TEXT NOT NULL,
	state_json TEXT NOT NULL,
	UNIQUE(day)
);

CREATE TABLE IF NOT EXISTS proactive_log (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at INTEGER NOT NULL,
	content    TEXT NOT NULL,
	reason     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS kv (
	k TEXT PRIMARY KEY,
	v TEXT NOT NULL
);
`

func (d *DB) migrate() error {
	if _, err := d.sql.Exec(schema); err != nil {
		return fmt.Errorf("初始化数据库失败: %w", err)
	}
	// 老库补列：CREATE TABLE IF NOT EXISTS 不会给已存在的表加列。
	if err := d.ensureColumn("messages", "tools_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumn("messages", "attachments_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return d.ensureColumn("messages", "shares_json", "TEXT NOT NULL DEFAULT ''")
}

// ensureColumn 幂等地给已有表补一列（SQLite 不支持 ADD COLUMN IF NOT EXISTS）。
func (d *DB) ensureColumn(table, column, decl string) error {
	rows, err := d.sql.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notnull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = d.sql.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, decl))
	return err
}

// ---------- kv ----------

func (d *DB) GetKV(ctx context.Context, k string) (string, bool, error) {
	var v string
	err := d.sql.QueryRowContext(ctx, `SELECT v FROM kv WHERE k = ?`, k).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

func (d *DB) SetKV(ctx context.Context, k, v string) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO kv(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, k, v)
	return err
}

// ---------- 向量编解码 ----------

func EncodeVector(v []float32) []byte {
	buf := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

func DecodeVector(b []byte) []float32 {
	if len(b)%4 != 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

func Cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func Now() int64 { return time.Now().Unix() }

// SanitizeFTSTerm 把用户输入变成安全的检索词。
func SanitizeFTSTerm(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '"', '\'', '*', '(', ')', ':', '^', '-', '\\':
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}
