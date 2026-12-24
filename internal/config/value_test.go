package config

import "testing"

func TestEncodeValue_EnumRejectsUnknown(t *testing.T) {
	key, ok := LookupKey("tui.logging.default_level")
	if !ok {
		t.Fatal("enum key was not registered")
	}
	if _, _, err := EncodeValue(key, "bogus-level", false); err == nil {
		t.Fatal("EncodeValue() error = nil, want invalid enum error")
	}
	if _, _, err := EncodeValue(key, "debug", false); err != nil {
		t.Fatalf("EncodeValue(valid) error = %v", err)
	}
}
