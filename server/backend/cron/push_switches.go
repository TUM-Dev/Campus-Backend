package cron

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
	"golang.org/x/oauth2/google"
)

// A job uses one snapshot of the server template. Never reuse an earlier
// enabled value after a failed fetch. The zero value suppresses all delivery.
type scheduledPush struct {
	sender   fcm.Sender
	switches pushSwitches
}

type pushSwitches struct {
	enabled    bool
	mensa      bool
	itStatus   bool
	itRecovery bool
}

func (s pushSwitches) allowsMensa() bool { return s.enabled && s.mensa }

func (s pushSwitches) allowsIT(recovery bool) bool {
	return s.enabled && s.itStatus && (!recovery || s.itRecovery)
}

func loadScheduledPush(ctx context.Context) (scheduledPush, error) {
	if !fcm.Configured() {
		return scheduledPush{}, nil
	}
	switches, err := loadPushSwitches(ctx)
	if err != nil {
		return scheduledPush{}, fmt.Errorf("loading push switches: %w", err)
	}
	if !switches.allowsMensa() && !switches.allowsIT(false) {
		return scheduledPush{}, nil
	}
	sender, err := fcm.NewFromEnv(ctx)
	if err != nil || sender == nil {
		return scheduledPush{}, err
	}
	return scheduledPush{sender: sender, switches: switches}, nil
}

func loadPushSwitches(ctx context.Context) (pushSwitches, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client, err := google.DefaultClient(ctx, remoteConfigScope)
	if err != nil {
		return pushSwitches{}, err
	}
	return fetchPushSwitches(ctx, client, os.Getenv("FIREBASE_PROJECT_ID"))
}

func fetchPushSwitches(ctx context.Context, client *http.Client, project string) (pushSwitches, error) {
	endpoint := "https://firebaseremoteconfig.googleapis.com/v1/projects/" + url.PathEscape(project) + "/namespaces/firebase-server/remoteConfig"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return pushSwitches{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return pushSwitches{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	template, err := readConfigTemplate(resp)
	if err != nil {
		return pushSwitches{}, err
	}
	return parsePushSwitches(template)
}

func parsePushSwitches(template configObject) (pushSwitches, error) {
	parameters := configObject{}
	if raw, ok := template["parameters"]; ok {
		if err := json.Unmarshal(raw, &parameters); err != nil || parameters == nil {
			return pushSwitches{}, fmt.Errorf("invalid Remote Config parameters")
		}
	}
	if raw, ok := template["parameterGroups"]; ok {
		var groups map[string]struct{ Parameters configObject }
		if err := json.Unmarshal(raw, &groups); err != nil {
			return pushSwitches{}, err
		}
		for _, group := range groups {
			for key, value := range group.Parameters {
				if _, duplicate := parameters[key]; duplicate {
					return pushSwitches{}, fmt.Errorf("duplicate Remote Config key %s", key)
				}
				parameters[key] = value
			}
		}
	}

	// These are global switches. Never turn a conditional rollout into a
	// broadcast by applying its default to every recipient.
	on := func(key string) bool {
		var parameter struct {
			ValueType    string
			DefaultValue struct {
				Value           string
				UseInAppDefault bool
			}
			ConditionalValues configObject
		}
		raw, ok := parameters[key]
		return ok && json.Unmarshal(raw, &parameter) == nil &&
			parameter.ValueType == "BOOLEAN" && len(parameter.ConditionalValues) == 0 &&
			!parameter.DefaultValue.UseInAppDefault && parameter.DefaultValue.Value == "true"
	}
	return pushSwitches{
		enabled:    on("push_notifications_enabled"),
		mensa:      on("push_mensa_enabled"),
		itStatus:   on("push_it_status_enabled"),
		itRecovery: on("push_it_recovery_enabled"),
	}, nil
}
