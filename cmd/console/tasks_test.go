package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The board is the repository's tasks.json: read from it at start even when
// console.json already holds an older board, and written back on a change -
// that's what lets another machine pick up where this one left off.
func TestBoardFollowsTheRepository(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(filepath.Join(dir, "console.json")) // seeded from the embedded board
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "tasks.json")
	if err := os.WriteFile(repo, []byte(`[{"id":"x1","title":"из git","status":"todo","order":1}]`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := st.useRepoTasks(repo); err != nil {
		t.Fatal(err)
	}
	if got := st.tasks(); len(got) != 1 || got[0].ID != "x1" {
		t.Fatalf("board after start: %+v", got)
	}
	if err := st.putTask(Task{ID: "x2", Title: "новая", Status: "doing", Order: 2}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(repo)
	if err != nil {
		t.Fatal(err)
	}
	var back []Task
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if len(back) != 2 || back[1].Title != "новая" {
		t.Fatalf("tasks.json after a change: %s", data)
	}
	if err := st.deleteTask("x1"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(repo)
	if err := json.Unmarshal(data, &back); err != nil || len(back) != 1 {
		t.Fatalf("tasks.json after a delete: %s", data)
	}
}
