package main

import (
	"strings"
	"testing"
	"time"
)

func TestFloatingValidateDeleteNeedsRelease(t *testing.T) {
	base := floatingOpts{ServerID: "id", ServerName: "n", Timeout: time.Minute}
	if err := base.validate(); err != nil {
		t.Fatalf("plain assign options refused: %v", err)
	}
	del := base
	del.Delete = true
	err := del.validate()
	if err == nil || !strings.Contains(err.Error(), "--delete") {
		t.Fatalf("--delete without release: got %v", err)
	}
	del.Release = true
	if err := del.validate(); err != nil {
		t.Fatalf("release --delete refused: %v", err)
	}
}
