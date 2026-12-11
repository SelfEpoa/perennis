package mind

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/jarvis-agent/jarvis/internal/store"
)

// Repo 负责 Mind State 的持久化，并在同一事务语义下维护每日快照。
type Repo struct {
	db *store.DB
}

func NewRepo(db *store.DB) *Repo { return &Repo{db: db} }

func (r *Repo) Load(ctx context.Context) (*State, error) {
	row := r.db.SQL().QueryRowContext(ctx, `SELECT
		openness, conscientiousness, extraversion, agreeableness, neuroticism,
		valence, arousal, dominance,
		trust, intimacy, respect, familiarity,
		turns, updated_at FROM mind_state WHERE id = 1`)
	s := &State{}
	err := row.Scan(
		&s.Persona.Openness, &s.Persona.Conscientiousness, &s.Persona.Extraversion,
		&s.Persona.Agreeableness, &s.Persona.Neuroticism,
		&s.Mood.Valence, &s.Mood.Arousal, &s.Mood.Dominance,
		&s.Rel.Trust, &s.Rel.Intimacy, &s.Rel.Respect, &s.Rel.Familiarity,
		&s.Turns, &s.Updated,
	)
	if err == sql.ErrNoRows {
		fresh := DefaultState()
		if err := r.Save(ctx, fresh); err != nil {
			return nil, err
		}
		return fresh, nil
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (r *Repo) Save(ctx context.Context, s *State) error {
	s.Updated = time.Now().Unix()
	_, err := r.db.SQL().ExecContext(ctx, `INSERT INTO mind_state(
		id, openness, conscientiousness, extraversion, agreeableness, neuroticism,
		valence, arousal, dominance, trust, intimacy, respect, familiarity, turns, updated_at)
		VALUES(1,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			openness = excluded.openness,
			conscientiousness = excluded.conscientiousness,
			extraversion = excluded.extraversion,
			agreeableness = excluded.agreeableness,
			neuroticism = excluded.neuroticism,
			valence = excluded.valence,
			arousal = excluded.arousal,
			dominance = excluded.dominance,
			trust = excluded.trust,
			intimacy = excluded.intimacy,
			respect = excluded.respect,
			familiarity = excluded.familiarity,
			turns = excluded.turns,
			updated_at = excluded.updated_at`,
		s.Persona.Openness, s.Persona.Conscientiousness, s.Persona.Extraversion,
		s.Persona.Agreeableness, s.Persona.Neuroticism,
		s.Mood.Valence, s.Mood.Arousal, s.Mood.Dominance,
		s.Rel.Trust, s.Rel.Intimacy, s.Rel.Respect, s.Rel.Familiarity,
		s.Turns, s.Updated)
	if err != nil {
		return err
	}
	// 每日一个快照，用于绘制人格/关系演化曲线。
	day := time.Now().Format("2006-01-02")
	payload, _ := json.Marshal(s)
	_, _ = r.db.SQL().ExecContext(ctx, `INSERT INTO mind_snapshots(created_at, day, state_json)
		VALUES(?,?,?) ON CONFLICT(day) DO UPDATE SET state_json = excluded.state_json`,
		s.Updated, day, string(payload))
	return nil
}

type Snapshot struct {
	Day   string          `json:"day"`
	At    int64           `json:"at"`
	State json.RawMessage `json:"state"`
}

func (r *Repo) History(ctx context.Context, limit int) ([]Snapshot, error) {
	if limit <= 0 {
		limit = 60
	}
	rows, err := r.db.SQL().QueryContext(ctx,
		`SELECT day, created_at, state_json FROM mind_snapshots ORDER BY day DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Snapshot
	for rows.Next() {
		var s Snapshot
		var payload string
		if err := rows.Scan(&s.Day, &s.At, &payload); err != nil {
			continue
		}
		s.State = json.RawMessage(payload)
		out = append(out, s)
	}
	// 时间正序更有意义
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
