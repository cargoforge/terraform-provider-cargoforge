package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// mockAPI is an in-memory stand-in for the parts of the CargoForge API the
// provider uses, shaped like the real responses (backend/app/schemas).
type mockAPI struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	seq    int

	projects      map[string]map[string]any
	accessPass    map[string]string
	deployments   map[string][]map[string]any // project id -> deployments, oldest first
	composeOf     map[string]string           // deployment id -> submitted yaml
	envVars       map[string]map[string]string
	cronJobs      map[string]map[string]any
	cronEnv       map[string]map[string]string
	domains       map[string][]map[string]any
	idempotency   map[string]map[string]any
	requests      []string
	pollsToStart  int  // GETs a deployment needs before it's running
	failDeploys   bool // new deployments end up failed
	verifyDomains bool // new custom domains are verified at once
	throttleNext  int  // answer this many requests with 429 first
}

const testAPIKey = "test-key"

func newMockAPI(t *testing.T) *mockAPI {
	m := &mockAPI{
		t:            t,
		projects:     map[string]map[string]any{},
		accessPass:   map[string]string{},
		deployments:  map[string][]map[string]any{},
		composeOf:    map[string]string{},
		envVars:      map[string]map[string]string{},
		cronJobs:     map[string]map[string]any{},
		cronEnv:      map[string]map[string]string{},
		domains:      map[string][]map[string]any{},
		idempotency:  map[string]map[string]any{},
		pollsToStart: 2,
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	t.Setenv("CARGOFORGE_API_URL", m.server.URL)
	t.Setenv("CARGOFORGE_API_KEY", testAPIKey)
	return m
}

func (m *mockAPI) newID(prefix string) string {
	m.seq++
	return fmt.Sprintf("%08d-0000-4000-8000-%012d", m.seq, m.seq)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func notFound(w http.ResponseWriter, what string) {
	writeJSON(w, 404, map[string]any{"detail": what + " not found"})
}

func (m *mockAPI) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, r.Method+" "+r.URL.Path)

	if r.Header.Get("Authorization") != "Bearer "+testAPIKey {
		writeJSON(w, 401, map[string]any{"detail": "Not authenticated"})
		return
	}
	if m.throttleNext > 0 {
		m.throttleNext--
		w.Header().Set("Retry-After", "0")
		writeJSON(w, 429, map[string]any{"detail": map[string]any{"code": "rate_limited", "message": "slow down"}})
		return
	}

	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")

	switch {
	case parts[0] == "projects":
		m.handleProjects(w, r, parts[1:], body)
	case parts[0] == "cron-jobs":
		m.handleCron(w, r, parts[1:], body)
	default:
		notFound(w, "route")
	}
}

