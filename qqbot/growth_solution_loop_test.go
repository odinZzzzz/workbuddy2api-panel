package qqbot

import (
	"testing"
	"time"
)

func TestGrowthSolutionClosesAgendaAfterRetrieval(t *testing.T) {
	srv, _ := captureGateway(t, func(round int, _ map[string]any) string {
		if round == 1 {
			return `{"choices":[{"message":{"tool_calls":[{"id":"save","type":"function","function":{"name":"remember_solution","arguments":"{\"name\":\"成长闭环样例\",\"body\":\"在临时目录验证保存后可检索。\"}"}}]}}]}`
		}
		return `{"choices":[{"message":{"content":"已经完成保存并验证能够检索。"}}]}`
	})
	defer srv.Close()
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchivePath = ""
	cfg.GatewayBase = srv.URL
	cfg.KBDir = t.TempDir()
	cfg.ProfileEnabled = false
	b := New(cfg)
	b.agenda.Add("保存方法", "", "", nil, time.Time{})
	id := b.agenda.All()[0].ID
	b.runReflective(loopSignal{silent: true, kind: loopAgenda, agendaID: id, agendaGoal: "保存方法", ev: &Event{MessageType: "private"}, msgs: []chatMsg{{Role: "user", Content: "保存方法并确认能够检索"}}})
	if b.agenda.All()[0].State != "done" {
		t.Fatal("retrievable solution did not finish agenda")
	}
	recs := b.trace.Recent(1)
	if recs[0].Why != "solution_saved_and_retrievable" {
		t.Fatal(recs)
	}
}
