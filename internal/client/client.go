// Package client is a small HTTP client for the CargoForge REST API
// (https://api.cargoforge.dev/docs), covering what the Terraform provider
// manages.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const DefaultBaseURL = "https://api.cargoforge.dev"

// Client talks to one CargoForge API with one API key.
type Client struct {
	BaseURL    string
	APIKey     string
	UserAgent  string
	HTTPClient *http.Client
	// MaxRetries is how many times a 429 or a 502/503/504 is retried.
	MaxRetries int
	// MaxRetryWait caps how long one retry waits, whatever Retry-After says.
	MaxRetryWait time.Duration
}

// New returns a client with sensible defaults.
func New(baseURL, apiKey, userAgent string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		BaseURL:      strings.TrimRight(baseURL, "/"),
		APIKey:       apiKey,
		UserAgent:    userAgent,
		HTTPClient:   &http.Client{Timeout: 60 * time.Second, CheckRedirect: checkRedirect},
		MaxRetries:   4,
		MaxRetryWait: 60 * time.Second,
	}
}

// APIError is a non-2xx response. Detail is the API's `detail` message;
// Code is its machine-readable code when there is one.
type APIError struct {
	StatusCode int
	Code       string
	Detail     string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("CargoForge API returned %d (%s): %s", e.StatusCode, e.Code, e.Detail)
	}
	return fmt.Sprintf("CargoForge API returned %d: %s", e.StatusCode, e.Detail)
}

