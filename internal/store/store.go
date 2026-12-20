// Package store is the SQLite persistence layer: users, sessions, stories
// and everything a story owns (characters, pages, jobs, images).
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	_ "image/gif"
	"image/png"
	_ "modernc.org/sqlite"

	"github.com/lrgalego/pictura/internal/blob"
)

var ErrNotFound = errors.New("not found")

// Store wraps the database and the blob store holding the image bytes.
type Store struct {
	db    *sql.DB
	blobs blob.Store
}

// Open opens (or creates) the database under dataDir. blobs is where image
// bytes go; nil means files under dataDir/images.
func Open(dataDir string, blobs blob.Store) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	if blobs == nil {
		fs, err := blob.NewFS(filepath.Join(dataDir, "images"))
		if err != nil {
			return nil, err
		}
		blobs = fs
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)", filepath.Join(dataDir, "pictura.db"))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, blobs: blobs}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Blobs is the byte store behind the image names.
func (s *Store) Blobs() blob.Store { return s.blobs }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY,
	username TEXT NOT NULL UNIQUE,
	display_name TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS stories (
	id INTEGER PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title TEXT NOT NULL,
	logline TEXT NOT NULL DEFAULT '',
	script TEXT NOT NULL,
	style TEXT NOT NULL,
	world TEXT NOT NULL DEFAULT '',
	step INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS characters (
	id INTEGER PRIMARY KEY,
	story_id INTEGER NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
	position INTEGER NOT NULL,
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT '',
	age TEXT NOT NULL DEFAULT '',
	visual TEXT NOT NULL DEFAULT '',
	wardrobe TEXT NOT NULL DEFAULT '',
	items TEXT NOT NULL DEFAULT '',
	personality TEXT NOT NULL DEFAULT '',
	sheet_image TEXT NOT NULL DEFAULT '',
	sheet_status TEXT NOT NULL DEFAULT 'pending',
	sheet_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS pages (
	id INTEGER PRIMARY KEY,
	story_id INTEGER NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
	number INTEGER NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	panels_json TEXT NOT NULL DEFAULT '[]',
	image TEXT NOT NULL DEFAULT '',
	image_status TEXT NOT NULL DEFAULT 'pending',
	image_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS jobs (
	id INTEGER PRIMARY KEY,
	story_id INTEGER NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	status TEXT NOT NULL,
	progress INTEGER NOT NULL DEFAULT 0,
	total INTEGER NOT NULL DEFAULT 0,
	message TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS jobs_story ON jobs(story_id, id);
CREATE TABLE IF NOT EXISTS images (
	name TEXT PRIMARY KEY,
	story_id INTEGER NOT NULL REFERENCES stories(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS refs (
	id INTEGER PRIMARY KEY,
	story_id INTEGER NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
	character_id INTEGER REFERENCES characters(id) ON DELETE SET NULL,
	image TEXT NOT NULL,
	filename TEXT NOT NULL DEFAULT '',
	note TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS refs_story ON refs(story_id, id);
CREATE TABLE IF NOT EXISTS page_lines (
	id INTEGER PRIMARY KEY,
	page_id INTEGER NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	speaker TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	box_json TEXT NOT NULL DEFAULT '{}',
	words_json TEXT NOT NULL DEFAULT '[]',
	exact INTEGER NOT NULL DEFAULT 0,
	voice TEXT NOT NULL DEFAULT '',
	audio TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS page_lines_page ON page_lines(page_id, seq);
`)
	if err != nil {
		return err
	}
	if err := s.addColumn("characters", "origin_id", "INTEGER"); err != nil {
		return err
	}
	if err := s.addColumn("jobs", "character_id", "INTEGER"); err != nil {
		return err
	}
	if err := s.addColumn("jobs", "page_id", "INTEGER"); err != nil {
		return err
	}
	if err := s.addColumn("users", "enabled", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.addColumn("stories", "script_html", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn("stories", "models", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// The steps no longer offer a pick of models: stories made when they did
	// use the same ones as every other story.
	if _, err := s.db.Exec(`UPDATE stories SET models = '' WHERE models != ''`); err != nil {
		return err
	}
	if err := s.addColumn("stories", "narrator_voice", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn("characters", "voice", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn("pages", "reading_image", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn("pages", "reading_error", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn("pages", "reading_version", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	if err := s.addColumn("page_lines", "sound", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn("page_lines", "seconds", "REAL NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	for _, col := range []string{"error", "delivery", "direction"} {
		if err := s.addColumn("page_lines", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if err := s.migrateAdmin(); err != nil {
		return err
	}
	if err := s.migrateWorld(); err != nil {
		return err
	}
	return s.renumberSteps()
}

// stepInserts are the steps added to the workflow over time, by the
// user_version that added them: a story at or past the new step's number
// moves up one, so it stays on the step it was on.
var stepInserts = []int{
	StepLook,  // version 1: the look became its own step
	StepWorld, // version 2: places and props got concept art before the storyboard
}

// renumberSteps applies each step insert a database has not seen yet.
func (s *Store) renumberSteps() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	for ; v < len(stepInserts); v++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE stories SET step = step + 1 WHERE step >= ?`, stepInserts[v]); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// addColumn adds a column when it is missing (SQLite has no IF NOT EXISTS
// for ALTER TABLE ADD COLUMN).
func (s *Store) addColumn(table, column, typ string) error {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	_, err = s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, typ))
	return err
}

const timeFmt = time.RFC3339Nano

func now() string { return time.Now().UTC().Format(timeFmt) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(timeFmt, s)
	return t
}

// ---------- users & sessions ----------

type User struct {
	ID           int64
	Username     string
	DisplayName  string
	PasswordHash string
	Enabled      bool // signing up does not enable an account; an operator does
	Admin        bool // sees the admin page; set by an operator
	CreatedAt    time.Time
}

func (s *Store) CreateUser(ctx context.Context, username, displayName, hash string) (*User, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO users (username, display_name, password_hash, created_at) VALUES (?, ?, ?, ?)`,
		strings.ToLower(username), displayName, hash, now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("username taken")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.UserByID(ctx, id)
}

const userCols = `id, username, display_name, password_hash, enabled, admin, created_at`

func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s *Store) UserByUsername(ctx context.Context, username string) (*User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, strings.ToLower(username)))
}

// SetUserEnabled flips the account flag by username. Disabling an account
// immediately revokes all of its active sessions.
func (s *Store) SetUserEnabled(ctx context.Context, username string, enabled bool) error {
	uname := strings.ToLower(username)
	res, err := s.db.ExecContext(ctx, `UPDATE users SET enabled = ? WHERE username = ?`, enabled, uname)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if !enabled {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)`, uname)
	}
	return nil
}

// Users lists every account, oldest first.
func (s *Store) Users(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		var u User
		var created string
		if err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &u.Enabled, &u.Admin, &created); err != nil {
			return nil, err
		}
		u.CreatedAt = parseTime(created)
		out = append(out, &u)
	}
	return out, rows.Err()
}

func (s *Store) scanUser(row *sql.Row) (*User, error) {
	var u User
	var created string
	if err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &u.Enabled, &u.Admin, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.CreatedAt = parseTime(created)
	return &u, nil
}

func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Store) CreateSession(ctx context.Context, userID int64, ttl time.Duration) (string, error) {
	token := randomHex(32)
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token, user_id, expires_at) VALUES (?, ?, ?)`,
		sessionTokenHash(token), userID, time.Now().Add(ttl).UTC().Format(timeFmt))
	return token, err
}

func (s *Store) UserBySession(ctx context.Context, token string) (*User, error) {
	if token == "" {
		return nil, ErrNotFound
	}
	var userID int64
	var expires string
	hashed := sessionTokenHash(token)
	err := s.db.QueryRowContext(ctx, `SELECT user_id, expires_at FROM sessions WHERE token = ?`, hashed).Scan(&userID, &expires)
	if err != nil {
		return nil, ErrNotFound
	}
	if parseTime(expires).Before(time.Now()) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token = ?`, hashed)
		return nil, ErrNotFound
	}
	return s.UserByID(ctx, userID)
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token = ?`, sessionTokenHash(token))
	return err
}

// PruneExpiredSessions removes expired rows from the sessions table and
// returns how many were deleted.
func (s *Store) PruneExpiredSessions(ctx context.Context) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token, expires_at FROM sessions`)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	var expired []string
	for rows.Next() {
		var tok, exp string
		if err := rows.Scan(&tok, &exp); err != nil {
			rows.Close()
			return 0, err
		}
		if parseTime(exp).Before(now) {
			expired = append(expired, tok)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	var deleted int64
	for _, tok := range expired {
		res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token = ?`, tok)
		if err != nil {
			return deleted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	return deleted, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------- stories ----------

// Steps of the workflow. Step is the furthest step the story has reached.
const (
	StepScript     = 1
	StepLook       = 2
	StepCharacters = 3
	StepWorld      = 4
	StepPages      = 5
	StepBook       = 6
)

type Story struct {
	ID         int64
	UserID     int64
	Title      string
	Logline    string
	Script     string // plain text, what the models read
	ScriptHTML string // the editor's sanitized HTML, so formatting survives re-editing
	Style      string
	World      string
	Step       int
	// NarratorVoice is the voice id captions are read in; empty until cast.
	// Only SetNarratorVoice writes it, so a job holding a stale copy of the
	// story cannot undo the writer's pick.
	NarratorVoice string
	// Models is the model picked per role ("pages": "gemini-3-pro-image");
	// a role not in it uses the default. Only SetStoryModel writes it.
	Models    map[string]string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateStory saves a new story; with its script written it is at the look.
func (s *Store) CreateStory(ctx context.Context, userID int64, title, script, scriptHTML, style string) (*Story, error) {
	t := now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO stories (user_id, title, script, script_html, style, step, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, title, script, scriptHTML, style, StepLook, t, t)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.Story(ctx, id)
}

func (s *Store) Story(ctx context.Context, id int64) (*Story, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+storyCols+` FROM stories WHERE id = ?`, id)
	return scanStory(row)
}

type scanner interface{ Scan(dest ...any) error }

const storyCols = `id, user_id, title, logline, script, script_html, style, world, step, narrator_voice, models, created_at, updated_at`

func scanStory(row scanner) (*Story, error) {
	var st Story
	var models, c, u string
	if err := row.Scan(&st.ID, &st.UserID, &st.Title, &st.Logline, &st.Script, &st.ScriptHTML, &st.Style, &st.World, &st.Step, &st.NarratorVoice, &models, &c, &u); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	st.Models = map[string]string{}
	if models != "" {
		_ = json.Unmarshal([]byte(models), &st.Models)
	}
	st.CreatedAt, st.UpdatedAt = parseTime(c), parseTime(u)
	return &st, nil
}

func (s *Store) StoriesByUser(ctx context.Context, userID int64) ([]*Story, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+storyCols+` FROM stories WHERE user_id = ? ORDER BY updated_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Story
	for rows.Next() {
		st, err := scanStory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) UpdateStory(ctx context.Context, st *Story) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET title=?, logline=?, script=?, script_html=?, style=?, world=?, step=?, updated_at=? WHERE id=?`,
		st.Title, st.Logline, st.Script, st.ScriptHTML, st.Style, st.World, st.Step, now(), st.ID)
	return err
}

// SetAnalysis stores what reading the script found. The title is only
// filled in when the writer left it blank. It writes nothing else, so a
// look picked while the script was being read is kept.
func (s *Store) SetAnalysis(ctx context.Context, storyID int64, title, logline, world string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET title = CASE WHEN trim(title) = '' THEN ? ELSE title END, logline = ?, world = ?, updated_at = ? WHERE id = ?`,
		title, logline, world, now(), storyID)
	return err
}

// SetStyle changes the story's look.
func (s *Store) SetStyle(ctx context.Context, storyID int64, style string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET style = ?, updated_at = ? WHERE id = ?`, style, now(), storyID)
	return err
}

// SetNarratorVoice sets the voice captions are read in.
func (s *Store) SetNarratorVoice(ctx context.Context, storyID int64, voice string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET narrator_voice = ?, updated_at = ? WHERE id = ?`, voice, now(), storyID)
	return err
}

