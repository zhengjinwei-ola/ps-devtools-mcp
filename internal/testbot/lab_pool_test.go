package testbot

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

func TestLabPoolRejectsRevokedOrUnverifiedMobile(t *testing.T) {
	const mobile = "5550100001"
	ranges, err := ParsePreflightRanges(`[{"prefix":"55501000","from":1,"to":3}]`)
	if err != nil {
		t.Fatal(err)
	}
	run, err := NewDevMobileRun(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("authorization contacted the App")
		return nil, nil
	})}, "99", ranges, "1234", "")
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("test-only-key-aaaaaaaaaaaaaaaaaa")
	if err := run.ConfigureLab(&testlab.Store{}, key, "+99", "05550100002"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := run.AuthorizeLabLogin(ctx, mobile); err != nil {
		t.Fatalf("authorized mobile: %v", err)
	}
	if _, err := run.AuthorizeLabLogin(ctx, "5550100002"); !errors.Is(err, testlab.ErrBotConflict) {
		t.Fatalf("fixed mobile: %v", err)
	}
	if _, err := run.RegisterLabBot(ctx, "unverified", testlab.EditBotInput{}); !errors.Is(err, testlab.ErrSession) {
		t.Fatalf("unverified bot: %v", err)
	}
	run.labAccounts["verified"] = labAccount{mobile: mobile, key: labAccountIndex(key, "99", mobile)}
	run.identities["verified"] = Identity{UID: 42, Token: "synthetic-token"}
	ctx = runtimeconfig.Bind(ctx, runtimeconfig.Snapshot{Settings: runtimeconfig.Settings{TestBotRanges: []PreflightRange{}}})
	if _, err := run.RegisterLabBot(ctx, "verified", testlab.EditBotInput{}); !errors.Is(err, testlab.ErrSession) {
		t.Fatalf("revoked bot: %v", err)
	}
	if run.legacySessionAuthorized(ctx, "verified") {
		t.Fatal("revoked old session could still use its identity")
	}
}
