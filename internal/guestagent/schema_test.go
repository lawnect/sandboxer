package guestagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// 프로토콜 JSON Schema가 데몬이 실제로 내는 것과 어긋나지 않는지 본다: 판 번호, 한도, op 목록, 오류 코드.
func loadSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "guest-agent.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("the schema is not valid JSON: %v", err)
	}
	return doc
}

func sortedStrings(v any) []string {
	var out []string
	for _, item := range v.([]any) {
		out = append(out, item.(string))
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSchemaMatchesTheDaemon(t *testing.T) {
	doc := loadSchema(t)
	defs := doc["$defs"].(map[string]any)

	if doc["x-protocolVersion"] != float64(ProtocolVersion) || defs["protocolVersion"].(map[string]any)["const"] != float64(ProtocolVersion) {
		t.Errorf("the schema's version is not %d", ProtocolVersion)
	}
	limits := defs["helloFrame"].(map[string]any)["properties"].(map[string]any)["limits"].(map[string]any)["properties"].(map[string]any)
	if limits["maxFrameBytes"].(map[string]any)["const"] != float64(MaxFrameBytes) || limits["chunkBytes"].(map[string]any)["const"] != float64(ChunkBytes) {
		t.Errorf("the schema's frame and chunk sizes differ from the daemon's (%d, %d)", MaxFrameBytes, ChunkBytes)
	}

	ops := New(Config{}, nil).Ops()
	sort.Strings(ops)
	var documented []string
	for name, entry := range doc["x-ops"].(map[string]any) {
		documented = append(documented, name)
		fields := entry.(map[string]any)
		if fields["args"] == nil || fields["result"] == nil {
			t.Errorf("op %s lacks args or result in the schema", name)
		}
	}
	sort.Strings(documented)
	if !equalStrings(ops, documented) {
		t.Errorf("ops differ\n daemon:  %v\n schema: %v", ops, documented)
	}
	if enum := sortedStrings(defs["opName"].(map[string]any)["enum"]); !equalStrings(ops, enum) {
		t.Errorf("the opName enum differs from the daemon's ops\n daemon: %v\n enum:   %v", ops, enum)
	}

	codes := []string{
		CodeBadRequest, CodeUnknownOp, CodeBusy, CodeNotFound, CodePermissionDenied, CodeExists, CodeIsDirectory, CodeNotDirectory,
		CodeInvalidPath, CodeTooLarge, CodeIO, CodeTimeout, CodeCancelled, CodeProtocol, CodeExecFailed,
		CodeBrowserDown, CodeBrowserError, CodeNotAllowed, CodeStaleRef, CodeNotVisible, CodeInternal,
	}
	sort.Strings(codes)
	if enum := sortedStrings(defs["errorCode"].(map[string]any)["enum"]); !equalStrings(codes, enum) {
		t.Errorf("error codes differ\n daemon: %v\n schema: %v", codes, enum)
	}
}

// 응답에 실제로 나오는 모든 코드가 위 목록 안에 있는지: 코드 상수를 새로 만들면 이 시험의 목록에도 더해야 한다는 신호다.
func TestEveryDaemonErrorCodeIsListed(t *testing.T) {
	doc := loadSchema(t)
	listed := map[string]bool{}
	for _, c := range sortedStrings(doc["$defs"].(map[string]any)["errorCode"].(map[string]any)["enum"]) {
		listed[c] = true
	}
	r := newRig(t, nil)
	for _, probe := range []struct {
		op   string
		args any
	}{{"nope.nothing", nil}, {"exec.start", map[string]any{}}, {"files.read", map[string]any{"path": ""}}, {"browser.read", map[string]any{}}} {
		rep := r.call(probe.op, probe.args)
		if rep.Err == nil || !listed[rep.Err.Code] {
			t.Errorf("%s: code %+v is not in the schema", probe.op, rep.Err)
		}
	}
}