func (m *mockAPI) handleProjects(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			out := []map[string]any{}
			for _, p := range m.projects {
				out = append(out, p)
			}
			writeJSON(w, 200, out)
		case http.MethodPost:
			key := r.Header.Get("Idempotency-Key")
			if p, ok := m.idempotency[key]; ok && key != "" {
				writeJSON(w, 201, p)
				return
			}
			id := m.newID("p")
			p := map[string]any{
				"id": id, "name": body["name"], "status": "active", "owner_id": "u",
				"always_on": false, "block_crawlers_on_wake": false, "browser_only_wake": false,
				"access_protected": false, "access_username": nil,
				"preferred_region": body["preferred_region"], "preferred_location": body["preferred_location"],
				"deployment_actual_state": nil,
				"egress_policy":           "allowlist", "egress_allowed_hosts": []any{},
			}
			if v, ok := body["egress_policy"]; ok && v != nil {
				p["egress_policy"] = v
			}
			if v, ok := body["egress_allowed_hosts"]; ok && v != nil {
				p["egress_allowed_hosts"] = v
			}
			m.projects[id] = p
			if key != "" {
				m.idempotency[key] = p
			}
			writeJSON(w, 201, p)
		}
		return
	}
	p, ok := m.projects[parts[0]]
	if !ok {
		notFound(w, "Project")
		return
	}
	id := parts[0]
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, p)
		case http.MethodPatch:
			for _, k := range []string{"name", "always_on", "block_crawlers_on_wake", "browser_only_wake", "preferred_region", "egress_policy", "egress_allowed_hosts"} {
				if v, ok := body[k]; ok && v != nil {
					p[k] = v
				}
			}
			writeJSON(w, 200, p)
		case http.MethodDelete:
			delete(m.projects, id)
			delete(m.envVars, id)
			delete(m.domains, id)
			delete(m.deployments, id)
			w.WriteHeader(204)
		}
		return
	}
	switch parts[1] {
	case "encryption":
		if len(parts) == 3 && parts[2] == "settings" && r.Method == http.MethodPut {
			hours, _ := body["dead_man_interval_hours"].(float64)
			// Like the API: more time, or off, needs the passphrase's proof.
			if cur, on := p["dead_man_interval_hours"].(int); on && (hours == 0 || int(hours) > cur) && body["dead_man_proof"] == nil {
				writeJSON(w, 403, map[string]any{"detail": map[string]any{
					"code": "proof_required", "message": "needs the passphrase"}})
				return
			}
			if hours == 0 {
				p["dead_man_interval_hours"], p["dead_man_deadline"] = nil, nil
			} else {
				m.seq++
				p["dead_man_interval_hours"] = int(hours)
				// A new deadline on every check-in, as the real one.
				p["dead_man_deadline"] = fmt.Sprintf("2030-01-01T00:00:%02dZ", m.seq%60)
			}
		}
		writeJSON(w, 200, map[string]any{
			"encrypted": true, "is_locked": false,
			"dead_man_interval_hours": p["dead_man_interval_hours"], "dead_man_deadline": p["dead_man_deadline"],
		})
	case "access-protection":
		if r.Method == http.MethodPut {
			pw, _ := body["password"].(string)
			if len(pw) < 8 {
				writeJSON(w, 422, map[string]any{"detail": []map[string]any{{"loc": []string{"body", "password"}, "msg": "too short"}}})
				return
			}
			p["access_protected"], p["access_username"] = true, body["username"]
			m.accessPass[id] = pw
		} else {
			p["access_protected"], p["access_username"] = false, nil
			delete(m.accessPass, id)
		}
		writeJSON(w, 200, p)
	case "endpoints":
		out := []map[string]any{}
		deps := m.deployments[id]
		if len(deps) > 0 && deps[len(deps)-1]["actual_state"] == "running" {
			for _, svc := range servicesIn(m.composeOf[deps[len(deps)-1]["id"].(string)]) {
				out = append(out, map[string]any{
					"service_name": svc, "hostname": fmt.Sprintf("%s-%s.cargoforge.app", svc, p["name"]),
					"container_port": 80, "protocol": "http", "ready": true,
				})
			}
		}
		writeJSON(w, 200, out)
	case "env-vars":
		m.handleEnv(w, r, id, parts[2:], body)
	case "custom-domains":
		m.handleDomains(w, r, id, parts[2:], body)
	case "deployments":
		m.handleDeployments(w, r, id, parts[2:], body)
	default:
		notFound(w, "route")
	}
}

// servicesIn finds the service names in a tiny compose file: the keys
// indented two spaces under "services:".
func servicesIn(yaml string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(yaml, "\n") {
		if strings.HasPrefix(line, "services:") {
			in = true
			continue
		}
		if in && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(strings.TrimSpace(line), ":") {
			out = append(out, strings.TrimSuffix(strings.TrimSpace(line), ":"))
		} else if in && line != "" && !strings.HasPrefix(line, " ") {
			in = false
		}
	}
	return out
}

