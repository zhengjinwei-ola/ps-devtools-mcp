package main

import (
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
)

func TestAdminInventoryConfig(t *testing.T) {
	const raw = `[{"service":"demo","exact":["demo.http"],"log_sources":["approved"]}]`
	services := mcpserver.Services{ProcessLogs: processlogs.NewService(processlogs.Config{
		Sources: []processlogs.Source{{Name: "approved", Patterns: []string{"/fixture/unused.log"}}},
	}, nil)}
	if inventory, err := adminInventory("", "", services); err != nil || inventory != nil {
		t.Fatalf("unset inventory = %v, error = %v", inventory, err)
	}
	if _, err := adminInventory(raw, "", services); err == nil {
		t.Fatal("inventory enabled without supervisor status mode")
	}
	if _, err := adminInventory(raw, "1", mcpserver.Services{}); err == nil {
		t.Fatal("inventory accepted a source without log approval")
	}
	if inventory, err := adminInventory(raw, "1", services); err != nil || inventory == nil {
		t.Fatalf("configured inventory = %v, error = %v", inventory, err)
	}
}

func TestOpenAdminDBRequiresConfigSchema(t *testing.T) {
	const fixture = "fixture:fixture@tcp(127.0.0.1:3307)/"
	db, err := openAdminDB(fixture + "config")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, schema := range []string{"", "ps_devtools", "xianshi"} {
		if db, err := openAdminDB(fixture + schema); err == nil {
			db.Close()
			t.Errorf("accepted wrong schema %q", schema)
		}
	}
}