// SetStoryModel records the model a story picked for a role; an empty
// model goes back to the default. Only this key of the map is written, so
// a job holding a stale copy of the story cannot undo another pick.
func (s *Store) SetStoryModel(ctx context.Context, storyID int64, role, model string) error {
	var err error
	if model == "" {
		_, err = s.db.ExecContext(ctx, `UPDATE stories SET models = json_remove(COALESCE(NULLIF(models, ''), '{}'), '$.' || ?), updated_at = ? WHERE id = ?`, role, now(), storyID)
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE stories SET models = json_set(COALESCE(NULLIF(models, ''), '{}'), '$.' || ?, ?), updated_at = ? WHERE id = ?`, role, model, now(), storyID)
	}
	return err
}

// SetStep raises the story's step (never lowers it) and touches updated_at.
func (s *Store) SetStep(ctx context.Context, storyID int64, step int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET step = MAX(step, ?), updated_at = ? WHERE id = ?`, step, now(), storyID)
	return err
}

// ResetStep lowers the step, for flows that invalidate later work.
func (s *Store) ResetStep(ctx context.Context, storyID int64, step int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET step = ?, updated_at = ? WHERE id = ?`, step, now(), storyID)
	return err
}

func (s *Store) Touch(ctx context.Context, storyID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stories SET updated_at = ? WHERE id = ?`, now(), storyID)
	return err
}

