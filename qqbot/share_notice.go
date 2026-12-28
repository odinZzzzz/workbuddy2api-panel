package qqbot

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

var biliVideoID = regexp.MustCompile(`\bBV[0-9A-Za-z]{10}\b`)

const blackCatParserID int64 = 2854199922
const videoNoticeWindow = 3 * time.Minute

// Only auto-parser output is suppressed; original human messages are untouched.
// Compare the raw event as markdown data may be omitted from ParseText.
func (b *Bridge) duplicateVideoNotice(ev *Event, atBot bool) bool {
	if ev == nil || ev.MessageType != "group" || atBot || ev.UserID != blackCatParserID {
		return false
	}
	ids := videoIDs(ev.Message)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for _, id := range ids {
		if t, ok := b.videoTasks[videoTaskKey{ev.GroupID, id}]; ok && now.Sub(t) < videoNoticeWindow {
			return true
		}
	}
	return false
}

type videoTaskKey struct {
	Group int64
	ID    string
}

func videoIDs(raw json.RawMessage) []string { return biliVideoID.FindAllString(string(raw), -1) }

// Record only when the original task actually reaches the work queue, not merely
// when a message arrives (80% gate may choose not to handle it).
func (b *Bridge) noteVideoTask(ev *Event) {
	if ev == nil || ev.MessageType != "group" || ev.UserID == blackCatParserID {
		return
	}
	ids := videoIDs(ev.Message)
	if len(ids) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.videoTasks == nil {
		b.videoTasks = map[videoTaskKey]time.Time{}
	}
	now := time.Now()
	for k, t := range b.videoTasks {
		if now.Sub(t) >= videoNoticeWindow {
			delete(b.videoTasks, k)
		}
	}
	if len(b.videoTasks) >= 512 { // bounded room-scoped recent-task index
		for k := range b.videoTasks {
			delete(b.videoTasks, k)
			break
		}
	}
	for _, id := range ids {
		b.videoTasks[videoTaskKey{ev.GroupID, strings.TrimSpace(id)}] = now
	}
}
