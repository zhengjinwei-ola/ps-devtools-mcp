package testlab

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestBotListBoundsRefresh(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{"uid", "alias", "tags", "note", "revision", "lease_run"})
	for uid := 1; uid <= 17; uid++ {
		rows.AddRow(uid, nil, `[]`, "", 1, nil)
	}
	mock.ExpectQuery(regexp.QuoteMeta("WHERE uid > ? AND lease_run IS NULL ORDER BY uid LIMIT 17")).
		WithArgs(0).WillReturnRows(rows)
	store := &Store{db: db}
	store.ConfigureBotSampler(botSamplerFunc(func(_ context.Context, uids []string) (map[string]BotSample, error) {
		if len(uids) != 16 || uids[15] != strconv.Itoa(16) {
			t.Fatalf("refresh UIDs = %v", uids)
		}
		area := uint64(3)
		return map[string]BotSample{"1": {Nickname: "role 1", BigAreaID: &area}, "2": {Nickname: "role 2"}}, nil
	}))
	page, err := store.ListBots(context.Background(), ListBotsInput{Free: true, Refresh: true})
	if err != nil || len(page.Items) != 16 || page.NextCursor != "16" {
		t.Fatalf("page = %+v, err = %v", page, err)
	}
	if page.Items[0].BigAreaID == nil || *page.Items[0].BigAreaID != 3 ||
		page.Items[1].BotSample == nil || page.Items[1].BigAreaID != nil || page.Items[2].BotSample != nil {
		t.Fatalf("samples = %+v", page.Items[:3])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type botSamplerFunc func(context.Context, []string) (map[string]BotSample, error)

func (f botSamplerFunc) SampleBots(ctx context.Context, uids []string) (map[string]BotSample, error) {
	return f(ctx, uids)
}

func TestBotEditChecksRevisionAndRejectsSecrets(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{db: db}
	if _, err := store.EditBot(context.Background(), EditBotInput{UID: "42", Revision: 1, Note: "token=pretend"}); !errors.Is(err, ErrInvalidBot) {
		t.Fatalf("secret metadata: %v", err)
	}
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE ps_devtools_lab_bot").WithArgs("new", `[]`, "", 42, 1).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	if _, err := store.EditBot(context.Background(), EditBotInput{UID: "42", Revision: 1, Alias: "new"}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale edit: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLabLegacyAppPinsUIDAndRejectsRevokedGeneration(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{db: db}
	mock.ExpectQuery("SELECT lease_run FROM ps_devtools_lab_bot").WithArgs(42).
		WillReturnRows(sqlmock.NewRows([]string{"lease_run"}).AddRow(nil))
	ctx := context.Background()
	release, err := store.BeginLegacyApp(ctx, 42, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginLegacyApp(ctx, 42, 0); !errors.Is(err, ErrBotBusy) {
		t.Fatalf("concurrent old request: %v", err)
	}
	release()
	store.gate.Lock()
	store.invalidateLegacy([]uint64{42})
	store.gate.Unlock()
	if _, err := store.BeginLegacyApp(ctx, 42, 0); !errors.Is(err, ErrSession) {
		t.Fatalf("revoked old session: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