func (s *Store) DeleteStory(ctx context.Context, id int64) error {
	names, _ := s.imageNames(ctx, id)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM stories WHERE id = ?`, id); err != nil {
		return err
	}
	for _, n := range names {
		s.dropBlob(ctx, n)
	}
	return nil
}

// dropBlob removes an image and its thumbnail from the blob store; a
// missing object is not an error.
func (s *Store) dropBlob(ctx context.Context, name string) {
	_ = s.blobs.Delete(ctx, name)
	_ = s.blobs.Delete(ctx, ThumbName(name))
}

// ---------- characters ----------

const (
	ImagePending    = "pending"
	ImageGenerating = "generating"
	ImageReady      = "ready"
	ImageError      = "error"
)

type Character struct {
	ID          int64
	StoryID     int64
	Position    int
	Name        string
	Role        string
	Age         string
	Visual      string
	Wardrobe    string
	Items       string
	Personality string
	SheetImage  string
	SheetStatus string
	SheetError  string
	OriginID    int64 // the character this one was copied from (0 = an original); the registry groups by Origin()
	// Voice is the voice id the character speaks with; empty until cast.
	// Like the narrator's, it is written only by InsertCharacter and
	// SetCharacterVoice, never by UpdateCharacter, so a revision in flight
	// cannot overwrite a voice picked meanwhile.
	Voice string
}

// Origin is the lineage key: the id of the first appearance of this character.
func (c *Character) Origin() int64 {
	if c.OriginID != 0 {
		return c.OriginID
	}
	return c.ID
}

const charCols = `id, story_id, position, name, role, age, visual, wardrobe, items, personality, sheet_image, sheet_status, sheet_error, COALESCE(origin_id, 0), voice`

func scanChar(row scanner) (*Character, error) {
	var c Character
	if err := row.Scan(&c.ID, &c.StoryID, &c.Position, &c.Name, &c.Role, &c.Age, &c.Visual, &c.Wardrobe, &c.Items, &c.Personality, &c.SheetImage, &c.SheetStatus, &c.SheetError, &c.OriginID, &c.Voice); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &c, nil
}

func (s *Store) Characters(ctx context.Context, storyID int64) ([]*Character, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+charCols+` FROM characters WHERE story_id = ? ORDER BY position, id`, storyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Character
	for rows.Next() {
		c, err := scanChar(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Character(ctx context.Context, id int64) (*Character, error) {
	return scanChar(s.db.QueryRowContext(ctx, `SELECT `+charCols+` FROM characters WHERE id = ?`, id))
}

func (s *Store) InsertCharacter(ctx context.Context, c *Character) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO characters (story_id, position, name, role, age, visual, wardrobe, items, personality, sheet_image, sheet_status, sheet_error, origin_id, voice) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.StoryID, c.Position, c.Name, c.Role, c.Age, c.Visual, c.Wardrobe, c.Items, c.Personality, c.SheetImage, orDefault(c.SheetStatus, ImagePending), c.SheetError, nullable(c.OriginID), c.Voice)
	if err != nil {
		return err
	}
	c.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) UpdateCharacter(ctx context.Context, c *Character) error {
	_, err := s.db.ExecContext(ctx, `UPDATE characters SET position=?, name=?, role=?, age=?, visual=?, wardrobe=?, items=?, personality=?, sheet_image=?, sheet_status=?, sheet_error=?, origin_id=? WHERE id=?`,
		c.Position, c.Name, c.Role, c.Age, c.Visual, c.Wardrobe, c.Items, c.Personality, c.SheetImage, c.SheetStatus, c.SheetError, nullable(c.OriginID), c.ID)
	return err
}

// SetCharacterVoice sets the voice a character speaks with.
func (s *Store) SetCharacterVoice(ctx context.Context, id int64, voice string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE characters SET voice = ? WHERE id = ?`, voice, id)
	return err
}

