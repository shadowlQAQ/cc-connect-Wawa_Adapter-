package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateConfigFile(t *testing.T) {
	valid := filepath.Join(t.TempDir(), "valid.toml")
	validData := []byte(`
[[projects]]
name = "candidate"
max_turn_time_mins = 15
max_tool_calls_per_turn = 24

[projects.agent]
type = "codex"

[projects.agent.options]
work_dir = "."
backend = "app_server"
app_server_url = "stdio"

[[projects.platforms]]
type = "feishu"

[projects.platforms.options]
app_id = "test"
app_secret = "test"
`)
	if err := os.WriteFile(valid, validData, 0o600); err != nil {
		t.Fatalf("write valid config: %v", err)
	}
	if err := validateConfigFile(valid); err != nil {
		t.Fatalf("validateConfigFile(valid) error = %v", err)
	}

	invalid := filepath.Join(t.TempDir(), "invalid.toml")
	if err := os.WriteFile(invalid, []byte(`[[projects]]`), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	if err := validateConfigFile(invalid); err == nil {
		t.Fatal("validateConfigFile(invalid) returned nil error")
	}
}