func (m *mockAPI) handleDeployments(w http.ResponseWriter, r *http.Request, projectID string, parts []string, body map[string]any) {
	deps := m.deployments[projectID]
	if len(parts) == 0 {
		if r.Method == http.MethodGet {
			out := []map[string]any{}
			for i := len(deps) - 1; i >= 0; i-- {
				out = append(out, deps[i])
			}
			writeJSON(w, 200, out)
			return
		}
		compose, _ := body["compose_yaml"].(string)
		for _, old := range deps {
			if old["desired_state"] == "running" {
				old["desired_state"] = "stopped"
				old["actual_state"] = "stopped"
			}
		}
		id := m.newID("d")
		d := map[string]any{
			"id": id, "project_id": projectID, "version": len(deps) + 1, "status": "pending",
			"desired_state": "running", "actual_state": "unknown", "last_error": nil,
			"_polls": 0,
		}
		m.deployments[projectID] = append(deps, d)
		m.composeOf[id] = compose
		writeJSON(w, 201, publicDeployment(d))
		return
	}
	if parts[0] == "validate" {
		compose, _ := body["compose_yaml"].(string)
		if !strings.Contains(compose, "services:") {
			writeJSON(w, 200, map[string]any{"valid": false, "errors": []string{"The file has no services."}, "notices": []string{}})
			return
		}
		writeJSON(w, 200, map[string]any{"valid": true, "errors": []string{}, "notices": []string{}, "processed_spec": map[string]any{}})
		return
	}
	var d map[string]any
	for _, x := range deps {
		if x["id"] == parts[0] {
			d = x
		}
	}
	if d == nil {
		notFound(w, "Deployment")
		return
	}
	if len(parts) == 1 {
		if d["actual_state"] == "unknown" {
			d["_polls"] = d["_polls"].(int) + 1
			if d["_polls"].(int) >= m.pollsToStart {
				if m.failDeploys {
					d["actual_state"], d["status"], d["last_error"] = "failed", "failed", "image not found"
				} else {
					d["actual_state"], d["status"] = "running", "running"
				}
			}
		}
		writeJSON(w, 200, publicDeployment(d))
		return
	}
	switch parts[1] {
	case "compose":
		writeJSON(w, 200, map[string]any{"submitted_yaml": m.composeOf[d["id"].(string)], "processed_spec": nil, "notices": []string{}})
	case "stop":
		d["desired_state"], d["actual_state"] = "stopped", "stopped"
		writeJSON(w, 200, publicDeployment(d))
	default:
		notFound(w, "route")
	}
}

func publicDeployment(d map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range d {
		if !strings.HasPrefix(k, "_") {
			out[k] = v
		}
	}
	return out
}