func (s *Store) SetCharacterSheet(ctx context.Context, id int64, image, status, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE characters SET sheet_image=?, sheet_status=?, sheet_error=? WHERE id=?`, image, status, errMsg, id)
	return err
}

func (s *Store) DeleteCharacters(ctx context.Context, storyID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM refs WHERE story_id = ?`, storyID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM characters WHERE story_id = ?`, storyID)
	return err
}

// DeleteCharacter removes a character and its references; the blobs are
// reclaimed by the next Sweep.
func (s *Store) DeleteCharacter(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM refs WHERE character_id = ?`, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM characters WHERE id = ?`, id)
	return err
}

// ---------- pages ----------

type Line struct {
	Character string `json:"character"`
	Text      string `json:"text"`
}

type Panel struct {
	Number      int      `json:"number"`
	Shot        string   `json:"shot"`
	Setting     string   `json:"setting,omitempty"` // where the panel happens, so the art keeps its location
	Staging     string   `json:"staging,omitempty"` // who is where in that place (seats, vehicles, sides), so the art keeps its blocking
	Description string   `json:"description"`
	Characters  []string `json:"characters"`
	Props       []string `json:"props,omitempty"` // the story's props in the frame, by name, so the art draws them as designed
	Dialogue    []Line   `json:"dialogue"`
	Caption     string   `json:"caption"`
	SFX         string   `json:"sfx,omitempty"` // sound-effect lettering drawn into the art
}

type Page struct {
	ID          int64
	StoryID     int64
	Number      int
	Title       string
	Summary     string
	Panels      []Panel
	Image       string
	ImageStatus string
	ImageError  string
	// ReadingImage is the art the page's lines were read from; when it is
	// not Image any more (the page was redrawn) the lines are stale.
	// ReadingError is why the last reading failed. Both are written only
	// by ReplacePageLines and SetReadingError.
	ReadingImage string
	ReadingError string
	// ReadingVersion is how far the reading went: 1 = lettering read, 2 =
	// sound design done too (pipeline.ReadingVersion is what reading aloud
	// needs). Pages read before sound design are 1.
	ReadingVersion int
}

const pageCols = `id, story_id, number, title, summary, panels_json, image, image_status, image_error, reading_image, reading_error, reading_version`

func scanPage(row scanner) (*Page, error) {
	var p Page
	var panels string
	if err := row.Scan(&p.ID, &p.StoryID, &p.Number, &p.Title, &p.Summary, &panels, &p.Image, &p.ImageStatus, &p.ImageError, &p.ReadingImage, &p.ReadingError, &p.ReadingVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(panels), &p.Panels)
	return &p, nil
}

func (s *Store) Pages(ctx context.Context, storyID int64) ([]*Page, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pageCols+` FROM pages WHERE story_id = ? ORDER BY number, id`, storyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Page
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Page(ctx context.Context, id int64) (*Page, error) {
	return scanPage(s.db.QueryRowContext(ctx, `SELECT `+pageCols+` FROM pages WHERE id = ?`, id))
}

func (s *Store) InsertPage(ctx context.Context, p *Page) error {
	panels, _ := json.Marshal(orPanels(p.Panels))
	res, err := s.db.ExecContext(ctx, `INSERT INTO pages (story_id, number, title, summary, panels_json, image, image_status, image_error) VALUES (?,?,?,?,?,?,?,?)`,
		p.StoryID, p.Number, p.Title, p.Summary, string(panels), p.Image, orDefault(p.ImageStatus, ImagePending), p.ImageError)
	if err != nil {
		return err
	}
	p.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) UpdatePage(ctx context.Context, p *Page) error {
	panels, _ := json.Marshal(orPanels(p.Panels))
	_, err := s.db.ExecContext(ctx, `UPDATE pages SET number=?, title=?, summary=?, panels_json=?, image=?, image_status=?, image_error=? WHERE id=?`,
		p.Number, p.Title, p.Summary, string(panels), p.Image, p.ImageStatus, p.ImageError, p.ID)
	return err
}

func (s *Store) SetPageImage(ctx context.Context, id int64, image, status, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pages SET image=?, image_status=?, image_error=? WHERE id=?`, image, status, errMsg, id)
	return err
}

