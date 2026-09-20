package gmailx

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// PushNotice is Gmail's users.watch payload (raw or wrapped in Pub/Sub push).
type PushNotice struct {
	EmailAddress string
	HistoryID    uint64
}

func ParsePush(body []byte) (PushNotice, error) {
	body = []byte(strings.TrimSpace(string(body)))
	if len(body) == 0 {
		return PushNotice{}, nil
	}
	var envelope struct {
		Message struct {
			Data string `json:"data"`
		} `json:"message"`
		EmailAddress string      `json:"emailAddress"`
		HistoryID    json.Number `json:"historyId"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return PushNotice{}, fmt.Errorf("gmail push json: %w", err)
	}
	if envelope.Message.Data != "" {
		raw, err := decodePubSubData(envelope.Message.Data)
		if err != nil {
			return PushNotice{}, err
		}
		return ParsePush(raw)
	}
	n := PushNotice{EmailAddress: strings.TrimSpace(envelope.EmailAddress)}
	if envelope.HistoryID != "" {
		id, err := strconv.ParseUint(envelope.HistoryID.String(), 10, 64)
		if err != nil {
			return PushNotice{}, fmt.Errorf("gmail push historyId: %w", err)
		}
		n.HistoryID = id
	}
	if n.EmailAddress == "" && n.HistoryID == 0 {
		return PushNotice{}, fmt.Errorf("gmail push missing emailAddress/historyId")
	}
	return n, nil
}

func decodePubSubData(data string) ([]byte, error) {
	data = strings.TrimSpace(data)
	raw, err := base64.StdEncoding.DecodeString(data)
	if err == nil {
		return raw, nil
	}
	raw, err2 := base64.URLEncoding.DecodeString(data)
	if err2 == nil {
		return raw, nil
	}
	raw, err3 := base64.RawStdEncoding.DecodeString(data)
	if err3 == nil {
		return raw, nil
	}
	raw, err4 := base64.RawURLEncoding.DecodeString(data)
	if err4 == nil {
		return raw, nil
	}
	return nil, fmt.Errorf("gmail push data: %w", err)
}
