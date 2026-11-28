package dshharness

import (
	"reflect"
	"testing"
)

func TestBuildHeadlessArgv(t *testing.T) {
	argv, err := BuildHeadlessArgv("/usr/bin/dsh", Args{Task: "run the tests", Role: "coder"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/dsh", "--profile", "headless", "--json",
		"--permission-mode", "workspace-write", "--approval-policy", "never", "run the tests"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %v want %v", argv, want)
	}
}

func TestBuildHeadlessArgvResumeAndReadOnly(t *testing.T) {
	argv, err := BuildHeadlessArgv("dsh", Args{Task: "judge the diff", Role: "judge",
		Resume: "session-1", AddDirs: []string{"/repo/.git"}})
	if err != nil {
		t.Fatal(err)
	}
	// --session-id adopts a persisted session, so it is present only on resume.
	want := []string{"dsh", "--profile", "headless", "--json",
		"--permission-mode", "read-only", "--approval-policy", "never",
		"--session-id", "session-1", "--add-dir", "/repo/.git", "judge the diff"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %v want %v", argv, want)
	}
}

func TestBuildHeadlessArgvRejectsEmptyTask(t *testing.T) {
	if _, err := BuildHeadlessArgv("dsh", Args{Task: "  ", Role: "coder"}); err == nil {
		t.Fatal("want error for empty task")
	}
}