// IsNotFound reports whether err is a 404 from the API.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsConflict reports whether err is a 409 from the API.
func IsConflict(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

// NewIdempotencyKey returns a random key for the Idempotency-Key header.
func NewIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type requestOpts struct {
	idempotencyKey string
}

func (c *Client) do(ctx context.Context, method, path string, body, out any, opts requestOpts) error {
	if err := CheckURL(c.BaseURL); err != nil {
		return err
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	// A POST is only retried when it carries an Idempotency-Key, so a retry
	// never makes a second project or deployment.
	retryable := method != http.MethodPost || opts.idempotencyKey != ""

	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
		req.Header.Set("Accept", "application/json")
		if c.UserAgent != "" {
			req.Header.Set("User-Agent", c.UserAgent)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if opts.idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", opts.idempotencyKey)
		}

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out != nil && len(data) > 0 {
				if err := json.Unmarshal(data, out); err != nil {
					return fmt.Errorf("decoding %s %s response: %w", method, path, err)
				}
			}
			return nil
		}

		apiErr := parseError(resp.StatusCode, data)
		if retryable && attempt < c.MaxRetries && shouldRetry(resp.StatusCode) {
			wait := retryWait(resp.Header.Get("Retry-After"), attempt, c.MaxRetryWait)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		return apiErr
	}
}

func shouldRetry(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func retryWait(header string, attempt int, max time.Duration) time.Duration {
	wait := time.Duration(1<<attempt) * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > max {
		wait = max
	}
	return wait
}

func parseError(status int, data []byte) *APIError {
	apiErr := &APIError{StatusCode: status}
	var body struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(data, &body) == nil && len(body.Detail) > 0 {
		var s string
		var obj struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		var list []struct {
			Loc []any  `json:"loc"`
			Msg string `json:"msg"`
		}
		switch {
		case json.Unmarshal(body.Detail, &s) == nil:
			apiErr.Detail = s
		case json.Unmarshal(body.Detail, &obj) == nil && (obj.Message != "" || obj.Code != ""):
			apiErr.Detail, apiErr.Code = obj.Message, obj.Code
		case json.Unmarshal(body.Detail, &list) == nil && len(list) > 0:
			// FastAPI's 422 validation errors.
			parts := make([]string, 0, len(list))
			for _, item := range list {
				loc := make([]string, 0, len(item.Loc))
				for _, l := range item.Loc {
					loc = append(loc, fmt.Sprint(l))
				}
				parts = append(parts, strings.Join(loc, ".")+": "+item.Msg)
			}
			apiErr.Detail = strings.Join(parts, "; ")
		default:
			apiErr.Detail = string(body.Detail)
		}
	}
	if apiErr.Detail == "" {
		apiErr.Detail = strings.TrimSpace(string(data))
		if apiErr.Detail == "" {
			apiErr.Detail = http.StatusText(status)
		}
	}
	return apiErr
}

// esc escapes one path segment.
func esc(s string) string { return url.PathEscape(s) }

// --- projects -------------------------------------------------------------

type Project struct {
	ID                    string  `json:"id"`
	Name                  string  `json:"name"`
	Status                string  `json:"status"`
	AlwaysOn              bool    `json:"always_on"`
	Stateless             bool    `json:"stateless"`
	BlockCrawlersOnWake   bool    `json:"block_crawlers_on_wake"`
	BrowserOnlyWake       bool    `json:"browser_only_wake"`
	AccessProtected       bool    `json:"access_protected"`
	AccessUsername        *string `json:"access_username"`
	PreferredRegion       *string `json:"preferred_region"`
	PreferredLocation     *string `json:"preferred_location"`
	DeploymentActualState *string `json:"deployment_actual_state"`
	// docs/egress-policy.md: "open" or "allowlist", and the hosts allowed
	// besides the compose file's x-cargoforge.egress.
	EgressPolicy       string   `json:"egress_policy"`
	EgressAllowedHosts []string `json:"egress_allowed_hosts"`
}

type ProjectCreate struct {
	Name               string   `json:"name"`
	PreferredRegion    *string  `json:"preferred_region,omitempty"`
	PreferredLocation  *string  `json:"preferred_location,omitempty"`
	EgressPolicy       *string  `json:"egress_policy,omitempty"`
	EgressAllowedHosts []string `json:"egress_allowed_hosts,omitempty"`
	Stateless          bool     `json:"stateless,omitempty"`
}

// ProjectUpdate sends only the fields that are set.
type ProjectUpdate struct {
	Name                *string `json:"name,omitempty"`
	AlwaysOn            *bool   `json:"always_on,omitempty"`
	BlockCrawlersOnWake *bool   `json:"block_crawlers_on_wake,omitempty"`
	BrowserOnlyWake     *bool   `json:"browser_only_wake,omitempty"`
	PreferredRegion     *string `json:"preferred_region,omitempty"`
	EgressPolicy        *string `json:"egress_policy,omitempty"`
	// A pointer so an empty list (no hosts) is sent, not left out.
	EgressAllowedHosts *[]string `json:"egress_allowed_hosts,omitempty"`
}

func (c *Client) CreateProject(ctx context.Context, in ProjectCreate, idempotencyKey string) (*Project, error) {
	var out Project
	err := c.do(ctx, http.MethodPost, "/projects", in, &out, requestOpts{idempotencyKey: idempotencyKey})
	return &out, err
}

func (c *Client) GetProject(ctx context.Context, id string) (*Project, error) {
	var out Project
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(id), nil, &out, requestOpts{})
	return &out, err
}

func (c *Client) ListProjects(ctx context.Context) ([]Project, error) {
	var out []Project
	err := c.do(ctx, http.MethodGet, "/projects", nil, &out, requestOpts{})
	return out, err
}

func (c *Client) UpdateProject(ctx context.Context, id string, in ProjectUpdate) (*Project, error) {
	var out Project
	err := c.do(ctx, http.MethodPatch, "/projects/"+esc(id), in, &out, requestOpts{})
	return &out, err
}

func (c *Client) DeleteProject(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/projects/"+esc(id), nil, nil, requestOpts{})
}

func (c *Client) SetAccessProtection(ctx context.Context, projectID, username, password string) (*Project, error) {
	var out Project
	body := map[string]string{"username": username, "password": password}
	err := c.do(ctx, http.MethodPut, "/projects/"+esc(projectID)+"/access-protection", body, &out, requestOpts{})
	return &out, err
}

func (c *Client) RemoveAccessProtection(ctx context.Context, projectID string) error {
	return c.do(ctx, http.MethodDelete, "/projects/"+esc(projectID)+"/access-protection", nil, nil, requestOpts{})
}

// --- the dead-man switch (encrypted projects) ------------------------------

// Encryption is GET /projects/{id}/encryption: the dead-man switch is off
// while DeadManIntervalHours is nil.
type Encryption struct {
	Encrypted            bool    `json:"encrypted"`
	IsLocked             bool    `json:"is_locked"`
	DeadManIntervalHours *int64  `json:"dead_man_interval_hours"`
	DeadManDeadline      *string `json:"dead_man_deadline"`
}

func (c *Client) GetEncryption(ctx context.Context, projectID string) (*Encryption, error) {
	var out Encryption
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/encryption", nil, &out, requestOpts{})
	return &out, err
}

// SetDeadManSwitch turns the switch on (which also checks in) or, with nil,
// off.
func (c *Client) SetDeadManSwitch(ctx context.Context, projectID string, intervalHours *int64) (*Encryption, error) {
	var out Encryption
	body := map[string]any{"dead_man_interval_hours": intervalHours}
	err := c.do(ctx, http.MethodPut, "/projects/"+esc(projectID)+"/encryption/settings", body, &out, requestOpts{})
	return &out, err
}

type Endpoint struct {
	ServiceName   string `json:"service_name"`
	Hostname      string `json:"hostname"`
	ContainerPort int64  `json:"container_port"`
	Protocol      string `json:"protocol"`
	Ready         bool   `json:"ready"`
}

func (c *Client) ListEndpoints(ctx context.Context, projectID string) ([]Endpoint, error) {
	var out []Endpoint
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/endpoints", nil, &out, requestOpts{})
	return out, err
}

// --- deployments ----------------------------------------------------------

type Deployment struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"project_id"`
	Version        int64   `json:"version"`
	Status         string  `json:"status"`
	DesiredState   string  `json:"desired_state"`
	ActualState    string  `json:"actual_state"`
	LastError      *string `json:"last_error"`
	LastFailure    *string `json:"last_failure"`
	DegradedReason *string `json:"degraded_reason"`
}

type ComposeValidation struct {
	Valid   bool     `json:"valid"`
	Errors  []string `json:"errors"`
	Notices []string `json:"notices"`
	// Compared with the live version; nil before the first deploy.
	Changes *ComposeChanges `json:"changes"`
}

type ComposeChanges struct {
	AgainstVersion int64    `json:"against_version"`
	VolumeWarnings []string `json:"volume_warnings"`
}

func (c *Client) ValidateCompose(ctx context.Context, projectID, composeYAML string) (*ComposeValidation, error) {
	var out ComposeValidation
	body := map[string]string{"compose_yaml": composeYAML}
	err := c.do(ctx, http.MethodPost, "/projects/"+esc(projectID)+"/deployments/validate", body, &out, requestOpts{})
	return &out, err
}

func (c *Client) CreateDeployment(ctx context.Context, projectID, composeYAML, idempotencyKey string) (*Deployment, error) {
	var out Deployment
	body := map[string]string{"compose_yaml": composeYAML}
	err := c.do(ctx, http.MethodPost, "/projects/"+esc(projectID)+"/deployments", body, &out, requestOpts{idempotencyKey: idempotencyKey})
	return &out, err
}

func (c *Client) ListDeployments(ctx context.Context, projectID string) ([]Deployment, error) {
	var out []Deployment
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/deployments", nil, &out, requestOpts{})
	return out, err
}

func (c *Client) GetDeployment(ctx context.Context, projectID, id string) (*Deployment, error) {
	var out Deployment
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/deployments/"+esc(id), nil, &out, requestOpts{})
	return &out, err
}

type DeploymentCompose struct {
	SubmittedYAML *string `json:"submitted_yaml"`
}

func (c *Client) GetDeploymentCompose(ctx context.Context, projectID, id string) (*DeploymentCompose, error) {
	var out DeploymentCompose
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/deployments/"+esc(id)+"/compose", nil, &out, requestOpts{})
	return &out, err
}

func (c *Client) StopDeployment(ctx context.Context, projectID, id string) (*Deployment, error) {
	var out Deployment
	err := c.do(ctx, http.MethodPost, "/projects/"+esc(projectID)+"/deployments/"+esc(id)+"/stop", nil, &out, requestOpts{})
	return &out, err
}

// --- env vars -------------------------------------------------------------

type EnvVar struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Key       string `json:"key"`
}

func (c *Client) ListEnvVars(ctx context.Context, projectID string) ([]EnvVar, error) {
	var out []EnvVar
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/env-vars", nil, &out, requestOpts{})
	return out, err
}

func (c *Client) SetEnvVar(ctx context.Context, projectID, key, value string) (*EnvVar, error) {
	var out EnvVar
	body := map[string]string{"value": value}
	err := c.do(ctx, http.MethodPut, "/projects/"+esc(projectID)+"/env-vars/"+esc(key), body, &out, requestOpts{})
	return &out, err
}

func (c *Client) DeleteEnvVar(ctx context.Context, projectID, key string) error {
	return c.do(ctx, http.MethodDelete, "/projects/"+esc(projectID)+"/env-vars/"+esc(key), nil, nil, requestOpts{})
}

// --- cron jobs ------------------------------------------------------------

type CronJob struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Source          string   `json:"source"`
	ProjectID       *string  `json:"project_id"`
	Image           string   `json:"image"`
	Command         []string `json:"command"`
	Schedule        string   `json:"schedule"`
	Timezone        string   `json:"timezone"`
	CPULimit        float64  `json:"cpu_limit"`
	MemoryLimitMB   int64    `json:"memory_limit_mb"`
	TimeoutSeconds  int64    `json:"timeout_seconds"`
	Region          *string  `json:"region"`
	Enabled         bool     `json:"enabled"`
	NextRunAt       *string  `json:"next_run_at"`
	EnvironmentKeys []string `json:"environment_keys"`
}

type CronJobCreate struct {
	Name           string            `json:"name"`
	Image          string            `json:"image"`
	Command        []string          `json:"command,omitempty"`
	Schedule       string            `json:"schedule"`
	Timezone       string            `json:"timezone,omitempty"`
	ProjectID      *string           `json:"project_id,omitempty"`
	CPULimit       float64           `json:"cpu_limit,omitempty"`
	MemoryLimitMB  int64             `json:"memory_limit_mb,omitempty"`
	TimeoutSeconds int64             `json:"timeout_seconds,omitempty"`
	Environment    map[string]string `json:"environment,omitempty"`
	Region         *string           `json:"region,omitempty"`
}

// CronJobUpdate: the API changes only the fields sent. Command and
// Environment are always sent: a null command goes back to the image's
// default, and Environment replaces all of the job's variables, so it must
// be a map (empty for none), never null.
type CronJobUpdate struct {
	Enabled        *bool             `json:"enabled,omitempty"`
	Image          *string           `json:"image,omitempty"`
	Command        []string          `json:"command"`
	Schedule       *string           `json:"schedule,omitempty"`
	Timezone       *string           `json:"timezone,omitempty"`
	CPULimit       *float64          `json:"cpu_limit,omitempty"`
	MemoryLimitMB  *int64            `json:"memory_limit_mb,omitempty"`
	TimeoutSeconds *int64            `json:"timeout_seconds,omitempty"`
	Environment    map[string]string `json:"environment"`
}

func (c *Client) CreateCronJob(ctx context.Context, in CronJobCreate) (*CronJob, error) {
	var out CronJob
	err := c.do(ctx, http.MethodPost, "/cron-jobs", in, &out, requestOpts{})
	return &out, err
}

func (c *Client) GetCronJob(ctx context.Context, id string) (*CronJob, error) {
	var out CronJob
	err := c.do(ctx, http.MethodGet, "/cron-jobs/"+esc(id), nil, &out, requestOpts{})
	return &out, err
}

func (c *Client) UpdateCronJob(ctx context.Context, id string, in CronJobUpdate) (*CronJob, error) {
	if in.Environment == nil {
		in.Environment = map[string]string{}
	}
	var out CronJob
	err := c.do(ctx, http.MethodPatch, "/cron-jobs/"+esc(id), in, &out, requestOpts{})
	return &out, err
}

func (c *Client) DeleteCronJob(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/cron-jobs/"+esc(id), nil, nil, requestOpts{})
}

// --- custom domains -------------------------------------------------------

type CustomDomain struct {
	ID                          string  `json:"id"`
	ProjectID                   string  `json:"project_id"`
	ServiceName                 string  `json:"service_name"`
	Hostname                    string  `json:"hostname"`
	TargetHostname              string  `json:"target_hostname"`
	AcmeChallengeRecordName     *string `json:"acme_challenge_record_name"`
	AcmeChallengeTargetHostname *string `json:"acme_challenge_target_hostname"`
	VerifiedAt                  *string `json:"verified_at"`
	CertExpiresAt               *string `json:"cert_expires_at"`
	// Edge domain add-on: null (off), "pending", "active" or "leaving".
	EdgeStatus         *string `json:"edge_status"`
	EdgeTargetHostname *string `json:"edge_target_hostname"`
}

// EdgeOn is whether the Edge domain add-on is on (and billed).
func (d *CustomDomain) EdgeOn() bool {
	return d.EdgeStatus != nil && (*d.EdgeStatus == "pending" || *d.EdgeStatus == "active")
}

func (c *Client) ListCustomDomains(ctx context.Context, projectID string) ([]CustomDomain, error) {
	var out []CustomDomain
	err := c.do(ctx, http.MethodGet, "/projects/"+esc(projectID)+"/custom-domains", nil, &out, requestOpts{})
	return out, err
}

func (c *Client) CreateCustomDomain(ctx context.Context, projectID, serviceName, hostname string) (*CustomDomain, error) {
	var out CustomDomain
	body := map[string]string{"service_name": serviceName, "hostname": hostname}
	err := c.do(ctx, http.MethodPost, "/projects/"+esc(projectID)+"/custom-domains", body, &out, requestOpts{})
	return &out, err
}

// SetCustomDomainEdge turns the Edge domain add-on on or off.
func (c *Client) SetCustomDomainEdge(ctx context.Context, projectID, id string, enabled bool) (*CustomDomain, error) {
	var out CustomDomain
	body := map[string]bool{"enabled": enabled}
	err := c.do(ctx, http.MethodPut, "/projects/"+esc(projectID)+"/custom-domains/"+esc(id)+"/edge", body, &out, requestOpts{})
	return &out, err
}

func (c *Client) DeleteCustomDomain(ctx context.Context, projectID, id string) error {
	return c.do(ctx, http.MethodDelete, "/projects/"+esc(projectID)+"/custom-domains/"+esc(id), nil, nil, requestOpts{})
}
