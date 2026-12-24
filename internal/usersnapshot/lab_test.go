package usersnapshot

import (
	"context"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testdb"
)

type labQueryFunc func(context.Context, testdb.QueryInput) (testdb.QueryOutput, error)

func (f labQueryFunc) Query(ctx context.Context, input testdb.QueryInput) (testdb.QueryOutput, error) {
	return f(ctx, input)
}

func TestSampleBotsReadsOnlyRequestedUIDs(t *testing.T) {
	count := 0
	service := NewService(labQueryFunc(func(_ context.Context, input testdb.QueryInput) (testdb.QueryOutput, error) {
		count++
		if input.Engine != testdb.EngineXianshiSQL || !strings.Contains(input.Statement, "IN (1,2,3) LIMIT 16") {
			t.Fatalf("query: %+v", input)
		}
		return testdb.QueryOutput{ResultJSON: `{"columns":["uid","nickname","bigarea_id","balance","cp_status"],"rows":[["1","A","2","9007199254740993","paired"],["2","B",null,null,"unpaired"]]}`}, nil
	}), nil)
	samples, err := service.SampleBots(context.Background(), []string{"1", "2", "3"})
	if err != nil || count != 1 || len(samples) != 2 {
		t.Fatalf("samples = %+v, count = %d, err = %v", samples, count, err)
	}
	if sample := samples["1"]; sample.BigAreaID == nil || *sample.BigAreaID != 2 ||
		sample.Balance == nil || *sample.Balance != "9007199254740993" || sample.CPStatus != "paired" || sample.SampledAt.IsZero() {
		t.Fatalf("complete sample = %+v", sample)
	}
	if sample := samples["2"]; sample.BigAreaID != nil || sample.Balance != nil || sample.CPStatus != "unpaired" {
		t.Fatalf("partial sample = %+v", sample)
	}
	if _, err := service.SampleBots(context.Background(), []string{"1) OR 1=1"}); err == nil || count != 1 {
		t.Fatalf("invalid UID reached query, count = %d, err = %v", count, err)
	}
}
