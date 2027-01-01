package toolregistry

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
)

type testTool struct {
	Name  string
	Desc  string
	Value int
}

func testRegistry() *Registry[testTool] {
	return New(
		func(t testTool) string { return t.Name },
		func(t testTool) map[string]any { return map[string]any{"name": t.Name, "desc": t.Desc} },
	)
}

func TestRegisterKeepsOrderAndReplaces(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "a", Desc: "first"}, testTool{Name: "b", Desc: "second"})
	r.Register(testTool{Name: "a", Desc: "updated"})

	got := r.Snapshot()
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Fatalf("registration order changed: %#v", got)
	}
	if got[0].Desc != "updated" {
		t.Fatalf("re-registration did not replace the value: %#v", got[0])
	}
	schemas := r.Schemas()
	if schemas[0]["desc"] != "updated" || len(schemas) != 2 {
		t.Fatalf("schemas were not rebuilt after replacement: %#v", schemas)
	}
}

func TestReplaceOwnedDoesNotStealNames(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "shared", Desc: "built-in"}, testTool{Name: "a_old"})

	skipped := r.ReplaceOwned("mcp:a", []testTool{{Name: "shared", Desc: "a"}, {Name: "a_only"}}, map[string]bool{"a_only": true})
	if !reflect.DeepEqual(skipped, []string{"shared"}) {
		t.Fatalf("skipped = %#v, want shared", skipped)
	}
	if !r.IsReadOnly("a_only") || r.IsReadOnly("shared") {
		t.Fatalf("owner read-only classification is wrong: %#v", r.ReadOnlySnapshot())
	}

	shared, _ := r.Lookup("shared")
	if shared.Desc != "built-in" {
		t.Fatalf("owner stole another provider's name: %#v", shared)
	}

	r.Register(testTool{Name: "b_only", Desc: "b"})
	r.ReplaceOwned("mcp:b", []testTool{{Name: "shared", Desc: "b"}, {Name: "b_only", Desc: "b updated"}}, nil)
	r.UnregisterOwned("mcp:b", "shared")
	if _, ok := r.Lookup("shared"); !ok {
		t.Fatal("removing one owner's attempted claim removed another owner's tool")
	}
}

func TestUnregisterOwnedRemovesOnlyOwnedNames(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "keep"})
	r.ReplaceOwned("mcp:a", []testTool{{Name: "one"}, {Name: "two"}}, map[string]bool{"one": true, "two": true})

	r.UnregisterOwned("mcp:a", "one")
	if _, ok := r.Lookup("one"); ok {
		t.Fatal("named owner tool survived")
	}
	if _, ok := r.Lookup("two"); !ok {
		t.Fatal("unselected owner tool was removed")
	}
	if r.IsReadOnly("one") {
		t.Fatal("removed tool retained read-only classification")
	}

	r.UnregisterOwned("mcp:a")
	if _, ok := r.Lookup("two"); ok {
		t.Fatal("owner tool survived full cleanup")
	}
	if _, ok := r.Lookup("keep"); !ok {
		t.Fatal("built-in tool was removed by owner cleanup")
	}
}

func TestReadOnlySchemas(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "read"}, testTool{Name: "write"})
	r.SetReadOnly("read", true)

	got := r.ReadOnlySchemas()
	if len(got) != 1 || got[0]["name"] != "read" {
		t.Fatalf("read-only schemas = %#v", got)
	}
	r.SetReadOnly("read", false)
	if len(r.ReadOnlySchemas()) != 0 {
		t.Fatal("read-only classification was not cleared")
	}
}

func TestEntriesPreserveOwners(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "builtin"})
	r.ReplaceOwned("mcp:a", []testTool{{Name: "remote"}}, nil)

	got := r.Entries()
	want := []Entry[testTool]{{Value: testTool{Name: "builtin"}}, {Value: testTool{Name: "remote"}, Owner: "mcp:a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %#v, want %#v", got, want)
	}
}

func TestSnapshotStateAndReplaceAllRestoreOwnersAndReadOnly(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "builtin"})
	r.ReplaceOwned("mcp:a", []testTool{{Name: "remote", Desc: "old"}}, map[string]bool{"remote": true})
	entries, readOnly := r.SnapshotState()

	r.ReplaceAll(nil, nil)
	r.ReplaceAll(entries, readOnly)

	got := r.Entries()
	want := []Entry[testTool]{{Value: testTool{Name: "builtin"}}, {Value: testTool{Name: "remote", Desc: "old"}, Owner: "mcp:a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %#v, want %#v", got, want)
	}
	if !r.IsReadOnly("remote") || r.IsReadOnly("builtin") {
		t.Fatalf("read-only classifications = %#v", r.ReadOnlySnapshot())
	}
}

func TestConcurrentSnapshotStateIsConsistent(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "builtin", Desc: "built-in"})
	r.ReplaceOwned("mcp:a", []testTool{{Name: "remote-a"}}, map[string]bool{"remote-a": true})

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			name := fmt.Sprintf("remote-%d", i%2)
			r.ReplaceOwned("mcp:a", []testTool{{Name: name}}, map[string]bool{name: true})
		}
	}()

	for i := 0; i < 100; i++ {
		entries, readOnly := r.SnapshotState()
		if len(entries) != 2 {
			t.Fatalf("snapshot contains %d entries, want built-in and one owner tool", len(entries))
		}
		if entries[0].Value.Name != "builtin" || entries[0].Owner != "" {
			t.Fatalf("built-in entry changed: %#v", entries[0])
		}
		remote := entries[1]
		if remote.Owner != "mcp:a" || !readOnly[remote.Value.Name] {
			t.Fatalf("snapshot mixed owner state: entries=%#v read-only=%#v", entries, readOnly)
		}
	}
	close(stop)
	wg.Wait()
}

func TestConcurrentReadAndOwnerReplacement(t *testing.T) {
	r := testRegistry()
	r.Register(testTool{Name: "builtin", Desc: "built-in"})
	r.ReplaceOwned("mcp:a", []testTool{{Name: "remote", Desc: "a"}}, map[string]bool{"remote": true})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = r.Snapshot()
				_ = r.Schemas()
				_, _ = r.Lookup("remote")
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("remote-%d", i)
			r.ReplaceOwned("mcp:a", []testTool{{Name: name}}, map[string]bool{name: true})
		}(i)
	}
	wg.Wait()

	if _, ok := r.Lookup("builtin"); !ok {
		t.Fatal("built-in tool disappeared during owner replacement")
	}
}
