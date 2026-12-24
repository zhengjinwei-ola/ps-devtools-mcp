package testlab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/olaola-chat/ps-devtools-mcp/internal/redact"
)

var (
	ErrInvalidBot    = errors.New("invalid_bot")
	ErrStaleRevision = errors.New("stale_revision")
	ErrBotConflict   = errors.New("bot_conflict")
	ErrUIDMismatch   = errors.New("uid_mismatch")
	ErrSession       = errors.New("session_required")
)

const botPageSize = 16

type Bot struct {
	UID      string   `json:"uid"`
	Alias    string   `json:"alias,omitempty"`
	Tags     []string `json:"tags"`
	Note     string   `json:"note"`
	Revision uint64   `json:"revision"`
	LeaseRun string   `json:"lease_run,omitempty"`
	*BotSample
}

type BotSample struct {
	SampledAt time.Time `json:"sampled_at"`
	Nickname  string    `json:"nickname,omitempty"`
	BigAreaID *uint64   `json:"bigarea_id,omitempty"`
	Balance   *string   `json:"balance,omitempty"`
	CPStatus  string    `json:"cp_status,omitempty"`
}

type BotSampler interface {
	SampleBots(context.Context, []string) (map[string]BotSample, error)
}

type ListBotsInput struct {
	Q       string `json:"q,omitempty"`
	Tag     string `json:"tag,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
	Free    bool   `json:"free,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

type BotPage struct {
	Items      []Bot  `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type EditBotInput struct {
	UID      string   `json:"uid,omitempty"`
	Revision uint64   `json:"revision,omitempty"`
	Alias    string   `json:"alias,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Note     string   `json:"note,omitempty"`
}

type botScanner interface{ Scan(...any) error }

const botFields = "uid, alias, tags, note, revision, lease_run"

func scanBot(row botScanner) (Bot, error) {
	var bot Bot
	var uid uint64
	var tags []byte
	var alias, lease sql.NullString
	if err := row.Scan(&uid, &alias, &tags, &bot.Note, &bot.Revision, &lease); err != nil {
		return Bot{}, err
	}
	if err := json.Unmarshal(tags, &bot.Tags); err != nil {
		return Bot{}, err
	}
	bot.UID, bot.Alias, bot.LeaseRun = strconv.FormatUint(uid, 10), alias.String, lease.String
	return bot, nil
}

var phoneLike = regexp.MustCompile(`[0-9](?:[ ().-]*[0-9]){5,}`)
var opaqueLike = regexp.MustCompile(`[a-zA-Z0-9_-]{24,}`)

func safeText(value string, max int) bool {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > max || redact.Text(value) != value ||
		phoneLike.MatchString(value) || opaqueLike.MatchString(value) {
		return false
	}
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && !strings.ContainsRune(" _-.,()，。－（）", r) {
			return false
		}
	}
	return true
}

