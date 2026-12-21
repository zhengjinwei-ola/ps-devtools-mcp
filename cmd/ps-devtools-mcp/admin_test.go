package main

import "testing"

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