func (m *mockAPI) handleEnv(w http.ResponseWriter, r *http.Request, projectID string, parts []string, body map[string]any) {
	vars := m.envVars[projectID]
	if vars == nil {
		vars = map[string]string{}
		m.envVars[projectID] = vars
	}
	switch {
	case len(parts) == 0:
		keys := make([]string, 0, len(vars))
		for k := range vars {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := []map[string]any{}
		for _, k := range keys {
			out = append(out, map[string]any{"id": "e-" + k, "project_id": projectID, "key": k})
		}
		writeJSON(w, 200, out)
	case r.Method == http.MethodPut:
		vars[parts[0]], _ = body["value"].(string)
		writeJSON(w, 200, map[string]any{"id": "e-" + parts[0], "project_id": projectID, "key": parts[0]})
	case r.Method == http.MethodDelete:
		if _, ok := vars[parts[0]]; !ok {
			notFound(w, "Variable")
			return
		}
		delete(vars, parts[0])
		w.WriteHeader(204)
	}
}

func (m *mockAPI) handleDomains(w http.ResponseWriter, r *http.Request, projectID string, parts []string, body map[string]any) {
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		out := m.domains[projectID]
		if out == nil {
			out = []map[string]any{}
		}
		writeJSON(w, 200, out)
	case len(parts) == 0:
		host, _ := body["hostname"].(string)
		d := map[string]any{
			"id": m.newID("cd"), "project_id": projectID, "service_name": body["service_name"], "hostname": host,
			"target_hostname":                "direct.cargoforge.app",
			"acme_challenge_record_name":     "_acme-challenge." + host,
			"acme_challenge_target_hostname": host + ".acme.cargoforge.dev",
			"verified_at":                    nil, "last_checked_at": nil, "last_check_error": nil,
			"cert_issued_at": nil, "cert_expires_at": nil, "cert_last_error": nil, "created_at": "2026-12-04T00:00:00Z",
			"edge_status": nil, "edge_target_hostname": nil,
		}
		if m.verifyDomains {
			d["verified_at"] = "2026-12-04T00:01:00Z"
		}
		m.domains[projectID] = append(m.domains[projectID], d)
		writeJSON(w, 201, d)
	case len(parts) == 2 && parts[1] == "edge" && r.Method == http.MethodPut:
		for _, d := range m.domains[projectID] {
			if d["id"] != parts[0] {
				continue
			}
			if d["verified_at"] == nil {
				writeJSON(w, 409, map[string]any{"detail": "Finish setting up this domain first."})
				return
			}
			if on, _ := body["enabled"].(bool); on {
				d["edge_status"], d["edge_target_hostname"] = "pending", "edge.cargoforge.app"
			} else {
				d["edge_status"] = nil
			}
			writeJSON(w, 200, d)
			return
		}
		notFound(w, "Custom domain")
	case r.Method == http.MethodDelete:
		list := m.domains[projectID]
		for i, d := range list {
			if d["id"] == parts[0] {
				m.domains[projectID] = append(list[:i], list[i+1:]...)
				w.WriteHeader(204)
				return
			}
		}
		notFound(w, "Custom domain")
	}
}

func (m *mockAPI) handleCron(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 0 {
		if r.Method == http.MethodGet {
			out := []map[string]any{}
			for _, j := range m.cronJobs {
				out = append(out, j)
			}
			writeJSON(w, 200, out)
			return
		}
		id := m.newID("c")
		j := map[string]any{
			"id": id, "name": body["name"], "source": "dashboard", "project_id": body["project_id"],
			"project_name": nil, "service_name": nil, "image": body["image"], "command": body["command"],
			"schedule": body["schedule"], "timezone": orDefault(body["timezone"], "UTC"),
			"cpu_limit": orDefault(body["cpu_limit"], 0.5), "memory_limit_mb": orDefault(body["memory_limit_mb"], 512),
			"timeout_seconds": orDefault(body["timeout_seconds"], 1800), "region": orDefault(body["region"], "eu"),
			"enabled": true, "next_run_at": "2026-12-05T03:00:00Z", "last_result": nil, "last_run": nil,
			"created_at": "2026-12-04T00:00:00Z",
		}
		m.cronJobs[id] = j
		m.setCronEnv(id, body["environment"])
		writeJSON(w, 201, j)
		return
	}
	j, ok := m.cronJobs[parts[0]]
	if !ok {
		notFound(w, "Cron job")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, j)
	case http.MethodPatch:
		if env, ok := body["environment"]; ok {
			if env == nil {
				// The real API fails here (services/cron.py's _check_environment).
				writeJSON(w, 500, map[string]any{"detail": "Internal Server Error"})
				return
			}
			m.setCronEnv(parts[0], env)
		}
		for k, v := range body {
			if k == "environment" {
				continue
			}
			if v == nil && k != "command" {
				continue
			}
			j[k] = v
		}
		writeJSON(w, 200, j)
	case http.MethodDelete:
		delete(m.cronJobs, parts[0])
		w.WriteHeader(204)
	}
}

func (m *mockAPI) setCronEnv(id string, env any) {
	vals := map[string]string{}
	keys := []string{}
	if e, ok := env.(map[string]any); ok {
		for k, v := range e {
			vals[k], _ = v.(string)
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	m.cronEnv[id] = vals
	m.cronJobs[id]["environment_keys"] = keys
}

func orDefault(v, def any) any {
	if v == nil {
		return def
	}
	return v
}

func (m *mockAPI) count(prefix string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}
