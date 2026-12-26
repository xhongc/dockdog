package main

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestURLHostFrom(t *testing.T) {
	cases := map[string]string{
		"nas.local:3000":    "nas.local",
		"192.168.1.10:8080": "192.168.1.10",
		"192.168.1.10":      "192.168.1.10",
		"[::1]:3000":        "[::1]",
		"::1":               "[::1]",
		"NASKY:80":          "NASKY",
		"evil host/path":    "nas",
		"evil\r\nX: 1":      "nas",
	}
	for input, want := range cases {
		if got := urlHostFrom(input); got != want {
			t.Errorf("urlHostFrom(%q) = %q, want %q", input, got, want)
		}
	}
	if got := urlHostFrom(""); got == "" {
		t.Error("urlHostFrom(\"\") returned an empty host")
	}
}

func TestNormalizedAccessURLs(t *testing.T) {
	normalized := []byte(`{"services":{` +
		`"web":{"ports":[{"target":80,"published":"8080","protocol":"tcp"},{"target":443,"published":"8443","protocol":"tcp"},{"target":443,"published":"443","protocol":"tcp"}]},` +
		`"dns":{"ports":[{"target":53,"published":"5353","protocol":"udp"}]},` +
		`"range":{"ports":[{"target":9000,"published":"9000-9002","protocol":"tcp"}]},` +
		`"app":{"ports":[{"target":8096,"published":8920,"protocol":""},{"target":8920,"published":"0"},{"target":80},{"target":80,"published":"8080","protocol":"tcp"}]}` +
		`}}`)
	host := urlHost(context.Background())
	got := normalizedAccessURLs(normalized, context.Background())
	want := []string{"http://" + host + ":8080", "http://" + host + ":8920", "https://" + host + ":443", "https://" + host + ":8443"}
	if !slices.Equal(got, want) {
		t.Fatalf("normalizedAccessURLs = %v, want %v", got, want)
	}
	if got := normalizedAccessURLs([]byte(`{"services":{"web":{"ports":[]}}}`), context.Background()); len(got) != 0 {
		t.Fatalf("no published ports should yield no URLs: %v", got)
	}
	if got := normalizedAccessURLs([]byte(`not json`), context.Background()); len(got) != 0 {
		t.Fatalf("invalid normalized JSON should yield no URLs: %v", got)
	}
}

func TestPublishedPort(t *testing.T) {
	cases := map[any]string{
		"8080":         "8080",
		" 443 ":        "443",
		float64(8920):  "8920",
		"0":            "",
		"9000-9002":    "",
		"http":         "",
		float64(70000): "",
		nil:            "",
		"80.5":         "",
	}
	for input, want := range cases {
		if got := publishedPort(input); got != want {
			t.Errorf("publishedPort(%v) = %q, want %q", input, got, want)
		}
	}
}

func TestValidateApprovalSecrets(t *testing.T) {
	ok := map[string]map[string]string{
		"call-1": {"DOCKDOG_SECRET_DB_PASSWORD": "value"},
	}
	if err := validateApprovalSecrets(ok); err != nil {
		t.Fatalf("valid secrets rejected: %v", err)
	}
	if err := validateApprovalSecrets(nil); err != nil {
		t.Fatalf("nil secrets rejected: %v", err)
	}
	bad := []map[string]map[string]string{
		{"call-1": {"password": "value"}},
		{"call-1": {"DOCKDOG_SECRET_lower": "value"}},
		{"": {"DOCKDOG_SECRET_DB_PASSWORD": "value"}},
		{"call-1": {"DOCKDOG_SECRET_DB_PASSWORD": strings.Repeat("x", 8193)}},
		{"call-1": {"DOCKDOG_SECRET_DB_PASSWORD": "bad\x00value"}},
	}
	for index, secrets := range bad {
		if err := validateApprovalSecrets(secrets); err == nil {
			t.Errorf("case %d: invalid secrets accepted", index)
		}
	}
	tooMany := map[string]map[string]string{}
	for index := 0; index < 33; index++ {
		tooMany[string(rune('a'+index))] = map[string]string{"DOCKDOG_SECRET_X": "value"}
	}
	if err := validateApprovalSecrets(tooMany); err == nil {
		t.Error("too many calls accepted")
	}
}

func TestDeploymentWaitSeconds(t *testing.T) {
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "")
	if got := deploymentWaitSeconds(); got != 180 {
		t.Fatalf("default wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "1")
	if got := deploymentWaitSeconds(); got != 10 {
		t.Fatalf("clamped low wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "9999")
	if got := deploymentWaitSeconds(); got != 600 {
		t.Fatalf("clamped high wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "45")
	if got := deploymentWaitSeconds(); got != 45 {
		t.Fatalf("configured wait = %d", got)
	}
}
