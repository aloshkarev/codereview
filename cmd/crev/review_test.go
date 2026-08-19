package main

import (
	"strings"
	"testing"
)

func TestReviewRejectsBothAndNeither(t *testing.T) {
	root := newRoot()
	root.SetArgs([]string{"review", "--mr", "7", "--diff", "HEAD~1..HEAD"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "--mr") || !strings.Contains(err.Error(), "--diff") {
		t.Fatalf("both: %v", err)
	}
	ee, ok := err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("both exit: %v", err)
	}

	root = newRoot()
	root.SetArgs([]string{"review"})
	err = root.Execute()
	if err == nil || !strings.Contains(err.Error(), "--mr") {
		t.Fatalf("neither: %v", err)
	}
	ee, ok = err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("neither exit: %v", err)
	}
}

func TestReviewRejectsUnknownFailOn(t *testing.T) {
	root := newRoot()
	root.SetArgs([]string{"review", "--diff", "HEAD~1..HEAD", "--fail-on", "banana"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "banana") {
		t.Fatalf("unknown fail-on: %v", err)
	}
	ee, ok := err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("unknown fail-on exit: %v", err)
	}
}

func TestReviewAcceptsMixedCaseFailOn(t *testing.T) {
	if !knownFailOnFlag("CRITICAL") {
		t.Fatal("CRITICAL must be accepted at the flag (normalised), not rejected as unknown")
	}
	if knownFailOnFlag("banana") {
		t.Fatal("banana must stay unknown")
	}
}
