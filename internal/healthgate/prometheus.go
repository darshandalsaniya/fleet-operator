package healthgate

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Result is the outcome of one health-gate evaluation.
type Result struct {
	// Passed is true only when data was available and the error rate stayed
	// within maxErrorPercent.
	Passed bool
	// HasData is false when Prometheus returned no sample or NaN (no traffic).
	HasData      bool
	ErrorPercent float64
	Message      string
}

// Checker evaluates the error rate for a version against maxErrorPercent.
// Return an error only if the check could not run; a failed gate is a Result.
type Checker interface {
	Check(ctx context.Context, version string, maxErrorPercent int32) (Result, error)
}

// Prometheus queries a Prometheus HTTP API for the demo workload's 5xx rate.
type Prometheus struct {
	URL    string
	Client *http.Client
}

type promResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Value [2]any `json:"value"`
		} `json:"result"`
	} `json:"data"`
	Error string `json:"error"`
}

var defaultHTTPClient = &http.Client{Timeout: 5 * time.Second}

func (p *Prometheus) Check(ctx context.Context, version string, maxErrorPercent int32) (Result, error) {
	if p.URL == "" {
		return Result{}, fmt.Errorf("prometheus URL is empty")
	}
	client := p.Client
	if client == nil {
		client = defaultHTTPClient
	}

	// "or vector(0)" turns an empty 500-rate (no errors yet) into 0 so a
	// healthy version evaluates to 0% instead of returning no sample.
	query := fmt.Sprintf(
		`((sum(rate(demo_requests_total{version=%q,code="500"}[5m])) or vector(0)) / sum(rate(demo_requests_total{version=%q}[5m]))) * 100`,
		version, version,
	)
	endpoint := strings.TrimRight(p.URL, "/") + "/api/v1/query?query=" + url.QueryEscape(query)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Result{}, fmt.Errorf("build prometheus request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("query prometheus: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("prometheus returned HTTP %d", resp.StatusCode)
	}

	var body promResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Result{}, fmt.Errorf("decode prometheus response: %w", err)
	}
	if body.Status != "success" {
		return Result{}, fmt.Errorf("prometheus query failed: %s", body.Error)
	}
	if len(body.Data.Result) == 0 {
		return Result{HasData: false, Message: fmt.Sprintf("no traffic data for version %s", version)}, nil
	}

	raw, ok := body.Data.Result[0].Value[1].(string)
	if !ok {
		return Result{}, fmt.Errorf("unexpected prometheus sample value %T", body.Data.Result[0].Value[1])
	}
	pct, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return Result{}, fmt.Errorf("parse prometheus sample %q: %w", raw, err)
	}
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		return Result{HasData: false, Message: fmt.Sprintf("no valid traffic data for version %s (%s)", version, raw)}, nil
	}

	if pct > float64(maxErrorPercent) {
		return Result{
			Passed:       false,
			HasData:      true,
			ErrorPercent: pct,
			Message:      fmt.Sprintf("error rate %.2f%% exceeds limit %d%%", pct, maxErrorPercent),
		}, nil
	}
	return Result{
		Passed:       true,
		HasData:      true,
		ErrorPercent: pct,
		Message:      fmt.Sprintf("error rate %.2f%% within limit %d%%", pct, maxErrorPercent),
	}, nil
}