func (s *Store) DeletePages(ctx context.Context, storyID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pages WHERE story_id = ?`, storyID)
	return err
}

func orPanels(p []Panel) []Panel {
	if p == nil {
		return []Panel{}
	}
	return p
}

func nullable(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// ---------- jobs ----------

const (
	JobQueued  = "queued"
	JobRunning = "running"
	JobDone    = "done"
	JobError   = "error"
)

type Job struct {
	ID          int64
	StoryID     int64
	CharacterID int64 // 0 = a story-level job; otherwise the one character it works on
	PageID      int64 // a story-level job working on one page (revising its plan); 0 otherwise
	Kind        string
	Status      string
	Progress    int
	Total       int
	Message     string
	Error       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (j *Job) Running() bool { return j != nil && j.Status == JobRunning }

// Queued reports whether the job is waiting for its turn.
func (j *Job) Queued() bool { return j != nil && j.Status == JobQueued }

// Active is queued or running: the UI keeps polling while any job is active.
func (j *Job) Active() bool { return j.Queued() || j.Running() }

const jobCols = `id, story_id, COALESCE(character_id, 0), COALESCE(page_id, 0), kind, status, progress, total, message, error, created_at, updated_at`

func scanJob(row scanner) (*Job, error) {
	var j Job
	var c, u string
	if err := row.Scan(&j.ID, &j.StoryID, &j.CharacterID, &j.PageID, &j.Kind, &j.Status, &j.Progress, &j.Total, &j.Message, &j.Error, &c, &u); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	j.CreatedAt, j.UpdatedAt = parseTime(c), parseTime(u)
	return &j, nil
}

// CreateJob records a queued job; characterID 0 means story-level. StartJob
// flips it to running when the scheduler picks it up.
func (s *Store) CreateJob(ctx context.Context, storyID, characterID int64, kind, message string, total int) (*Job, error) {
	t := now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO jobs (story_id, character_id, kind, status, progress, total, message, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		storyID, nullable(characterID), kind, JobQueued, 0, total, message, t, t)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.Job(ctx, id)
}

// SetJobPage records the one page a story-level job works on, so the page
// can show it.
func (s *Store) SetJobPage(ctx context.Context, id, pageID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET page_id = ? WHERE id = ?`, nullable(pageID), id)
	return err
}

func (s *Store) Job(ctx context.Context, id int64) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
}

// LatestJob returns the most recent story-level job for a story, or nil.
func (s *Store) LatestJob(ctx context.Context, storyID int64) (*Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE story_id = ? AND character_id IS NULL ORDER BY id DESC LIMIT 1`, storyID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return j, err
}

// LatestCharacterJobs returns one job per character for the cards to show:
// the running one when there is one (a queued change behind it must not hide
// it), otherwise the character's most recent job (queued, done or failed).
func (s *Store) LatestCharacterJobs(ctx context.Context, storyID int64) (map[int64]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE story_id = ? AND character_id IS NOT NULL ORDER BY id DESC`, storyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		cur, seen := out[j.CharacterID]
		if !seen || (j.Running() && !cur.Running()) {
			out[j.CharacterID] = j
		}
	}
	return out, rows.Err()
}

// AnyRunning reports whether any job (story-level or per character) is
// queued or running for a story — what decides whether the step panel
// keeps polling.
func (s *Store) AnyRunning(ctx context.Context, storyID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE story_id = ? AND status IN (?, ?)`, storyID, JobRunning, JobQueued).Scan(&n)
	return n > 0, err
}

// StartJob marks a queued job running and restarts its clock.
func (s *Store) StartJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status=?, created_at=?, updated_at=? WHERE id=?`, JobRunning, now(), now(), id)
	return err
}

func (s *Store) UpdateJob(ctx context.Context, id int64, progress, total int, message string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET progress=?, total=?, message=?, updated_at=? WHERE id=?`, progress, total, message, now(), id)
	return err
}

func (s *Store) FinishJob(ctx context.Context, id int64, errMsg string) error {
	status := JobDone
	if errMsg != "" {
		status = JobError
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status=?, error=?, updated_at=? WHERE id=?`, status, errMsg, now(), id)
	return err
}

// FailRunningJobs marks jobs left queued or running by a previous process
// as failed: the queue lives in memory and did not survive.
func (s *Store) FailRunningJobs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status=?, error=?, updated_at=? WHERE status IN (?, ?)`, JobError, "interrupted by a server restart", now(), JobRunning, JobQueued)
	return err
}

// ---------- images ----------

// ThumbWidth is the width of the JPEG thumbnail written beside every image;
// grids and covers load that instead of the multi-megabyte original.
const ThumbWidth = 640

// ThumbName is the blob name of an image's thumbnail.
func ThumbName(name string) string { return name + ".thumb.jpg" }

// SaveImage stores an image (and its thumbnail) owned by a story and
// returns its name.
func (s *Store) SaveImage(ctx context.Context, storyID int64, ext string, data []byte) (string, error) {
	return s.save(ctx, storyID, ext, data, true)
}

// SaveAudio stores a narration clip owned by a story. It lives with the
// images: same ownership check, same garbage collector.
func (s *Store) SaveAudio(ctx context.Context, storyID int64, ext string, data []byte) (string, error) {
	return s.save(ctx, storyID, ext, data, false)
}

func (s *Store) save(ctx context.Context, storyID int64, ext string, data []byte, thumb bool) (string, error) {
	name := randomHex(12) + "." + ext
	if err := s.blobs.Put(ctx, name, data); err != nil {
		return "", err
	}
	if thumb {
		if t, err := makeThumb(data); err == nil {
			_ = s.blobs.Put(ctx, ThumbName(name), t)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO images (name, story_id) VALUES (?, ?)`, name, storyID); err != nil {
		return "", err
	}
	return name, nil
}

// ImageOwner returns the story that owns an image name, or ErrNotFound.
func (s *Store) ImageOwner(ctx context.Context, name string) (int64, error) {
	if strings.ContainsAny(name, "/\\") || name == "" {
		return 0, ErrNotFound
	}
	var storyID int64
	if err := s.db.QueryRowContext(ctx, `SELECT story_id FROM images WHERE name = ?`, name).Scan(&storyID); err != nil {
		return 0, ErrNotFound
	}
	return storyID, nil
}

// ErrInvalidImage indicates an uploaded file could not be decoded as a bounded image.
var ErrInvalidImage = errors.New("not a readable image")

const (
	maxImageSide   = 8192
	maxImagePixels = 36_000_000
)

