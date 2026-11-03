package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectContainerRedactsSensitiveEnvironment(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' '[{\"Id\":\"abc123\",\"Name\":\"/web\",\"Created\":\"now\",\"Config\":{\"Image\":\"nginx\",\"Env\":[\"MODE=prod\",\"DATABASE_PASSWORD=secret\",\"API_KEY=secret\"],\"Labels\":{}},\"State\":{\"Status\":\"running\"},\"HostConfig\":{\"RestartPolicy\":{\"Name\":\"unless-stopped\"}},\"Mounts\":[],\"NetworkSettings\":{\"Networks\":{}}}]'\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKDOG_DATA_DIR", filepath.Join(dir, "state"))
	item, err := inspectContainer("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if item.Name != "web" || item.RestartPolicy != "unless-stopped" {
		t.Fatalf("container details missing fields: %#v", item)
	}
	joined := strings.Join(item.Environment, "\n")
	if !strings.Contains(joined, "MODE=prod") || strings.Contains(joined, "secret") || !strings.Contains(joined, "DATABASE_PASSWORD=[已隐藏]") || !strings.Contains(joined, "API_KEY=[已隐藏]") {
		t.Fatalf("sensitive environment values were not redacted: %#v", item.Environment)
	}
}

func TestResourceInputsRejectUnsafeValues(t *testing.T) {
	if _, err := inspectImage("--help"); err == nil {
		t.Fatal("option-like image reference accepted")
	}
	if err := createVolume("../outside"); err == nil {
		t.Fatal("path-like volume name accepted")
	}
	if err := createNetwork("valid-name", "host"); err == nil {
		t.Fatal("unsupported network driver accepted")
	}
}
