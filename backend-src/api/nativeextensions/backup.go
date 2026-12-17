package nativeextensions

import (
	"github.com/segmentio/encoding/json"
)

// StripNotificationTargets rewrites one stored registration for a backup. It
// drops the webhook targets of image alerts, which can contain a credential,
// together with their delivery state, so nothing can be sent until an
// administrator enters a target again. Schedules that had a target report
// NotifyConfigured false and NotifyNeedsConfiguration true.
//
// It edits the JSON, not a Record, so a registration written by another
// version keeps fields this version does not know. It reports whether it
// changed anything; a value it already rewrote is left unchanged.
func StripNotificationTargets(value []byte) ([]byte, bool, error) {
	var record map[string]json.RawMessage
	if err := json.Unmarshal(value, &record); err != nil {
		return nil, false, err
	}

	type schedule struct {
		EnvironmentID int `json:"environmentId"`
		StackID       int `json:"stackId"`
	}

	changed := false
	targets := map[schedule]bool{}
	if raw, ok := record["imageNotifications"]; ok {
		var notifications []struct {
			schedule
			WebhookURL string `json:"webhookUrl"`
		}
		if err := json.Unmarshal(raw, &notifications); err != nil {
			return nil, false, err
		}

		for _, notification := range notifications {
			if notification.WebhookURL != "" {
				targets[notification.schedule] = true
			}
		}

		delete(record, "imageNotifications")
		changed = true
	}

	mark := func(raw json.RawMessage) (json.RawMessage, bool, error) {
		var policy map[string]json.RawMessage
		if err := json.Unmarshal(raw, &policy); err != nil || policy == nil {
			return raw, false, err
		}

		var state struct {
			schedule
			NotifyConfigured bool `json:"notifyConfigured"`
		}
		if err := json.Unmarshal(raw, &state); err != nil {
			return nil, false, err
		}

		if !state.NotifyConfigured && !targets[state.schedule] {
			return raw, false, nil
		}

		policy["notifyConfigured"] = json.RawMessage("false")
		policy["notifyNeedsConfiguration"] = json.RawMessage("true")
		out, err := json.Marshal(policy)

		return out, err == nil, err
	}

	if raw, ok := record["imageAutomation"]; ok {
		out, marked, err := mark(raw)
		if err != nil {
			return nil, false, err
		}
		if marked {
			record["imageAutomation"], changed = out, true
		}
	}

	if raw, ok := record["imageAutomations"]; ok {
		var policies []json.RawMessage
		if err := json.Unmarshal(raw, &policies); err != nil {
			return nil, false, err
		}

		listChanged := false
		for i, policy := range policies {
			out, marked, err := mark(policy)
			if err != nil {
				return nil, false, err
			}
			if marked {
				policies[i], listChanged = out, true
			}
		}

		if listChanged {
			out, err := json.Marshal(policies)
			if err != nil {
				return nil, false, err
			}
			record["imageAutomations"], changed = out, true
		}
	}

	if !changed {
		return value, false, nil
	}

	out, err := json.Marshal(record)
	if err != nil {
		return nil, false, err
	}

	return out, true, nil
}
