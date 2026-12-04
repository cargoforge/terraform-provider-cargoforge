package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestErrorShapes(t *testing.T) {
	cases := map[string]struct {
		body       string
		code, want string
	}{
		"string":     {`{"detail":"Project not found"}`, "", "Project not found"},
		"object":     {`{"detail":{"code":"api_access_requires_paid_plan","message":"Needs Cargo"}}`, "api_access_requires_paid_plan", "Needs Cargo"},
		"validation": {`{"detail":[{"loc":["body","name"],"msg":"too long"}]}`, "", "body.name: too long"},
		"plain":      {`oops`, "", "oops"},
	}
	for name, c := range cases {
		e := parseError(403, []byte(c.body))
		if e.Code != c.code || e.Detail != c.want {
			t.Errorf("%s: got code=%q detail=%q", name, e.Code, e.Detail)
		}
	}
}

func TestPostWithoutIdempotencyKeyIsNotRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := New(srv.URL, "k", "test")
	if _, err := c.CreateCronJob(context.Background(), CronJobCreate{Name: "x"}); err == nil {
		t.Fatal("expected an error")
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}
	calls = 0
	if _, err := c.GetProject(context.Background(), "p"); err == nil {
		t.Fatal("expected an error")
	}
	if calls != c.MaxRetries+1 {
		t.Fatalf("expected %d calls, got %d", c.MaxRetries+1, calls)
	}
}
