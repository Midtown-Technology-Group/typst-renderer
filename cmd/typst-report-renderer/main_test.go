package main

import "testing"

func TestReportListenAddr(t *testing.T) {
	t.Setenv("REPORT_RENDERER_LOOPBACK_ONLY", "")

	if got := reportListenAddr(); got != ":8080" {
		t.Fatalf("default listen address = %q", got)
	}

	t.Setenv("REPORT_RENDERER_LOOPBACK_ONLY", "1")

	if got := reportListenAddr(); got != "127.0.0.1:8080" {
		t.Fatalf("loopback listen address = %q", got)
	}
}
