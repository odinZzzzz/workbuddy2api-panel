package qqbot

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"regexp"
)

func messagesHaveImages(msgs []chatMsg) bool {
	for _, m := range msgs {
		if len(m.ImageURLs) > 0 {
			return true
		}
	}
	return false
}

func freshGatewayConversation() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

type gatewayHTTPError struct {
	Status     int
	Code       string
	Diagnostic string
}

func (e *gatewayHTTPError) Error() string {
	return fmt.Sprintf("gateway %d: %s", e.Status, e.Diagnostic)
}
func newGatewayHTTPError(status int, body []byte) error {
	var data struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &data)
	return &gatewayHTTPError{status, data.Error.Code, gatewayDiagnostic(body)}
}

// Log only allow-listed machine identifiers, never upstream message/body or URL.
var diagnosticToken = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,100}$`)

func safeDiagnosticToken(s string) string {
	if diagnosticToken.MatchString(s) {
		return s
	}
	return "unknown"
}
func gatewayDiagnostic(body []byte) string {
	var data struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(body, &data) != nil {
		return "code=unknown type=unknown request_id=unknown"
	}
	return fmt.Sprintf("code=%s type=%s request_id=%s", safeDiagnosticToken(data.Error.Code), safeDiagnosticToken(data.Error.Type), safeDiagnosticToken(data.RequestID))
}
