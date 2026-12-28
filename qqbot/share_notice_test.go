package qqbot

import (
	"encoding/json"
	"testing"
	"time"
)

func videoEvent(group, uid int64, id string) *Event {
	raw, _ := json.Marshal([]map[string]any{{"type": "markdown", "data": map[string]string{"data": "UP：库特菌 在 B 站观看 " + id}}})
	return &Event{MessageType: "group", GroupID: group, UserID: uid, Message: raw}
}
func TestVideoParserTaskDedup(t *testing.T) {
	b := &Bridge{}
	original := videoEvent(1, 1419229777, "BV1iK466yEfB")
	parser := videoEvent(1, blackCatParserID, "BV1iK466yEfB")
	if b.duplicateVideoNotice(parser, false) {
		t.Fatal("unhandled original suppressed")
	}
	b.noteVideoTask(original)
	if !b.duplicateVideoNotice(parser, false) {
		t.Fatal("same video repeated")
	}
	if b.duplicateVideoNotice(parser, true) {
		t.Fatal("explicit mention suppressed")
	}
	if b.duplicateVideoNotice(original, false) {
		t.Fatal("human followup suppressed")
	}
	if b.duplicateVideoNotice(videoEvent(2, blackCatParserID, "BV1iK466yEfB"), false) {
		t.Fatal("cross-group suppression")
	}
	if b.duplicateVideoNotice(videoEvent(1, blackCatParserID, "BV1iK466yEfC"), false) {
		t.Fatal("different video suppressed")
	}
	b.videoTasks[videoTaskKey{1, "BV1iK466yEfB"}] = time.Now().Add(-4 * time.Minute)
	if b.duplicateVideoNotice(parser, false) {
		t.Fatal("expired task suppressed")
	}
}