func botMetadata(input EditBotInput) (string, []byte, string, error) {
	alias, note := strings.TrimSpace(input.Alias), strings.TrimSpace(input.Note)
	if !safeText(alias, 48) || !safeText(note, 160) || len(input.Tags) > 16 {
		return "", nil, "", ErrInvalidBot
	}
	seen := make(map[string]bool)
	tags := make([]string, 0, len(input.Tags))
	for _, raw := range input.Tags {
		tag := strings.TrimSpace(raw)
		if tag == "" || !safeText(tag, 24) || seen[tag] {
			return "", nil, "", ErrInvalidBot
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	encoded, err := json.Marshal(tags)
	return alias, encoded, note, err
}

func parseBotUID(value string) (uint64, error) {
	uid, err := strconv.ParseUint(value, 10, 64)
	if err != nil || uid == 0 || strconv.FormatUint(uid, 10) != value {
		return 0, ErrInvalidBot
	}
	return uid, nil
}

// ConfigureBotSampler supplies the approved read-only source before serving.
func (s *Store) ConfigureBotSampler(sampler BotSampler) {
	s.botSampler = sampler
}

func (s *Store) ListBots(ctx context.Context, input ListBotsInput) (BotPage, error) {
	var cursor uint64
	if input.Cursor != "" {
		var err error
		cursor, err = parseBotUID(input.Cursor)
		if err != nil {
			return BotPage{}, err
		}
	}
	query := strings.TrimSpace(input.Q)
	if _, err := parseBotUID(query); err != nil && !safeText(query, 48) {
		return BotPage{}, ErrInvalidBot
	}
	if !safeText(input.Tag, 24) {
		return BotPage{}, ErrInvalidBot
	}
	statement := "SELECT " + botFields + " FROM ps_devtools_lab_bot WHERE uid > ?"
	args := []any{cursor}
	if input.Free {
		statement += " AND lease_run IS NULL"
	}
	if input.Tag != "" {
		statement += " AND JSON_CONTAINS(tags, JSON_QUOTE(?))"
		args = append(args, input.Tag)
	}
	if query != "" && !input.Refresh {
		statement += " AND (CAST(uid AS CHAR) = ? OR LOCATE(?, alias) > 0)"
		args = append(args, query, query)
	}
	rows, err := s.db.QueryContext(ctx, statement+" ORDER BY uid LIMIT 17", args...)
	if err != nil {
		return BotPage{}, ErrUnavailable
	}
	page := BotPage{Items: make([]Bot, 0, botPageSize)}
	for rows.Next() {
		if len(page.Items) == botPageSize {
			page.NextCursor = page.Items[botPageSize-1].UID
			break
		}
		bot, err := scanBot(rows)
		if err != nil {
			rows.Close()
			return BotPage{}, ErrUnavailable
		}
		page.Items = append(page.Items, bot)
	}
	if err := rows.Close(); err != nil || rows.Err() != nil {
		return BotPage{}, ErrUnavailable
	}
	if !input.Refresh || len(page.Items) == 0 {
		return page, nil
	}
	uids := make([]string, len(page.Items))
	for i, bot := range page.Items {
		uids[i] = bot.UID
	}
	var samples map[string]BotSample
	if s.botSampler != nil {
		samples, err = s.botSampler.SampleBots(ctx, uids)
		if err != nil {
			return BotPage{}, ErrUnavailable
		}
	}
	items := page.Items[:0]
	for _, bot := range page.Items {
		nickname := ""
		if sample, ok := samples[bot.UID]; ok {
			if !safeText(sample.Nickname, 48) {
				sample.Nickname = ""
			}
			nickname = sample.Nickname
			bot.BotSample = &sample
		}
		if query == "" || query == bot.UID || strings.Contains(strings.ToLower(bot.Alias), strings.ToLower(query)) ||
			strings.Contains(strings.ToLower(nickname), strings.ToLower(query)) {
			items = append(items, bot)
		}
	}
	page.Items = items
	return page, nil
}

func (s *Store) EditBot(ctx context.Context, input EditBotInput) (Bot, error) {
	uid, err := parseBotUID(input.UID)
	if err != nil || input.Revision == 0 {
		return Bot{}, ErrInvalidBot
	}
	alias, tags, note, err := botMetadata(input)
	if err != nil {
		return Bot{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Bot{}, ErrUnavailable
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE ps_devtools_lab_bot SET alias=NULLIF(?,''), tags=?, note=?, revision=revision+1 WHERE uid=? AND revision=?`,
		alias, string(tags), note, uid, input.Revision)
	if err != nil {
		return Bot{}, botWriteError(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Bot{}, ErrUnavailable
	}
	if affected != 1 {
		return Bot{}, ErrStaleRevision
	}
	bot, err := scanBot(tx.QueryRowContext(ctx, "SELECT "+botFields+" FROM ps_devtools_lab_bot WHERE uid=?", uid))
	if err != nil || tx.Commit() != nil {
		return Bot{}, ErrUnavailable
	}
	return bot, nil
}

// RegisterBot receives an identity already verified by the enrollment service.
func (s *Store) RegisterBot(ctx context.Context, uid uint64, key [32]byte, generation uint64, input EditBotInput) (Bot, error) {
	if uid == 0 || input.UID != "" || input.Revision != 0 || key == [32]byte{} {
		return Bot{}, ErrInvalidBot
	}
	alias, tags, note, err := botMetadata(input)
	if err != nil {
		return Bot{}, err
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	if s.legacyGeneration[uid] != generation {
		return Bot{}, ErrSession
	}
	if _, busy := s.legacy[uid]; busy {
		return Bot{}, ErrBotBusy
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Bot{}, ErrUnavailable
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO ps_devtools_lab_bot (uid,account_key,alias,tags,note) VALUES (?,?,NULLIF(?,''),?,?)`,
		uid, key[:], alias, string(tags), note); err != nil {
		return Bot{}, botWriteError(err)
	}
	bot, err := scanBot(tx.QueryRowContext(ctx, "SELECT "+botFields+" FROM ps_devtools_lab_bot WHERE uid=?", uid))
	if err != nil || tx.Commit() != nil {
		return Bot{}, ErrUnavailable
	}
	return bot, nil
}

func botWriteError(err error) error {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return ErrBotConflict
	}
	return ErrUnavailable
}

// BeginLegacyLogin excludes lease creation until the server resolves the UID.
func (s *Store) BeginLegacyLogin(ctx context.Context, key [32]byte) (release func(), err error) {
	s.gate.Lock()
	var lease sql.NullString
	err = s.db.QueryRowContext(ctx, "SELECT lease_run FROM ps_devtools_lab_bot WHERE account_key=?", key[:]).Scan(&lease)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.gate.Unlock()
		return nil, ErrUnavailable
	}
	if lease.Valid {
		s.gate.Unlock()
		return nil, ErrBotBusy
	}
	return s.gate.Unlock, nil
}

// LegacyLoginGeneration verifies the resolved UID while BeginLegacyLogin holds the gate.
func (s *Store) LegacyLoginGeneration(ctx context.Context, uid uint64, key [32]byte) (uint64, error) {
	if _, busy := s.legacy[uid]; busy {
		return 0, ErrBotBusy
	}
	var lease sql.NullString
	var stored []byte
	err := s.db.QueryRowContext(ctx, "SELECT lease_run, account_key FROM ps_devtools_lab_bot WHERE uid=?", uid).Scan(&lease, &stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, ErrUnavailable
	}
	if lease.Valid {
		return 0, ErrBotBusy
	}
	if err == nil && string(stored) != string(key[:]) {
		return 0, ErrUIDMismatch
	}
	return s.legacyGeneration[uid], nil
}

// LegacyLoginSessionCurrent must run while BeginLegacyLogin holds the gate.
func (s *Store) LegacyLoginSessionCurrent(uid, generation uint64) bool {
	return s.legacyGeneration[uid] == generation
}

// BeginLegacyApp pins an old session's UID until the request has returned.
func (s *Store) BeginLegacyApp(ctx context.Context, uid, generation uint64) (func(), error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	if s.legacyGeneration[uid] != generation {
		return nil, ErrSession
	}
	if _, busy := s.legacy[uid]; busy {
		return nil, ErrBotBusy
	}
	var lease sql.NullString
	err := s.db.QueryRowContext(ctx, "SELECT lease_run FROM ps_devtools_lab_bot WHERE uid=?", uid).Scan(&lease)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnavailable
	}
	if lease.Valid {
		return nil, ErrBotBusy
	}
	if s.legacy == nil {
		s.legacy = make(map[uint64]struct{})
	}
	s.legacy[uid] = struct{}{}
	return func() {
		s.gate.Lock()
		delete(s.legacy, uid)
		s.gate.Unlock()
	}, nil
}

func (s *Store) invalidateLegacy(uids []uint64) {
	if s.legacyGeneration == nil {
		s.legacyGeneration = make(map[uint64]uint64)
	}
	for _, uid := range uids {
		s.legacyGeneration[uid]++
	}
}

// CheckLabAccount compares login material against the leased account before transport.
func (s *Store) CheckLabAccount(ctx context.Context, uid uint64, runID string, key [32]byte) error {
	var lease sql.NullString
	var stored []byte
	err := s.db.QueryRowContext(ctx, "SELECT lease_run, account_key FROM ps_devtools_lab_bot WHERE uid=?", uid).Scan(&lease, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUIDMismatch
	}
	if err != nil {
		return ErrUnavailable
	}
	if string(stored) != string(key[:]) {
		return ErrUIDMismatch
	}
	if !lease.Valid || lease.String != runID {
		return ErrBotBusy
	}
	return nil
}
