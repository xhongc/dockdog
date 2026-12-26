package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type docsTestTransport func(*http.Request) (*http.Response, error)

func (transport docsTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestLookupDeploymentDocs(t *testing.T) {
	client := &http.Client{Transport: docsTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Scheme != "https" || request.URL.Host != "api.github.com" {
			t.Fatalf("unexpected destination %s", request.URL)
		}
		body := strings.Repeat("a", 1100) + "docker compose up"
		switch request.URL.Path {
		case "/search/repositories":
			if query := request.URL.Query().Get("q"); query != "demo in:name" {
				t.Fatalf("search query = %q", query)
			}
			body = `{"items":[{"full_name":"example/demo","html_url":"https://github.com/example/demo"}]}`
		case "/repos/example/demo/contents/docs/compose.yml":
			if request.URL.Query().Get("ref") != "v1.2" {
				t.Fatal("version was not forwarded")
			}
		default:
			t.Fatalf("unexpected request %s", request.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	ctx := context.Background()
	if _, err := lookupDeploymentDocs(ctx, client, "demo", "", "", 0); err != nil {
		t.Fatal(err)
	}
	result, err := lookupDeploymentDocs(ctx, client, "example/demo", "v1.2", "docs/compose.yml", 0)
	if err != nil {
		t.Fatal(err)
	}
	first := result.(map[string]any)
	if first["nextOffset"] != 1100 || first["source"] != "https://github.com/example/demo/blob/v1.2/docs/compose.yml" {
		t.Fatalf("unexpected first page: %+v", first)
	}
	result, err = lookupDeploymentDocs(ctx, client, "example/demo", "v1.2", "docs/compose.yml", 1100)
	if err != nil || result.(map[string]any)["text"] != "docker compose up" {
		t.Fatalf("unexpected second page: %+v, %v", result, err)
	}
	if _, err := lookupDeploymentDocs(ctx, client, "example/demo", "", "../README.md", 0); err == nil {
		t.Fatal("accepted a traversal path")
	}
}
