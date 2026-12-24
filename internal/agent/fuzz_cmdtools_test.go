package agent

import (
	"encoding/json"
	"testing"
)

// FuzzCommandToolManifestDecode exercises the same JSON decoding and tool
// construction used by loadCommandTools. Manifests must never panic the
// registry, and a valid decoded manifest must retain its name.
func FuzzCommandToolManifestDecode(f *testing.F) {
	seeds := []string{
		`{}`,
		`{"name":"status","description":"show status","command":["echo","ok"],"parameters":{"service":{"type":"string","required":true}},"read_only":true,"timeout_sec":10}`,
		`{"name":"bad","command":[]}`,
		`{"name":"bad","command":[""]}`,
		`{"name":"","command":null}`,
		`{"name":"types","command":["echo"],"parameters":{"x":{"type":"unknown"}}}`,
		`{"name":"extra","command":["echo"],"unknown":true}`,
		`{"name":`,
		"\x00\xff",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		var manifest cmdToolManifest
		if err := json.Unmarshal([]byte(data), &manifest); err != nil {
			return
		}
		if manifest.Name == "" || len(manifest.Command) == 0 {
			return
		}
		tool := makeCommandTool(manifest, ".")
		if tool.Name != manifest.Name {
			t.Fatalf("tool name = %q, want %q", tool.Name, manifest.Name)
		}
		if tool.Handler == nil {
			t.Fatal("decoded manifest produced a tool without a handler")
		}
	})
}

// FuzzToolTrustFileDecode exercises the persisted trust-file decoder. A
// successful decode must be safe to re-encode.
func FuzzToolTrustFileDecode(f *testing.F) {
	seeds := []string{
		`{}`,
		`{"repositories":[]}`,
		`{"repositories":[{"root":"/repo","fingerprint":"abc"}]}`,
		`{"repositories":[{"root":"","fingerprint":""}]}`,
		`{"repositories":null}`,
		`{"repositories":[`,
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		var trust toolTrustFile
		if err := json.Unmarshal([]byte(data), &trust); err != nil {
			return
		}
		if _, err := json.Marshal(trust); err != nil {
			t.Fatalf("decoded trust file cannot be re-encoded: %v", err)
		}
	})
}