// CheckImageBounds inspects an image header without decoding pixels so a
// compressed decompression bomb cannot exhaust container memory.
func CheckImageBounds(data []byte) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return fmt.Errorf("empty image")
	}
	if cfg.Width > maxImageSide || cfg.Height > maxImageSide || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return fmt.Errorf("image dimensions %dx%d exceed limit", cfg.Width, cfg.Height)
	}
	return nil
}

func makeThumb(data []byte) ([]byte, error) {
	if err := CheckImageBounds(data); err != nil {
		return nil, err
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	if b.Dx() <= ThumbWidth {
		var buf bytes.Buffer
		err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 82})
		return buf.Bytes(), err
	}
	h := b.Dy() * ThumbWidth / b.Dx()
	dst := image.NewRGBA(image.Rect(0, 0, ThumbWidth, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ReadImage returns the bytes of an image by name.
func (s *Store) ReadImage(ctx context.Context, name string) ([]byte, error) {
	if _, err := s.ImageOwner(ctx, name); err != nil {
		return nil, err
	}
	return s.blobs.Get(ctx, name)
}

// ReadThumb returns the thumbnail's bytes, falling back to the original.
func (s *Store) ReadThumb(ctx context.Context, name string) ([]byte, string, error) {
	if _, err := s.ImageOwner(ctx, name); err != nil {
		return nil, "", err
	}
	if b, err := s.blobs.Get(ctx, ThumbName(name)); err == nil {
		return b, ThumbName(name), nil
	}
	b, err := s.blobs.Get(ctx, name)
	return b, name, err
}

// ImageNames lists every stored image name (for migrations).
func (s *Store) ImageNames(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM images ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Sweep is the garbage collector: it deletes every image (and narration
// clip) the story owns that no character sheet, concept art, page, reference or read
// line points at any more (art that was redrawn, references removed with
// their character, clips of a line re-read or re-voiced), and returns how
// many were reclaimed. storyID 0 sweeps every story.
func (s *Store) Sweep(ctx context.Context, storyID int64) (int, error) {
	q := `SELECT name FROM images i
		WHERE NOT EXISTS (SELECT 1 FROM characters c WHERE c.sheet_image = i.name)
		  AND NOT EXISTS (SELECT 1 FROM elements e WHERE e.art_image = i.name)
		  AND NOT EXISTS (SELECT 1 FROM pages p WHERE p.image = i.name)
		  AND NOT EXISTS (SELECT 1 FROM refs r WHERE r.image = i.name)
		  AND NOT EXISTS (SELECT 1 FROM page_lines l WHERE l.audio = i.name)`
	args := []any{}
	if storyID != 0 {
		q += ` AND i.story_id = ?`
		args = append(args, storyID)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	var orphans []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return 0, err
		}
		orphans = append(orphans, n)
	}
	rows.Close()
	for _, n := range orphans {
		s.dropBlob(ctx, n)
		if _, err := s.db.ExecContext(ctx, `DELETE FROM images WHERE name = ?`, n); err != nil {
			return 0, err
		}
	}
	return len(orphans), nil
}

func (s *Store) imageNames(ctx context.Context, storyID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM images WHERE story_id = ?`, storyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ---------- reference images ----------

// Ref is a writer-supplied reference image: a photo, sketch, outfit or prop
// the character (or the whole cast, while unassigned) should look like.
type Ref struct {
	ID          int64
	StoryID     int64
	CharacterID int64 // 0 = not assigned to a character yet
	Image       string
	Filename    string
	Note        string
	CreatedAt   time.Time
}

const refCols = `id, story_id, COALESCE(character_id, 0), image, filename, note, created_at`

func scanRef(row scanner) (*Ref, error) {
	var r Ref
	var c string
	if err := row.Scan(&r.ID, &r.StoryID, &r.CharacterID, &r.Image, &r.Filename, &r.Note, &c); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.CreatedAt = parseTime(c)
	return &r, nil
}

// InsertRef stores an uploaded reference. The bytes are normalized to a
// PNG no larger than maxSide on the long edge so every downstream call
// speaks one format and storage stays small.
func (s *Store) InsertRef(ctx context.Context, storyID, characterID int64, filename, note string, data []byte, maxSide int) (*Ref, error) {
	normalized, err := NormalizeImage(data, maxSide)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (PNG, JPEG, GIF or WebP)", filename, ErrInvalidImage)
	}
	name, err := s.SaveImage(ctx, storyID, "png", normalized)
	if err != nil {
		return nil, err
	}
	var cid any
	if characterID != 0 {
		cid = characterID
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO refs (story_id, character_id, image, filename, note, created_at) VALUES (?,?,?,?,?,?)`,
		storyID, cid, name, filename, note, now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.Ref(ctx, id)
}

func (s *Store) Ref(ctx context.Context, id int64) (*Ref, error) {
	return scanRef(s.db.QueryRowContext(ctx, `SELECT `+refCols+` FROM refs WHERE id = ?`, id))
}

// Refs lists a story's references, unassigned first, oldest first.
func (s *Store) Refs(ctx context.Context, storyID int64) ([]*Ref, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+refCols+` FROM refs WHERE story_id = ? ORDER BY id`, storyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Ref
	for rows.Next() {
		r, err := scanRef(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AssignRef attaches a reference to a character (0 detaches it).
func (s *Store) AssignRef(ctx context.Context, refID, characterID int64) error {
	var cid any
	if characterID != 0 {
		cid = characterID
	}
	_, err := s.db.ExecContext(ctx, `UPDATE refs SET character_id = ? WHERE id = ?`, cid, refID)
	return err
}

func (s *Store) DeleteRef(ctx context.Context, id int64) error {
	r, err := s.Ref(ctx, id)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM refs WHERE id = ?`, id); err != nil {
		return err
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM images WHERE name = ?`, r.Image)
	s.dropBlob(ctx, r.Image)
	return nil
}

// NormalizeImage decodes any supported image and re-encodes it as PNG,
// downscaling so the longer side is at most maxSide pixels.
func NormalizeImage(data []byte, maxSide int) ([]byte, error) {
	if err := CheckImageBounds(data); err != nil {
		return nil, err
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return nil, fmt.Errorf("empty image")
	}
	if w > maxSide || h > maxSide {
		if w >= h {
			h = h * maxSide / w
			w = maxSide
		} else {
			w = w * maxSide / h
			h = maxSide
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
		src = dst
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------- cast registry ----------

// LibraryEntry is a character together with the story it appears in.
type LibraryEntry struct {
	Character *Character
	Story     *Story
}

// Library lists every character across a user's stories, newest first.
// The registry view groups them by Character.Origin().
func (s *Store) Library(ctx context.Context, userID int64) ([]LibraryEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.story_id, c.position, c.name, c.role, c.age, c.visual, c.wardrobe, c.items, c.personality, c.sheet_image, c.sheet_status, c.sheet_error, COALESCE(c.origin_id, 0), c.voice,
		s.id, s.user_id, s.title, s.logline, s.script, s.script_html, s.style, s.world, s.step, s.narrator_voice, s.created_at, s.updated_at
		FROM characters c JOIN stories s ON s.id = c.story_id
		WHERE s.user_id = ? ORDER BY c.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibraryEntry
	for rows.Next() {
		var c Character
		var st Story
		var created, updated string
		if err := rows.Scan(&c.ID, &c.StoryID, &c.Position, &c.Name, &c.Role, &c.Age, &c.Visual, &c.Wardrobe, &c.Items, &c.Personality, &c.SheetImage, &c.SheetStatus, &c.SheetError, &c.OriginID, &c.Voice,
			&st.ID, &st.UserID, &st.Title, &st.Logline, &st.Script, &st.ScriptHTML, &st.Style, &st.World, &st.Step, &st.NarratorVoice, &created, &updated); err != nil {
			return nil, err
		}
		st.CreatedAt, st.UpdatedAt = parseTime(created), parseTime(updated)
		out = append(out, LibraryEntry{Character: &c, Story: &st})
	}
	return out, rows.Err()
}

// LinkCharacter makes dst the same character as src: it copies the look,
// the voice, the references and the finished sheet (files are duplicated so deleting
// either story leaves the other whole) and records the lineage.
func (s *Store) LinkCharacter(ctx context.Context, dst, src *Character) error {
	dst.Age, dst.Visual, dst.Wardrobe, dst.Items, dst.Personality = src.Age, src.Visual, src.Wardrobe, src.Items, src.Personality
	if dst.Role == "" {
		dst.Role = src.Role
	}
	dst.OriginID = src.Origin()
	dst.SheetImage, dst.SheetStatus, dst.SheetError = "", ImagePending, ""
	if src.SheetStatus == ImageReady && src.SheetImage != "" {
		name, err := s.copyImage(ctx, src.SheetImage, dst.StoryID)
		if err != nil {
			return err
		}
		dst.SheetImage, dst.SheetStatus = name, ImageReady
	}
	if err := s.UpdateCharacter(ctx, dst); err != nil {
		return err
	}
	if src.Voice != "" {
		if err := s.SetCharacterVoice(ctx, dst.ID, src.Voice); err != nil {
			return err
		}
		dst.Voice = src.Voice
	}
	refs, err := s.Refs(ctx, src.StoryID)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if r.CharacterID != src.ID {
			continue
		}
		name, err := s.copyImage(ctx, r.Image, dst.StoryID)
		if err != nil {
			continue
		}
		_, _ = s.db.ExecContext(ctx, `INSERT INTO refs (story_id, character_id, image, filename, note, created_at) VALUES (?,?,?,?,?,?)`,
			dst.StoryID, dst.ID, name, r.Filename, r.Note, now())
	}
	return nil
}

// copyImage duplicates a stored image (thumbnail regenerated) under a new
// name owned by another story.
func (s *Store) copyImage(ctx context.Context, name string, storyID int64) (string, error) {
	data, err := s.ReadImage(ctx, name)
	if err != nil {
		return "", err
	}
	ext := strings.TrimPrefix(filepath.Ext(name), ".")
	if ext == "" {
		ext = "png"
	}
	return s.SaveImage(ctx, storyID, ext, data)
}

// ---------- read-aloud lines ----------

// LineBox is a rectangle in fractions of the page (0..1).
type LineBox struct {
	X1 float64 `json:"x1"`
	Y1 float64 `json:"y1"`
	X2 float64 `json:"x2"`
	Y2 float64 `json:"y2"`
}

// LineWord is one lettered word: where it is drawn and, once voiced, when
// it is said in the line's clip (seconds).
type LineWord struct {
	Text  string  `json:"text"`
	Box   LineBox `json:"box"`
	Tag   string  `json:"tag,omitempty"` // performed as this vocal (an ElevenLabs audio tag) instead of said
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// PageLine is one balloon, caption or title of a drawn page, in reading
// order, with its narration clip once voiced.
type PageLine struct {
	ID      int64
	PageID  int64
	Seq     int
	Kind    string // bubble, caption, title, sfx
	Speaker string // a character's name; "" is the narrator
	Text    string
	Box     LineBox
	Words   []LineWord
	Exact   bool   // word boxes measured from the ink, not estimated
	Voice   string // the voice the clip was made with
	Audio   string // the clip's blob name; "" until voiced
	// Sound, when set, makes the line a sound effect of that description,
	// Seconds long, rather than something said.
	Sound   string
	Seconds float64
	// Delivery is how a spoken line is said, as an ElevenLabs audio tag
	// ("whispers", "excited"); empty is the voice's own read.
	Delivery string
	// Direction is the writer's last note for this line, kept to show it.
	Direction string
	// Error is why the clip could not be made. A failed line is settled —
	// the page plays without it — until someone retries or adjusts it.
	Error string
}

const lineCols = `id, page_id, seq, kind, speaker, text, box_json, words_json, exact, voice, audio, sound, seconds, delivery, direction, error`

func scanLine(row scanner) (*PageLine, error) {
	var l PageLine
	var box, words string
	if err := row.Scan(&l.ID, &l.PageID, &l.Seq, &l.Kind, &l.Speaker, &l.Text, &box, &words, &l.Exact, &l.Voice, &l.Audio, &l.Sound, &l.Seconds, &l.Delivery, &l.Direction, &l.Error); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(box), &l.Box)
	_ = json.Unmarshal([]byte(words), &l.Words)
	return &l, nil
}

// PageLines lists a page's lines in reading order.
func (s *Store) PageLines(ctx context.Context, pageID int64) ([]*PageLine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+lineCols+` FROM page_lines WHERE page_id = ? ORDER BY seq`, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*PageLine
	for rows.Next() {
		l, err := scanLine(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// StoryLines lists every page's lines, keyed by page id.
func (s *Store) StoryLines(ctx context.Context, storyID int64) (map[int64][]*PageLine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+prefixed("l", lineCols)+` FROM page_lines l JOIN pages p ON p.id = l.page_id WHERE p.story_id = ? ORDER BY l.page_id, l.seq`, storyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]*PageLine{}
	for rows.Next() {
		l, err := scanLine(rows)
		if err != nil {
			return nil, err
		}
		out[l.PageID] = append(out[l.PageID], l)
	}
	return out, rows.Err()
}

func prefixed(alias, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, p := range parts {
		parts[i] = alias + "." + p
	}
	return strings.Join(parts, ", ")
}

// ReplacePageLines stores a fresh reading of a page drawn as image, at a
// reading version: the old lines go (clips no line keeps are reclaimed by
// the next Sweep) and the page remembers which art it was read from.
func (s *Store) ReplacePageLines(ctx context.Context, pageID int64, image string, version int, lines []*PageLine) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_lines WHERE page_id = ?`, pageID); err != nil {
		return err
	}
	for i, l := range lines {
		box, _ := json.Marshal(l.Box)
		words, _ := json.Marshal(orWords(l.Words))
		res, err := tx.ExecContext(ctx, `INSERT INTO page_lines (page_id, seq, kind, speaker, text, box_json, words_json, exact, voice, audio, sound, seconds, delivery, direction, error) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			pageID, i, l.Kind, l.Speaker, l.Text, string(box), string(words), l.Exact, l.Voice, l.Audio, l.Sound, l.Seconds, l.Delivery, l.Direction, l.Error)
		if err != nil {
			return err
		}
		l.ID, _ = res.LastInsertId()
		l.PageID, l.Seq = pageID, i
	}
	if _, err := tx.ExecContext(ctx, `UPDATE pages SET reading_image = ?, reading_version = ?, reading_error = '' WHERE id = ?`, image, version, pageID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetLineBoxes stores where a page's lines sit on its art — each line's
// box, its words' boxes and whether they were measured from the ink —
// keeping everything else (text, clips, timings), and moves the page's
// reading to a version.
func (s *Store) SetLineBoxes(ctx context.Context, pageID int64, version int, lines []*PageLine) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, l := range lines {
		box, _ := json.Marshal(l.Box)
		words, _ := json.Marshal(orWords(l.Words))
		if _, err := tx.ExecContext(ctx, `UPDATE page_lines SET box_json = ?, words_json = ?, exact = ? WHERE id = ? AND page_id = ?`, string(box), string(words), l.Exact, l.ID, pageID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE pages SET reading_version = ? WHERE id = ?`, version, pageID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetLineAudio records a line's clip, the voice it was made with and the
// words with their timings, and clears any earlier failure.
func (s *Store) SetLineAudio(ctx context.Context, lineID int64, voice, audio string, words []LineWord) error {
	b, _ := json.Marshal(orWords(words))
	_, err := s.db.ExecContext(ctx, `UPDATE page_lines SET voice = ?, audio = ?, words_json = ?, error = '' WHERE id = ?`, voice, audio, string(b), lineID)
	return err
}

// SetLineError records why a line's clip could not be made.
func (s *Store) SetLineError(ctx context.Context, lineID int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE page_lines SET error = ? WHERE id = ?`, msg, lineID)
	return err
}

// ClearLineErrorsLike makes due again a page's lines that failed with an
// error holding the given text.
func (s *Store) ClearLineErrorsLike(ctx context.Context, pageID int64, text string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE page_lines SET error = '' WHERE page_id = ? AND instr(error, ?) > 0`, pageID, text)
	return err
}

// ClearLineErrors makes a page's failed lines due again (a retry).
func (s *Store) ClearLineErrors(ctx context.Context, pageID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE page_lines SET error = '' WHERE page_id = ?`, pageID)
	return err
}

// PageLine loads one line.
func (s *Store) PageLine(ctx context.Context, id int64) (*PageLine, error) {
	l, err := scanLine(s.db.QueryRowContext(ctx, `SELECT `+lineCols+` FROM page_lines WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return l, err
}

// SetReadingError records why a page could not be read aloud.
func (s *Store) SetReadingError(ctx context.Context, pageID int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pages SET reading_error = ? WHERE id = ?`, msg, pageID)
	return err
}

func orWords(w []LineWord) []LineWord {
	if w == nil {
		return []LineWord{}
	}
	return w
}
