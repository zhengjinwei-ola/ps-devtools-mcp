package usersnapshot

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testdb"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

// SampleBots reads a single account-pool page from the existing read-only source.
func (s *Service) SampleBots(ctx context.Context, uids []string) (map[string]testlab.BotSample, error) {
	samples := make(map[string]testlab.BotSample, len(uids))
	if len(uids) == 0 {
		return samples, nil
	}
	if len(uids) > 16 {
		return nil, testlab.ErrInvalidBot
	}
	allowed := make(map[string]bool, len(uids))
	for _, uid := range uids {
		ID, err := strconv.ParseUint(uid, 10, 64)
		if err != nil || ID == 0 || strconv.FormatUint(ID, 10) != uid {
			return nil, testlab.ErrInvalidBot
		}
		allowed[uid] = true
	}
	// CP type 1 is the active relation type used by the App relation DAO.
	// Keep the exact blue-diamond balance as a string across JSON clients.
	statement := `SELECT CAST(p.uid AS CHAR) AS uid, p.name AS nickname,
		CAST(b.bigarea_id AS CHAR) AS bigarea_id,
		CAST(m.money + m.money_b AS CHAR) AS balance,
		CASE WHEN EXISTS (SELECT 1 FROM xs_user_intimate_relation r
			WHERE r.type=1 AND (r.objid_1=p.uid OR r.objid_2=p.uid))
			THEN 'paired' ELSE 'unpaired' END AS cp_status
		FROM xs_user_profile p
		LEFT JOIN xs_user_bigarea b ON b.uid=p.uid
		LEFT JOIN xs_user_money m ON m.uid=p.uid
		WHERE p.uid IN (` + strings.Join(uids, ",") + `) LIMIT 16`
	result, err := s.client.Query(ctx, testdb.QueryInput{Statement: statement, Engine: testdb.EngineXianshiSQL})
	if err != nil {
		return nil, testlab.ErrUnavailable
	}
	var decoded struct {
		Columns []string            `json:"columns"`
		Rows    [][]json.RawMessage `json:"rows"`
	}
	if json.Unmarshal([]byte(result.ResultJSON), &decoded) != nil ||
		strings.Join(decoded.Columns, ",") != "uid,nickname,bigarea_id,balance,cp_status" || len(decoded.Rows) > len(allowed) {
		return nil, testlab.ErrUnavailable
	}
	now := time.Now().UTC()
	for _, row := range decoded.Rows {
		if len(row) != 5 {
			return nil, testlab.ErrUnavailable
		}
		uid := sampleString(row[0])
		if !allowed[uid] {
			return nil, testlab.ErrUnavailable
		}
		delete(allowed, uid)
		sample := testlab.BotSample{SampledAt: now, Nickname: sampleString(row[1])}
		if area, err := strconv.ParseUint(sampleString(row[2]), 10, 64); err == nil && area != 0 {
			sample.BigAreaID = &area
		}
		if balance := sampleString(row[3]); balance != "" {
			if _, err := strconv.ParseUint(balance, 10, 64); err == nil {
				sample.Balance = &balance
			}
		}
		switch cp := sampleString(row[4]); cp {
		case "paired", "unpaired":
			sample.CPStatus = cp
		}
		samples[uid] = sample
	}
	return samples, nil
}

func sampleString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}
