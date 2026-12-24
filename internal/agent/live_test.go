package agent

import (
	"errors"
	"strings"
	"testing"

	"shmorby/internal/config"
)

func TestLiveAppliers_CoverEveryLiveKey(t *testing.T) {
	for _, key := range config.Registry() {
		if key.Restart {
			continue
		}
		if _, ok := liveAppliers[key.Path]; !ok {
			t.Errorf("live key %q has no applier", key.Path)
		}
	}
}

func TestRegistry_SecretKeysNeverInHelp(t *testing.T) {
	co := overriderForTest(t)
	shown := make(map[string]bool)
	for _, param := range co.OverrideableParams() {
		shown[param.Key] = true
	}
	for _, key := range config.Registry() {
		if key.Secret && shown[key.Path] {
			t.Errorf("secret key %q is listed in help", key.Path)
		}
	}
}

func TestSet_PersistenceAndSecretSavePolicy(t *testing.T) {
	co := overriderForTest(t)
	var writes int
	var wasSecret bool
	co.configWriteCheck = func(string, []byte, string, bool) error {
		return nil
	}
	co.configWriter = func(_ string, _ []byte, secret bool, _ string,
		_ bool,
	) (string, error) {
		writes++
		wasSecret = secret
		return "/tmp/config.yaml", nil
	}
	msg, err := co.Set("scope.workdir", "/srv/infra")
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if !strings.Contains(msg, "saved to /tmp/config.yaml") {
		t.Errorf("message = %q, want saved path", msg)
	}
	if writes != 1 || wasSecret {
		t.Fatalf("writer calls/secret = %d/%v, want 1/false", writes, wasSecret)
	}
	msg, err = co.Set("openai.api_key", "secret-value")
	if err != nil {
		t.Fatalf("Set(secret) error = %v", err)
	}
	if writes != 1 || strings.Contains(msg, "secret-value") {
		t.Errorf("secret was persisted or echoed: writes=%d, msg=%q",
			writes, msg)
	}
	msg, err = co.SetWithOptions("openai.api_key", "secret-value",
		SetOptions{SaveSecret: true})
	if err != nil {
		t.Fatalf("Set(secret --save) error = %v", err)
	}
	if writes != 2 || !wasSecret || strings.Contains(msg, "secret-value") {
		t.Errorf("explicit secret save was unsafe: writes=%d, secret=%v, msg=%q",
			writes, wasSecret, msg)
	}
}

func TestSet_WriteUnavailableStillAppliesLive(t *testing.T) {
	co := overriderForTest(t)
	co.configWriteCheck = func(string, []byte, string, bool) error {
		return config.ErrConfigWriteUnavailable
	}
	co.configWriter = func(string, []byte, bool, string, bool) (string, error) {
		return "", config.ErrConfigWriteUnavailable
	}
	msg, err := co.Set("scope.workdir", "/srv/infra")
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if got := co.Config().Scope.Workdir; got != "/srv/infra" {
		t.Errorf("workdir = %q, want live value", got)
	}
	if !strings.Contains(msg, "NOT saved") {
		t.Errorf("message = %q, want unsaved warning", msg)
	}
}

func TestSet_WritePreflightFailureLeavesConfigUnchanged(t *testing.T) {
	co := overriderForTest(t)
	co.configWriteCheck = func(string, []byte, string, bool) error {
		return errors.New("duplicate YAML key")
	}
	co.configWriter = func(string, []byte, bool, string, bool) (string, error) {
		return "/tmp/config.yaml", nil
	}
	before := co.Config().Scope.Workdir
	if _, err := co.Set("scope.workdir", "/srv/infra"); err == nil {
		t.Fatal("Set() error = nil, want preflight error")
	}
	if got := co.Config().Scope.Workdir; got != before {
		t.Errorf("workdir = %q, want unchanged %q", got, before)
	}
}

func TestSet_AuditAndEventCallbacksOnce(t *testing.T) {
	co := overriderForTest(t)
	var audits, events []ConfigMutation
	co.configAudit = func(mutation ConfigMutation) error {
		audits = append(audits, mutation)
		return nil
	}
	co.configEvent = func(mutation ConfigMutation) error {
		events = append(events, mutation)
		return nil
	}
	if _, err := co.Set("openai.api_key", "secret-value"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if len(audits) != 1 || len(events) != 1 {
		t.Fatalf("audit/event calls = %d/%d, want one each",
			len(audits), len(events))
	}
	for _, mutation := range []ConfigMutation{audits[0], events[0]} {
		if mutation.ValueRedacted != "<redacted>" {
			t.Errorf("secret value = %q, want redaction",
				mutation.ValueRedacted)
		}
		if strings.Contains(mutation.OldValue+mutation.ValueRedacted,
			"secret-value") {
			t.Error("secret leaked into mutation metadata")
		}
	}
}
