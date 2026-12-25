package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminconsole"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

type labConsoleAdapter struct {
	store  *testlab.Store
	mobile *testbot.MobileRun
	ready  func() bool
}

func (a labConsoleAdapter) available() bool { return a.ready == nil || a.ready() }

func (a labConsoleAdapter) ListBots(ctx context.Context, q adminconsole.LabBotQuery) (adminconsole.LabPage[adminconsole.LabBot], error) {
	if !a.available() {
		return adminconsole.LabPage[adminconsole.LabBot]{}, testlab.ErrUnavailable
	}
	page, err := a.store.ListBots(ctx, testlab.ListBotsInput(q))
	items := make([]adminconsole.LabBot, 0, len(page.Items))
	for _, bot := range page.Items {
		items = append(items, consoleBot(bot))
	}
	return adminconsole.LabPage[adminconsole.LabBot]{Items: items, NextCursor: page.NextCursor}, err
}

func consoleBot(bot testlab.Bot) adminconsole.LabBot {
	out := adminconsole.LabBot{UID: bot.UID, Alias: bot.Alias, Tags: bot.Tags, Note: bot.Note, Revision: bot.Revision, LeaseRun: bot.LeaseRun}
	if sample := bot.BotSample; sample != nil {
		out.SampledAt, out.Nickname, out.Balance, out.CPStatus = &sample.SampledAt, sample.Nickname, sample.Balance, sample.CPStatus
		if sample.BigAreaID != nil {
			out.BigareaID = strconv.FormatUint(*sample.BigAreaID, 10)
		}
	}
	return out
}

func (a labConsoleAdapter) ListRuns(ctx context.Context, q adminconsole.LabRunQuery) (adminconsole.LabPage[adminconsole.LabRun], error) {
	if !a.available() {
		return adminconsole.LabPage[adminconsole.LabRun]{}, testlab.ErrUnavailable
	}
	page, err := a.store.ListRuns(ctx, q.Status, q.Cursor)
	return adminconsole.LabPage[adminconsole.LabRun](page), err
}

func (a labConsoleAdapter) Report(ctx context.Context, id string, after int) (testlab.Report, *int, error) {
	if !a.available() {
		return testlab.Report{}, nil, testlab.ErrUnavailable
	}
	report, err := a.store.Report(ctx, id, after)
	return report, report.Pending, err
}

func (a labConsoleAdapter) Profiles(context.Context) ([]adminconsole.LabProfile, error) {
	return []adminconsole.LabProfile{{Platform: "ios", Language: "zh_cn"}}, nil
}

func (a labConsoleAdapter) EditBot(ctx context.Context, _ string, in adminconsole.LabEditBot) (adminconsole.LabBot, error) {
	if !a.available() {
		return adminconsole.LabBot{}, testlab.ErrUnavailable
	}
	bot, err := a.store.EditBot(ctx, testlab.EditBotInput{UID: in.UID, Revision: in.Revision, Alias: in.Alias, Tags: in.Tags, Note: in.Note})
	return consoleBot(bot), err
}

func (a labConsoleAdapter) CreateRun(ctx context.Context, _ string, in adminconsole.LabCreateRun) (adminconsole.LabRun, error) {
	if !a.available() {
		return testlab.Run{}, testlab.ErrUnavailable
	}
	budget := 0
	if in.Budget != nil {
		budget = *in.Budget
		if budget < 1 {
			return testlab.Run{}, testlab.ErrInvalid
		}
	}
	run, err := a.store.CreateRun(ctx, testlab.CreateRunInput{CreateKey: in.CreateKey, Title: in.Title, UIDs: in.UIDs, Budget: budget})
	var busy *testlab.BusyError
	if errors.As(err, &busy) {
		return run, &adminconsole.LabError{Code: "bot_busy", ConflictUIDs: []string{busy.UID}}
	}
	return run, err
}

func (a labConsoleAdapter) StopRun(ctx context.Context, actor string, in adminconsole.LabStopRun) (adminconsole.LabRun, error) {
	if !a.available() {
		return testlab.Run{}, testlab.ErrUnavailable
	}
	if in.ExpectedSeq == nil {
		return testlab.Run{}, testlab.ErrInvalid
	}
	identity := sha256.Sum256([]byte("admin:" + actor))
	return a.mobile.UpdateLabRun(ctx, testlab.UpdateRunInput{
		RunID: in.RunID, OpID: in.OpID, ExpectedSeq: *in.ExpectedSeq,
		Action: "stop", Identity: fmt.Sprintf("%x", identity[:16]),
	})
}
