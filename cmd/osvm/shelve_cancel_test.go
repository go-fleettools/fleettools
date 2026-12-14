package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
)

// A wait cut short by the caller (Ctrl-C) must say so, not claim that the
// --timeout elapsed: the two call for different reactions.
func TestPollServerStatusCallerCancelIsNotATimeout(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("SHELVED", "f1")
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = pollServerStatus(ctx, c, servers.Server{ID: "s1", Name: "vm"}, time.Minute, "SHELVED_OFFLOADED",
		func(s string) bool { return s == "SHELVED_OFFLOADED" })
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "ended by the caller") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "timeout after") {
		t.Errorf("a caller cancel was reported as a timeout: %v", err)
	}
}
