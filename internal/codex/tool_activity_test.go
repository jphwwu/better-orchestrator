package codex

import (
	"encoding/json"
	"testing"
)

func TestCommandExecutionKeepsTheWholeShellExpression(t *testing.T) {
	var item toolItem
	err := json.Unmarshal([]byte(`{"id":"exec","type":"commandExecution","command":"go test || true","commandActions":[{"command":"go test"}],"cwd":"/repo","status":"completed","exitCode":0}`), &item)
	if err != nil {
		t.Fatal(err)
	}
	update, ok := item.update("turn", true)
	if !ok || update.Kind != "exec" || update.FullCommand != "go test || true" || update.Call != "go test" || update.Activity != "Running go test" || update.Directory != "/repo" {
		t.Fatalf("tool update = %+v", update)
	}
}
