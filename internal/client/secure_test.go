package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckURL(t *testing.T) {
	ok := []string{
		"https://api.cargoforge.dev",
		"http://localhost:8000",
		"http://127.0.0.1:8000",
		"http://[::1]:8000",
	}
	for _, u := range ok {
		if err := CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want nil", u, err)
		}
	}
	bad := []string{
		"http://api.cargoforge.dev",
		"http://10.0.0.5:8000",
		"http://localhost.evil.example",
		"ftp://api.cargoforge.dev",
		"api.cargoforge.dev",
	}
	for _, u := range bad {
		if err := CheckURL(u); err == nil {
			t.Errorf("CheckURL(%q) = nil, want an error", u)
		}
	}
}

func TestAKeyIsNeverSentOverPlainHTTPToAnotherMachine(t *testing.T) {
	c := New("http://api.cargoforge.dev", "cf_secret", "test")
	_, err := c.ListProjects(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unencrypted") {
		t.Fatalf("err = %v, want a refusal", err)
	}
}

func TestARedirectToPlainHTTPIsRefused(t *testing.T) {
	// example.invalid can't resolve, so the refusal must come from the
	// redirect check, before any connection is tried.
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/v1/projects", http.StatusFound)
	}))
	defer src.Close()

	c := New(src.URL, "cf_secret", "test")
	c.MaxRetries = 0
	_, err := c.ListProjects(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unencrypted") {
		t.Fatalf("err = %v, want a refusal of the redirect", err)
	}
}
