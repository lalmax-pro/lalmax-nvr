package storage

import (
	"context"
	"encoding/json"
)

// MeetHistory contains no account identifiers, invitation tokens or media credentials.
type MeetHistory struct {
	ID         string       `json:"id"`
	RoomID     string       `json:"room_id"`
	Title      string       `json:"title"`
	StartedAt  int64        `json:"started_at"`
	EndedAt    int64        `json:"ended_at"`
	Peak       int          `json:"peak"`
	Recordings []MeetSource `json:"recordings,omitempty"`
}
type MeetSource struct {
	StreamID string `json:"stream_id"`
	Source   string `json:"source"`
}

func (d *DB) createMeetHistory(ctx context.Context) error {
	_, err := d.execContext(ctx, `CREATE TABLE IF NOT EXISTS meet_history (
        id VARCHAR(64) PRIMARY KEY, ended_ms BIGINT NOT NULL, summary TEXT NOT NULL
    )`)
	return err
}
func (d *DB) SaveMeetHistory(ctx context.Context, entry MeetHistory) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = d.execContext(ctx, `INSERT INTO meet_history (id, ended_ms, summary) VALUES (?,?,?)`, entry.ID, entry.EndedAt, string(data))
	return err
}
func (d *DB) RecentMeetings(ctx context.Context) ([]MeetHistory, error) {
	rows, err := d.queryContext(ctx, `SELECT summary FROM meet_history ORDER BY ended_ms DESC, id DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := []MeetHistory{}
	for rows.Next() {
		var data string
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		var entry MeetHistory
		if err = json.Unmarshal([]byte(data), &entry); err != nil {
			return nil, err
		}
		history = append(history, entry)
	}
	return history, rows.Err()
}
