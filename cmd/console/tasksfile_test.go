package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// tasks.json is kept in exactly the form the console writes it, so a change
// made on the board shows in git as that change alone.
func TestTasksJSONIsInTheConsolesFormat(t *testing.T) {
	data, err := os.ReadFile("tasks.json")
	if err != nil {
		t.Fatal(err)
	}
	var tasks []Task
	if err := json.Unmarshal(data, &tasks); err != nil {
		t.Fatal(err)
	}
	want, _ := marshalTasks(tasks)
	if !bytes.Equal(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), want) {
		t.Error("tasks.json differs from what the console writes - a change on the board would rewrite the whole file")
	}
}
