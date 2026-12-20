// Package store: one SQLite file ($DATA_DIR/mediahub.db, pure Go driver, WAL) holding JSON documents by collection
// (tasks, subscriptions, blacklist, settings…) and the per-task event log. The data is small (hundreds of tasks,
// tens of subscriptions); documents keep the Python plugin's task shape so the pipeline logic ports one to one.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
	mu sync.Mutex // serialises read-modify-write (Mutate)
}

var ErrNotFound = errors.New("not found")

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "mediahub.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS docs (coll TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, updated INTEGER NOT NULL, PRIMARY KEY (coll, id))`,
		`CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL, at INTEGER NOT NULL, step TEXT, level TEXT, msg TEXT)`,
		`CREATE INDEX IF NOT EXISTS events_key ON events (key, id)`,
	} {
		if _, err := db.Exec(q); err != nil {
			return nil, err
		}
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Get decodes one document.
func (s *Store) Get(coll, id string, v any) error {
	var data string
	err := s.db.QueryRow(`SELECT data FROM docs WHERE coll=? AND id=?`, coll, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(data), v)
}

// Put stores one document.
func (s *Store) Put(coll, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO docs (coll, id, data, updated) VALUES (?,?,?,?) ON CONFLICT(coll, id) DO UPDATE SET data=excluded.data, updated=excluded.updated`,
		coll, id, string(b), time.Now().Unix())
	return err
}

func (s *Store) Delete(coll, id string) error {
	_, err := s.db.Exec(`DELETE FROM docs WHERE coll=? AND id=?`, coll, id)
	return err
}

// All returns every document of a collection, id → raw JSON.
func (s *Store) All(coll string) (map[string]json.RawMessage, error) {
	rows, err := s.db.Query(`SELECT id, data FROM docs WHERE coll=?`, coll)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		out[id] = json.RawMessage(data)
	}
	return out, rows.Err()
}

// List decodes every document of a collection.
func List[T any](s *Store, coll string) (map[string]*T, error) {
	raw, err := s.All(coll)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*T, len(raw))
	for id, r := range raw {
		v := new(T)
		if json.Unmarshal(r, v) == nil {
			out[id] = v
		}
	}
	return out, nil
}

// Mutate reads, changes and writes one document under the store lock. fn returns false to skip the write.
func Mutate[T any](s *Store, coll, id string, fn func(v *T, exists bool) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := new(T)
	err := s.Get(coll, id, v)
	exists := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if !fn(v, exists) {
		return nil
	}
	return s.Put(coll, id, v)
}

// ---------- events ----------

type Event struct {
	At    int64  `json:"at"`
	Step  string `json:"step"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

const eventsPerKey = 60

func (s *Store) AddEvent(key, step, level, msg string) {
	s.AddEventAt(key, time.Now().Unix(), step, level, msg)
}

// AddEventAt records an event with its own time (imports keep the original times).
func (s *Store) AddEventAt(key string, at int64, step, level, msg string) {
	if len([]rune(msg)) > 300 {
		msg = string([]rune(msg)[:300])
	}
	_, _ = s.db.Exec(`INSERT INTO events (key, at, step, level, msg) VALUES (?,?,?,?,?)`, key, at, step, level, msg)
	_, _ = s.db.Exec(`DELETE FROM events WHERE key=? AND id NOT IN (SELECT id FROM events WHERE key=? ORDER BY id DESC LIMIT ?)`, key, key, eventsPerKey)
}

func (s *Store) Events(key string) []Event {
	rows, err := s.db.Query(`SELECT at, step, level, msg FROM events WHERE key=? ORDER BY id`, key)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if rows.Scan(&e.At, &e.Step, &e.Level, &e.Msg) == nil {
			out = append(out, e)
		}
	}
	return out
}

func (s *Store) DeleteEvents(key string) { _, _ = s.db.Exec(`DELETE FROM events WHERE key=?`, key) }
